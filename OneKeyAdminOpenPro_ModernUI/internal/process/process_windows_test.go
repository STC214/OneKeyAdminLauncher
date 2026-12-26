package process

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/lxn/win"
)

func TestLaunchRejectsEmbeddedNUL(t *testing.T) {
	if err := Launch("bad\x00path.exe", false); err == nil {
		t.Fatal("Launch() should reject a path containing NUL")
	}
}

func TestLaunchRejectsEmptyPath(t *testing.T) {
	if err := Launch("   ", false); err == nil {
		t.Fatal("Launch() should reject an empty path")
	}
}

func TestLaunchRejectsMissingFileAndDirectory(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.exe")
	if err := Launch(missing, false); err == nil || !strings.Contains(err.Error(), "程序文件不存在") {
		t.Fatalf("Launch(missing) = %v", err)
	}
	if err := Launch(t.TempDir(), false); err == nil || !strings.Contains(err.Error(), "程序路径是目录") {
		t.Fatalf("Launch(directory) = %v", err)
	}
}

func TestCloseByNameIgnoresEmptyAndMissingProcess(t *testing.T) {
	if err := CloseByName(""); err != nil {
		t.Fatalf("CloseByName(empty) = %v", err)
	}
	if err := CloseByName("__one_key_admin_open_missing_process__.exe"); err != nil {
		t.Fatalf("CloseByName(missing) = %v", err)
	}
}

func TestCloseByNamesIgnoresEmptyDuplicateAndMissingProcesses(t *testing.T) {
	err := CloseByNames([]string{"", "  ", "__one_key_admin_open_missing_process__.exe", "__ONE_KEY_ADMIN_OPEN_MISSING_PROCESS__.EXE"})
	if err != nil {
		t.Fatalf("CloseByNames(missing) = %v", err)
	}
}

func TestCloseBatchFixtures(t *testing.T) {
	for _, mode := range []string{"headless", "graceful", "stubborn", "hidden", "zero", "custom"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			testExe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(testExe)
			if err != nil {
				t.Fatal(err)
			}
			name := "launcher-fixture-" + filepath.Base(filepath.Dir(dir)) + "-" + mode + ".exe"
			exe := filepath.Join(dir, name)
			if err := os.WriteFile(exe, data, 0600); err != nil {
				t.Fatal(err)
			}
			for i := range 2 { // Same executable name, distinct running processes.
				ready := filepath.Join(dir, string(rune('a'+i)))
				cmd := exec.Command(exe, "-test.run=^TestCloseFixtureChild$")
				// The race runtime normally sleeps 1 s after main exits. The
				// fixture measures when WM_CLOSE lets the process actually exit.
				raceOpts := strings.TrimSpace(os.Getenv("GORACE") + " atexit_sleep_ms=0")
				cmd.Env = append(os.Environ(), "LAUNCHER_TEST_READY="+ready, "LAUNCHER_TEST_MODE="+mode, "GORACE="+raceOpts)
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				done := make(chan error, 1)
				go func() { done <- cmd.Wait(); close(done) }()
				t.Cleanup(func() {
					_ = cmd.Process.Kill()
					<-done
				})
				for deadline := time.Now().Add(5 * time.Second); ; {
					if _, err := os.Stat(ready); err == nil {
						break
					}
					select {
					case err := <-done:
						t.Fatalf("child exited before ready: %v", err)
					default:
					}
					if time.Now().After(deadline) {
						t.Fatal("child did not start")
					}
					time.Sleep(10 * time.Millisecond)
				}
				defer func() {
					select {
					case err := <-done:
						if mode == "graceful" || mode == "hidden" {
							if err != nil {
								t.Errorf("%s should exit normally: %v", mode, err)
							}
						} else if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 1 {
							t.Errorf("%s should exit via forced termination, got %v", mode, err)
						}
					case <-time.After(2 * time.Second):
						t.Errorf("%s fixture did not exit", mode)
					}
				}()
			}
			start := time.Now()
			switch mode {
			case "zero":
				err = CloseByNamesWithGrace([]string{name, strings.ToUpper(name)}, 0)
			case "custom":
				err = CloseByNamesWithGrace([]string{name, strings.ToUpper(name)}, 1200*time.Millisecond)
			default:
				err = CloseByNames([]string{name, strings.ToUpper(name)})
			}
			elapsed := time.Since(start)
			t.Logf("%s: %v (err=%v)", mode, elapsed, err)
			if err != nil {
				t.Error(err)
			}
			if mode == "headless" && elapsed > time.Second || mode == "stubborn" && (elapsed < 500*time.Millisecond || elapsed > 2*time.Second) || mode == "zero" && elapsed > 500*time.Millisecond {
				t.Errorf("%s: outside expected close latency: %v", mode, elapsed)
			}
			if mode == "custom" && (elapsed < 1100*time.Millisecond || elapsed > 2400*time.Millisecond) {
				t.Errorf("custom grace period not respected: %v", elapsed)
			}
		})
	}
}

func TestCloseFixtureChild(t *testing.T) {
	ready := os.Getenv("LAUNCHER_TEST_READY")
	if ready == "" {
		return
	}
	mode := os.Getenv("LAUNCHER_TEST_MODE")
	runtime.LockOSThread()
	if mode != "headless" {
		class := utf16Ptr("OneKeyLauncherCloseFixture")
		instance := win.GetModuleHandle(nil)
		wc := win.WNDCLASSEX{
			CbSize: uint32(unsafe.Sizeof(win.WNDCLASSEX{})), HInstance: instance, LpszClassName: class,
			LpfnWndProc: syscall.NewCallback(func(hwnd win.HWND, message uint32, wParam, lParam uintptr) uintptr {
				if message == win.WM_CLOSE {
					if mode != "stubborn" && mode != "custom" {
						win.PostQuitMessage(0)
					}
					return 0
				}
				return win.DefWindowProc(hwnd, message, wParam, lParam)
			}),
		}
		if win.RegisterClassEx(&wc) == 0 {
			t.Fatal("fixture class registration failed")
		}
		style := uint32(win.WS_OVERLAPPEDWINDOW)
		if mode != "hidden" {
			style |= win.WS_VISIBLE
		}
		if win.CreateWindowEx(0, class, class, style, 10, 10, 220, 100, 0, 0, instance, nil) == 0 {
			t.Fatal("fixture window creation failed")
		}
	}
	if err := os.WriteFile(ready, []byte("ready"), 0600); err != nil {
		t.Fatal(err)
	}
	if mode == "headless" {
		time.Sleep(time.Minute)
		return
	}
	var msg win.MSG
	for win.GetMessage(&msg, 0, 0, 0) > 0 {
		win.DispatchMessage(&msg)
	}
}

func TestCloseHandleRejectsPIDNameMismatch(t *testing.T) {
	handle, err := openCloseHandle(Info{PID: uint32(os.Getpid()), Name: "not-the-current-process.exe"})
	if err != nil || handle != 0 {
		t.Fatalf("openCloseHandle(mismatch) = %v, %v", handle, err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := CloseByName(filepath.Base(exe)); err == nil || !strings.Contains(err.Error(), "启动管理器本身") {
		t.Fatalf("CloseByName(self) = %v", err)
	}
}
