package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"hotspot/core/internal/release/apktest"
)

// The service installs nothing from the inbox that is not a signed release: the request goes, and the window is
// told why.
func TestInboxTakesOnlySignedReleases(t *testing.T) {
	t.Setenv("ProgramData", t.TempDir())
	if err := os.MkdirAll(inboxDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if !requestWaitingAfter(t, []byte("MZ not a release")) {
		t.Fatal("the request was not seen")
	}
	takeRequest(47)
	if requestWaiting() {
		t.Fatal("the request stayed")
	}
	raw, err := os.ReadFile(resultPath())
	if err != nil {
		t.Fatal(err)
	}
	var r requestResult
	if json.Unmarshal(raw, &r) != nil || r.Error == "" || r.Name != "" || r.At == 0 {
		t.Fatalf("result %s", raw)
	}
	if _, err := os.Stat(installedExe()); err == nil {
		t.Fatal("something was installed")
	}
}

func requestWaitingAfter(t *testing.T, data []byte) bool {
	t.Helper()
	if err := os.WriteFile(requestPath(), data, 0o644); err != nil {
		t.Fatal(err)
	}
	return requestWaiting()
}

// The inbox's access list lets a user's process hand over a release and take its own file back.
func TestInboxLetsUsersHandOver(t *testing.T) {
	t.Setenv("ProgramData", t.TempDir())
	if err := os.MkdirAll(dataDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := ensureInbox(); err != nil {
		t.Fatal(err)
	}
	part := requestPath() + ".part"
	if err := os.WriteFile(part, []byte("MZ"), 0o644); err != nil {
		t.Fatalf("a user cannot add a file: %v", err)
	}
	if err := os.Rename(part, requestPath()); err != nil {
		t.Fatalf("a user cannot name it: %v", err)
	}
	if err := os.Remove(requestPath()); err != nil {
		t.Fatalf("a user cannot take it back: %v", err)
	}
}

// The APK beside a program the window installs goes along, and is kept for the phones once that release runs.
func TestAPKComesAlong(t *testing.T) {
	t.Setenv("ProgramData", t.TempDir())
	if err := os.MkdirAll(inboxDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	folder := t.TempDir()
	program := filepath.Join(folder, "AleShare.exe")
	if err := os.WriteFile(filepath.Join(folder, "AleShare.apk"), apktest.APK(55), 0o644); err != nil {
		t.Fatal(err)
	}
	waits := func() bool { _, err := os.Stat(apkInPath()); return err == nil }
	kept := func() bool { _, err := os.Stat(keptAPK()); return err == nil }

	handOverAPK(program, 54)
	if waits() {
		t.Fatal("the APK of another release was handed over")
	}
	handOverAPK(program, 55)
	if !waits() {
		t.Fatal("the APK was not handed over")
	}
	takeAPK(54) // the old program still runs
	if !waits() || kept() {
		t.Fatalf("before the program: waits %v, kept %v", waits(), kept())
	}
	takeAPK(55)
	if waits() || !kept() || loadReleases().APK != 55 {
		t.Fatalf("after the program: waits %v, kept %v, release %d", waits(), kept(), loadReleases().APK)
	}
	if left, _ := filepath.Glob(filepath.Join(dataDir(), "*.part")); len(left) > 0 {
		t.Fatalf("left behind: %v", left)
	}
}

// A file that is no APK, one of an older release, and one whose program never came do not stay and are not kept.
func TestInboxAPKRefused(t *testing.T) {
	t.Setenv("ProgramData", t.TempDir())
	if err := os.MkdirAll(inboxDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		data []byte
		age  time.Duration
	}{
		"no APK":     {[]byte("text"), 0},
		"older":      {apktest.APK(53), 0},
		"never came": {apktest.APK(99), 2 * apkStays},
	} {
		if err := os.WriteFile(apkInPath(), c.data, 0o644); err != nil {
			t.Fatal(err)
		}
		at := time.Now().Add(-c.age)
		if err := os.Chtimes(apkInPath(), at, at); err != nil {
			t.Fatal(err)
		}
		takeAPK(55)
		if _, err := os.Stat(apkInPath()); err == nil {
			t.Errorf("%s: the file stayed", name)
		}
		if _, err := os.Stat(keptAPK()); err == nil {
			t.Errorf("%s: the file was kept", name)
		}
	}
}
