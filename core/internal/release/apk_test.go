package release

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"hotspot/core/internal/release/apktest"
)

func TestAPKCode(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, files map[string][]byte) string {
		var buf bytes.Buffer
		z := zip.NewWriter(&buf)
		for n, data := range files {
			w, _ := z.Create(n)
			w.Write(data)
		}
		z.Close()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	manifest := apktest.Manifest(39)
	if got := APKCode(write("AleShare.apk", map[string][]byte{"classes.dex": []byte("dex"), "AndroidManifest.xml": manifest})); got != 39 {
		t.Fatalf("APKCode = %d, want 39", got)
	}
	if got := APKCode(write("empty.apk", map[string][]byte{"classes.dex": []byte("dex")})); got != 0 {
		t.Fatalf("an APK without a manifest is release %d", got)
	}
	notZip := filepath.Join(dir, "text.apk")
	os.WriteFile(notZip, []byte("not an archive"), 0o644)
	if got := APKCode(notZip); got != 0 {
		t.Fatalf("a file that is no archive is release %d", got)
	}
	for cut := 0; cut < len(manifest); cut += 7 { // a broken manifest must not crash the reader
		_ = manifestVersionCode(manifest[:cut])
	}
	if got := manifestVersionCode(manifest[:len(manifest)-4]); got != 0 {
		t.Fatalf("a cut manifest is release %d", got)
	}
}
