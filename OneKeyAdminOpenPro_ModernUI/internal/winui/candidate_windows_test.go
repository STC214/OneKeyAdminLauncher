package winui

import (
	"encoding/json"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"program-launch-manager/internal/config"
	"program-launch-manager/internal/process"

	"github.com/lxn/win"
	"golang.org/x/sys/windows"
)

func TestMain(m *testing.M) {
	exe, err := os.Executable()
	if err == nil && strings.HasPrefix(filepath.Base(exe), "okaudit-") {
		if _, err := os.Stat(exe + ".fixture"); err == nil {
			if err := os.WriteFile(exe+".ready", []byte("running"), 0600); err != nil {
				os.Exit(2)
			}
			time.Sleep(30 * time.Second)
			os.Exit(0)
		}
	}
	os.Exit(m.Run())
}

func eventually(t *testing.T, condition string, check func() bool) {
	t.Helper()
	for until := time.Now().Add(6 * time.Second); time.Now().Before(until); time.Sleep(15 * time.Millisecond) {
		if check() {
			return
		}
	}
	t.Fatalf("timed out: %s", condition)
}

func findCandidateWindow(pid uint32, class string) uintptr {
	auditWindowMu.Lock()
	auditFoundWindow, auditWindowClass = 0, class
	auditWindowMu.Unlock()
	winEnum := user32.NewProc("EnumWindows")
	winEnum.Call(auditWindowCallback, uintptr(pid))
	auditWindowMu.RLock()
	defer auditWindowMu.RUnlock()
	return auditFoundWindow
}

var (
	auditWindowMu       sync.RWMutex
	auditFoundWindow    uintptr
	auditWindowClass    string
	auditWindowCallback = syscall.NewCallback(func(hwnd win.HWND, pid uintptr) uintptr {
		var actual uint32
		win.GetWindowThreadProcessId(hwnd, &actual)
		if actual != uint32(pid) || !win.IsWindowVisible(hwnd) {
			return 1
		}
		var class [64]uint16
		win.GetClassName(hwnd, &class[0], len(class))
		auditWindowMu.Lock()
		defer auditWindowMu.Unlock()
		if windows.UTF16ToString(class[:]) != auditWindowClass {
			return 1
		}
		auditFoundWindow = uintptr(hwnd)
		return 0
	})
)

var auditCandidate = flag.String("candidate", "", "path to the Windows executable to audit")

func TestCandidateDesktop(t *testing.T) {
	candidate := *auditCandidate
	if candidate == "" {
		t.Skip("pass -args -candidate with the validated Windows executable")
	}
	dir := t.TempDir()
	copyFile := func(src, dst string) {
		t.Helper()
		payload, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, payload, 0600); err != nil {
			t.Fatal(err)
		}
	}
	exe := filepath.Join(dir, "candidate.exe")
	copyFile(candidate, exe)
	testExe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	fixture := func(role string) string {
		t.Helper()
		path := filepath.Join(dir, "okaudit-"+filepath.Base(filepath.Dir(dir))+"-"+role+".exe")
		copyFile(testExe, path)
		if err := os.WriteFile(path+".fixture", nil, 0600); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = process.CloseByNamesWithGrace([]string{filepath.Base(path)}, 0) })
		return path
	}
	enabled, disabled := fixture("on"), fixture("off")
	cfg := config.DefaultFile()
	cfg.Window.W, cfg.Window.H = 900, 420
	cfg.Programs = []config.ProgramItem{{Path: enabled, Enabled: true}, {Path: disabled}}
	for range 14 {
		cfg.Programs = append(cfg.Programs, config.ProgramItem{Path: "disabled-placeholder.exe"})
	}
	file := filepath.Join(dir, "launcher_config.json")
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}

	startCandidate := func() (uintptr, <-chan error) {
		t.Helper()
		cmd := exec.Command(exe)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait(); close(done) }()
		t.Cleanup(func() { _ = cmd.Process.Kill(); <-done })
		var hwnd uintptr
		eventually(t, "candidate main window", func() bool {
			hwnd = findCandidateWindow(uint32(cmd.Process.Pid), "ProgramLaunchManagerGo")
			return hwnd != 0
		})
		return hwnd, done
	}
	closeCandidate := func(hwnd uintptr, done <-chan error) {
		t.Helper()
		procPostMessage.Call(hwnd, WM_CLOSE, 0, 0)
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("candidate exit: %v", err)
			}
		case <-time.After(6 * time.Second):
			t.Fatal("candidate did not exit")
		}
	}
	hwnd, done := startCandidate()
	hGrace := uintptr(win.GetDlgItem(win.HWND(hwnd), idCloseGrace))
	if got := auditText(hGrace); got != "700" {
		t.Fatalf("initial close settings text = %q", got)
	}
	var pid uint32
	win.GetWindowThreadProcessId(win.HWND(hwnd), &pid)
	procPostMessage.Call(hwnd, WM_COMMAND, ID_START, 0)
	eventually(t, "enabled EXE launched through ShellExecuteEx", func() bool {
		_, err := os.Stat(enabled + ".ready")
		return err == nil && process.IsRunning(filepath.Base(enabled))
	})
	if _, err := os.Stat(disabled + ".ready"); !os.IsNotExist(err) {
		t.Fatalf("disabled EXE launched or unreadable: %v", err)
	}
	hStart := uintptr(win.GetDlgItem(win.HWND(hwnd), ID_START))
	eventually(t, "launch button re-enabled", func() bool { return win.IsWindowEnabled(win.HWND(hStart)) })

	typeGrace := func(input, want string) {
		t.Helper()
		procSendMessage.Call(hGrace, emSetSel, 0, ^uintptr(0))
		if input == "" {
			procSendMessage.Call(hGrace, win.WM_CHAR, 8, 0) // Backspace.
		}
		for _, ch := range input {
			procSendMessage.Call(hGrace, win.WM_CHAR, uintptr(ch), 0)
		}
		if got := auditText(hGrace); got != want {
			t.Fatalf("typed %q, got %q, want %q", input, got, want)
		}
	}
	replaceGrace := func(raw, want string) {
		t.Helper()
		procSendMessage.Call(hGrace, win.WM_SETTEXT, 0, uintptr(unsafe.Pointer(utf16Ptr(raw))))
		if got := auditText(hGrace); got != want {
			t.Fatalf("replaced field with %q, got %q, want %q", raw, got, want)
		}
	}
	dismissValidation := func(action uintptr, input string) {
		t.Helper()
		procPostMessage.Call(hwnd, WM_COMMAND, action, 0)
		var alert uintptr
		eventually(t, "validation warning for "+input, func() bool {
			alert = findCandidateWindow(pid, "#32770")
			return alert != 0
		})
		procPostMessage.Call(alert, WM_CLOSE, 0, 0)
		eventually(t, "validation dialog dismissed", func() bool { return findCandidateWindow(pid, "#32770") == 0 })
	}
	typeGrace("-120", "120")
	typeGrace("abc", "120")
	replaceGrace("-10000", "10000")
	replaceGrace("−120", "120")
	procSendMessage.Call(hwnd, WM_COMMAND, uintptr(EN_KILLFOCUS<<16|idCloseGrace), hGrace)
	eventually(t, "normalized setting automatically persisted", func() bool {
		saved, err := os.ReadFile(file)
		var prior config.File
		return err == nil && json.Unmarshal(saved, &prior) == nil && prior.CloseGraceMS == 120
	})
	for _, input := range []string{"abc", "1.5", "-1.5", "10001", "-10001", "10x", "--1"} {
		replaceGrace(input, "120")
		dismissValidation(ID_STOP, input)
		if !process.IsRunning(filepath.Base(enabled)) {
			t.Fatalf("invalid close request %q stopped a program", input)
		}
	}
	dismissValidation(ID_SAVE, "--1")
	typeGrace("", "")
	dismissValidation(ID_STOP, "empty")
	savedBeforeClose, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var prior config.File
	if err := json.Unmarshal(savedBeforeClose, &prior); err != nil || prior.CloseGraceMS != 120 {
		t.Fatalf("invalid edit replaced the previous wait value: %d, err=%v", prior.CloseGraceMS, err)
	}

	procPostMessage.Call(hwnd, WM_COMMAND, rowBase+5, 0)
	var picker uintptr
	eventually(t, "process picker opened", func() bool {
		picker = findCandidateWindow(pid, "ProgramLaunchProcessDialog")
		return picker != 0
	})
	list := uintptr(win.GetDlgItem(win.HWND(picker), 301))
	const lbGetCount = 0x018B
	count := int(procSendMessageUint(list, lbGetCount, 0, 0))
	choice := -1
	for i := range count {
		var text [4096]uint16
		procSendMessage.Call(list, LB_GETTEXT, uintptr(i), uintptr(unsafe.Pointer(&text[0])))
		if strings.HasPrefix(windows.UTF16ToString(text[:]), filepath.Base(enabled)+"    PID ") {
			choice = i
			break
		}
	}
	if choice < 0 {
		t.Fatal("controlled process missing from picker")
	}
	procSendMessage.Call(list, LB_SETCURSEL, uintptr(choice), 0)
	procPostMessage.Call(picker, WM_COMMAND, 302, 0)
	eventually(t, "process picker closed", func() bool { return findCandidateWindow(pid, "ProgramLaunchProcessDialog") == 0 })

	replaceGrace("-0", "0")
	procPostMessage.Call(hwnd, WM_COMMAND, ID_STOP, 0)
	eventually(t, "configured process actually exited", func() bool { return !process.IsRunning(filepath.Base(enabled)) })

	procSendMessage.Call(hwnd, WM_VSCROLL, SB_BOTTOM, 0)
	hLastPath := uintptr(win.GetDlgItem(win.HWND(hwnd), rowBase+2))
	if got := auditText(hLastPath); got != "disabled-placeholder.exe" {
		t.Fatalf("bottom scroll did not rebind path: %q", got)
	}
	procSendMessage.Call(hLastPath, win.WM_SETTEXT, 0, uintptr(unsafe.Pointer(utf16Ptr("edited-after-scroll.exe"))))
	procSendMessage.Call(hwnd, WM_VSCROLL, SB_TOP, 0)
	closeCandidate(hwnd, done)
	saved, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var loaded config.File
	if err := json.Unmarshal(saved, &loaded); err != nil {
		t.Fatal(err)
	}
	if loaded.CloseGraceMS != 0 || len(loaded.Programs) != 16 || loaded.Programs[0].Path != enabled || loaded.Programs[0].SelectedProcess != filepath.Base(enabled) {
		t.Fatalf("wrong persisted configuration: %+v", loaded)
	}
	foundEdit := false
	for _, item := range loaded.Programs {
		foundEdit = foundEdit || item.Path == "edited-after-scroll.exe"
	}
	if !foundEdit {
		t.Fatal("edit in recycled row did not persist")
	}
	hwnd, done = startCandidate()
	if got := auditText(uintptr(win.GetDlgItem(win.HWND(hwnd), idCloseGrace))); got != "0" {
		t.Fatalf("reopened close settings text = %q", got)
	}
	closeCandidate(hwnd, done)
	t.Log("real packaged EXE: settings, ShellExecuteEx launch, disabled item, close, scrolling, save and restart passed")
}

// Read child controls using WM_GETTEXT; GetWindowText cannot read another
// process's edit control.
func auditText(hwnd uintptr) string {
	var buf [4096]uint16
	procSendMessage.Call(hwnd, WM_GETTEXT, uintptr(len(buf)), uintptr(unsafe.Pointer(&buf[0])))
	return windows.UTF16ToString(buf[:])
}
