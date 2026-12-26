package config

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"golang.org/x/sys/windows"
)

func TestMalformedConfigIsNotOverwritten(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "launcher_config.json")
	original := []byte(`{"programs":[`)
	if err := os.WriteFile(path, original, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadFromPaths(path, filepath.Join(dir, "legacy.json")); err == nil {
		t.Fatal("loadFromPaths() should reject malformed JSON")
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, original) {
		t.Fatalf("malformed config was changed: %q", got)
	}
}

func TestSaveToPathRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "launcher_config.json")
	want := File{Programs: []ProgramItem{{Path: `C:\\Tools\\tool.exe`, ProcessName: "tool.exe", Enabled: true}}, Window: DefaultWindow()}
	if err := saveToPath(path, want); err != nil {
		t.Fatal(err)
	}
	got, err := readAny(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("readAny() = %#v, want %#v", got, want)
	}
	matches, err := filepath.Glob(filepath.Join(filepath.Dir(path), ".launcher_config-*.tmp"))
	if err != nil || len(matches) != 0 {
		t.Fatalf("temporary files remain: %v, err=%v", matches, err)
	}
}

func TestLoadFromPathsMigratesLegacyConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "launcher_config.json")
	legacy := filepath.Join(dir, "data", "launcher_config.json")
	if err := os.MkdirAll(filepath.Dir(legacy), 0755); err != nil {
		t.Fatal(err)
	}
	want := File{Programs: []ProgramItem{{Path: `C:\Tools\legacy.exe`, Enabled: true}}, Window: DefaultWindow(), CloseGraceMS: DefaultCloseGraceMS}
	data := []byte(`[{"path":"C:\\Tools\\legacy.exe","enabled":true}]`)
	if err := os.WriteFile(legacy, data, 0644); err != nil {
		t.Fatal(err)
	}
	got, err := loadFromPaths(path, legacy)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("loadFromPaths() = %#v, want %#v", got, want)
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Fatalf("legacy config still exists: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("migrated config missing: %v", err)
	}
}

func TestCloseGraceConfigCompatibility(t *testing.T) {
	path := filepath.Join(t.TempDir(), "launcher_config.json")
	for _, tc := range []struct {
		json string
		want int
		ok   bool
	}{
		{`{"programs":[]}`, DefaultCloseGraceMS, true},
		{`{"programs":[],"close_grace_ms":0}`, 0, true},
		{`{"programs":[],"close_grace_ms":10000}`, 10000, true},
		{`{"programs":[],"close_grace_ms":-1}`, 0, false},
		{`{"programs":[],"close_grace_ms":10001}`, 0, false},
		{`null`, 0, false},
	} {
		if err := os.WriteFile(path, []byte(tc.json), 0600); err != nil {
			t.Fatal(err)
		}
		cfg, err := readAny(path)
		if (err == nil) != tc.ok || tc.ok && cfg.CloseGraceMS != tc.want {
			t.Errorf("%s: grace=%d, err=%v", tc.json, cfg.CloseGraceMS, err)
		}
	}
}

func TestSaveLockedConfigPreservesOriginalAndRetries(t *testing.T) {
	path := filepath.Join(t.TempDir(), "launcher_config.json")
	old := DefaultFile()
	if err := saveToPath(path, old); err != nil {
		t.Fatal(err)
	}
	ptr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := windows.CreateFile(ptr, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if lock != 0 {
			windows.CloseHandle(lock)
		}
	}()
	next := old
	next.CloseGraceMS = 0
	if err := saveToPath(path, next); err == nil {
		t.Fatal("replacement should fail while the old file denies deletion")
	}
	if got, err := readAny(path); err != nil || got.CloseGraceMS != DefaultCloseGraceMS {
		t.Fatalf("prior configuration damaged: %v, %v", got, err)
	}
	if matches, err := filepath.Glob(filepath.Join(filepath.Dir(path), ".launcher_config-*.tmp")); err != nil || len(matches) != 0 {
		t.Fatalf("temporary files remain: %v, err=%v", matches, err)
	}
	windows.CloseHandle(lock)
	lock = 0
	if err := saveToPath(path, next); err != nil {
		t.Fatal(err)
	}
	if got, err := readAny(path); err != nil || got.CloseGraceMS != 0 {
		t.Fatalf("retry not persisted: %v, %v", got, err)
	}
}
