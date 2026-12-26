package process

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"program-launch-manager/internal/config"

	"github.com/lxn/win"
	"golang.org/x/sys/windows"
)

var (
	user32  = syscall.NewLazyDLL("user32.dll")
	shell32 = syscall.NewLazyDLL("shell32.dll")

	procEnumWindows      = user32.NewProc("EnumWindows")
	procShellExecuteW    = shell32.NewProc("ShellExecuteW")
	procShellExecuteExW  = shell32.NewProc("ShellExecuteExW")
	procPostCloseMessage = user32.NewProc("PostMessageW")
)

const (
	SEE_MASK_FLAG_NO_UI = 0x00000400
)

type Info struct {
	PID  uint32
	Name string
}

type shellExecuteInfo struct {
	CbSize     uint32
	FMask      uint32
	Hwnd       uintptr
	Verb       *uint16
	File       *uint16
	Parameters *uint16
	Directory  *uint16
	Show       int32
	HInstApp   uintptr
	IDList     uintptr
	Class      *uint16
	HkeyClass  uintptr
	HotKey     uint32
	Icon       uintptr
	Process    uintptr
}

func EnsureAdmin() bool {
	if isAdmin() {
		return true
	}
	exe, err := os.Executable()
	if err != nil {
		return false
	}
	verb, err := syscall.UTF16PtrFromString("runas")
	if err != nil {
		return false
	}
	file, err := syscall.UTF16PtrFromString(exe)
	if err != nil {
		return false
	}
	dir, err := syscall.UTF16PtrFromString(filepath.Dir(exe))
	if err != nil {
		return false
	}
	procShellExecuteW.Call(0, uintptr(unsafe.Pointer(verb)), uintptr(unsafe.Pointer(file)), 0, uintptr(unsafe.Pointer(dir)), win.SW_SHOWNORMAL)
	// Whether elevation starts successfully or the user cancels UAC, this
	// non-elevated process must exit. Only the elevated child may continue.
	return false
}

func isAdmin() bool {
	shell32 := windows.NewLazySystemDLL("shell32.dll")
	proc := shell32.NewProc("IsUserAnAdmin")
	ret, _, _ := proc.Call()
	return ret != 0
}

func ProcessNameForPath(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(path), "shell:") {
		return ""
	}
	base := filepath.Base(path)
	ext := strings.ToLower(filepath.Ext(base))
	if ext == ".exe" {
		return base
	}
	return ""
}

func Launch(path string, isUWP bool) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return errors.New("程序路径为空")
	}
	if isUWP {
		target := path
		if !strings.HasPrefix(strings.ToLower(target), "shell:") {
			target = "shell:AppsFolder\\" + target
		}
		return shellExecute(target, "")
	}
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("程序文件不存在: %s", path)
		}
		return fmt.Errorf("检查程序文件 %s: %w", path, err)
	}
	if info.IsDir() {
		return fmt.Errorf("程序路径是目录: %s", path)
	}
	dir := filepath.Dir(path)
	return shellExecute(path, dir)
}

func shellExecute(target, dir string) error {
	file, err := syscall.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	var dirPtr *uint16
	if dir != "" && dir != "." {
		dirPtr, err = syscall.UTF16PtrFromString(dir)
		if err != nil {
			return err
		}
	}
	verb := utf16Ptr("open")
	info := shellExecuteInfo{
		CbSize:    uint32(unsafe.Sizeof(shellExecuteInfo{})),
		FMask:     SEE_MASK_FLAG_NO_UI,
		Verb:      verb,
		File:      file,
		Directory: dirPtr,
		Show:      win.SW_SHOWNORMAL,
	}
	r, _, err := procShellExecuteExW.Call(uintptr(unsafe.Pointer(&info)))
	if r == 0 {
		if err != syscall.Errno(0) {
			return err
		}
		return syscall.EINVAL
	}
	return nil
}

func List() ([]Info, error) {
	entries, err := processEntries()
	if err != nil {
		return nil, err
	}
	var out []Info
	seen := map[string]bool{}
	for _, entry := range entries {
		key := strings.ToLower(entry.Name)
		if !seen[key] {
			out = append(out, entry)
			seen[key] = true
		}
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out, nil
}

func IsRunning(name string) bool {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		return false
	}
	procs, err := List()
	if err != nil {
		return false
	}
	for _, p := range procs {
		if strings.ToLower(p.Name) == name {
			return true
		}
	}
	return false
}

func CloseByName(name string) error {
	return CloseByNames([]string{name})
}

const forceCloseTimeout = 2 * time.Second

type closeTarget struct {
	pid     uint32
	name    string
	handle  windows.Handle
	visible []win.HWND
	hidden  []win.HWND
	postErr error
}

func (target *closeTarget) failure(step string, err error) error {
	return fmt.Errorf("%s (PID %d) %s: %w", target.name, target.pid, step, err)
}

func CloseByNames(names []string) error {
	return CloseByNamesWithGrace(names, config.DefaultCloseGraceMS*time.Millisecond)
}

// CloseByNamesWithGrace sends WM_CLOSE in one pass, then waits against one
// deadline. Zero skips WM_CLOSE; it still confirms that forced targets exited.
func CloseByNamesWithGrace(names []string, grace time.Duration) error {
	wanted := make(map[string]bool, len(names))
	for _, name := range names {
		if name = strings.TrimSpace(name); name != "" {
			wanted[strings.ToLower(name)] = true
		}
	}
	if len(wanted) == 0 {
		return nil
	}
	entries, err := processEntries()
	if err != nil {
		return fmt.Errorf("枚举待关闭进程: %w", err)
	}

	var closeErrs []error
	var targets []*closeTarget
	defer func() {
		for _, target := range targets {
			windows.CloseHandle(target.handle)
		}
	}()
	for _, entry := range entries {
		if !wanted[strings.ToLower(entry.Name)] {
			continue
		}
		target := &closeTarget{pid: entry.PID, name: entry.Name}
		if entry.PID == uint32(os.Getpid()) {
			closeErrs = append(closeErrs, target.failure("跳过", errors.New("这是启动管理器本身")))
			continue
		}
		handle, err := openCloseHandle(entry)
		if err != nil {
			closeErrs = append(closeErrs, target.failure("打开进程", err))
			continue
		}
		if handle != 0 {
			target.handle = handle
			targets = append(targets, target)
		}
	}
	if len(targets) == 0 {
		return errors.Join(closeErrs...)
	}
	if grace > 0 {
		if err := collectCloseWindows(targets); err != nil {
			return errors.Join(append(closeErrs, fmt.Errorf("枚举待关闭窗口: %w", err))...)
		}
	}

	var graceful, forced []*closeTarget
	for _, target := range targets {
		hwnds := target.visible
		if len(hwnds) == 0 {
			hwnds = target.hidden
		}
		if len(hwnds) == 0 {
			continue
		}
		graceful = append(graceful, target)
		var postErr error
		sent := false
		for _, hwnd := range hwnds {
			var pid uint32
			if win.GetWindowThreadProcessId(hwnd, &pid) == 0 || pid != target.pid {
				continue
			}
			if r, _, err := procPostCloseMessage.Call(uintptr(hwnd), win.WM_CLOSE, 0, 0); r != 0 {
				sent = true
			} else {
				postErr = winCallError(err)
			}
		}
		if !sent && postErr != nil {
			target.postErr = target.failure("发送关闭消息", postErr)
		}
	}

	force := func(target *closeTarget) {
		if err := windows.TerminateProcess(target.handle, 1); err != nil {
			// It may have exited between checking the handle and terminating.
			if exited, waitErr := waitForExit(target.handle, time.Time{}); exited && waitErr == nil {
				return
			}
			closeErrs = append(closeErrs, errors.Join(target.postErr, target.failure("强制结束", err)))
			return
		}
		forced = append(forced, target)
	}

	deadline := time.Now().Add(grace)
	for _, target := range targets {
		if len(target.visible) == 0 && len(target.hidden) == 0 {
			force(target)
		}
	}
	for _, target := range graceful {
		exited, err := waitForExit(target.handle, deadline)
		if err != nil {
			closeErrs = append(closeErrs, errors.Join(target.postErr, target.failure("确认进程状态", err)))
		} else if !exited {
			force(target)
		}
	}

	deadline = time.Now().Add(forceCloseTimeout)
	for _, target := range forced {
		exited, err := waitForExit(target.handle, deadline)
		if err == nil && !exited {
			err = errors.New("等待超时，进程仍在运行")
		}
		if err != nil {
			closeErrs = append(closeErrs, errors.Join(target.postErr, target.failure("确认强制结束结果", err)))
		}
	}
	return errors.Join(closeErrs...)
}

func openCloseHandle(entry Info) (windows.Handle, error) {
	const queryRights = windows.SYNCHRONIZE | windows.PROCESS_QUERY_LIMITED_INFORMATION
	handle, err := windows.OpenProcess(queryRights|windows.PROCESS_TERMINATE, false, entry.PID)
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		// A graceful close may still succeed without termination permission.
		handle, err = windows.OpenProcess(queryRights, false, entry.PID)
	}
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) && entry.PID != 0 {
		return 0, nil // Exited after the snapshot.
	}
	if err != nil {
		return 0, err
	}
	var path [32768]uint16
	size := uint32(len(path))
	if err := windows.QueryFullProcessImageName(handle, 0, &path[0], &size); err != nil {
		exited, _ := waitForExit(handle, time.Time{})
		windows.CloseHandle(handle)
		if exited {
			return 0, nil
		}
		return 0, err
	}
	// Verify the snapshot against the actual handle before posting or forcing.
	if !strings.EqualFold(filepath.Base(windows.UTF16ToString(path[:size])), entry.Name) {
		windows.CloseHandle(handle)
		return 0, nil
	}
	return handle, nil
}

func waitForExit(handle windows.Handle, deadline time.Time) (bool, error) {
	var millis uint32
	if remaining := time.Until(deadline); remaining > 0 {
		millis = uint32((remaining + time.Millisecond - 1) / time.Millisecond)
	}
	result, err := windows.WaitForSingleObject(handle, millis)
	switch result {
	case windows.WAIT_OBJECT_0:
		return true, nil
	case uint32(windows.WAIT_TIMEOUT):
		return false, nil
	default:
		return false, winCallError(err)
	}
}

var (
	closeEnumerations sync.Map
	closeEnumID       atomic.Uintptr
	closeEnumCallback = syscall.NewCallback(func(hwnd win.HWND, id uintptr) uintptr {
		value, ok := closeEnumerations.Load(id)
		if !ok {
			return 1
		}
		var pid uint32
		win.GetWindowThreadProcessId(hwnd, &pid)
		if target := value.(map[uint32]*closeTarget)[pid]; target != nil {
			if win.IsWindowVisible(hwnd) {
				target.visible = append(target.visible, hwnd)
			} else if win.GetWindow(hwnd, win.GW_OWNER) == 0 {
				target.hidden = append(target.hidden, hwnd)
			}
		}
		return 1
	})
)

func collectCloseWindows(targets []*closeTarget) error {
	byPID := make(map[uint32]*closeTarget, len(targets))
	for _, target := range targets {
		byPID[target.pid] = target
	}
	id := closeEnumID.Add(1)
	closeEnumerations.Store(id, byPID)
	defer closeEnumerations.Delete(id)
	if r, _, err := procEnumWindows.Call(closeEnumCallback, id); r == 0 {
		return winCallError(err)
	}
	return nil
}

func utf16Ptr(s string) *uint16 {
	p, _ := syscall.UTF16PtrFromString(s)
	return p
}

func processEntries() ([]Info, error) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(snap)

	var pe windows.ProcessEntry32
	pe.Size = uint32(unsafe.Sizeof(pe))
	if err := windows.Process32First(snap, &pe); err != nil {
		return nil, err
	}
	var out []Info
	for {
		name := windows.UTF16ToString(pe.ExeFile[:])
		if name != "" {
			out = append(out, Info{PID: pe.ProcessID, Name: name})
		}
		if err := windows.Process32Next(snap, &pe); err != nil {
			if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
				return nil, err
			}
			return out, nil
		}
	}
}

func winCallError(err error) error {
	if err == nil || err == syscall.Errno(0) {
		return syscall.EINVAL
	}
	return err
}
