package chrome

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInstalledProfile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Last Version"), []byte("136.0.7103.114\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if d, v := InstalledProfile(dir); d != dir || v != "136.0.7103.114" {
		t.Fatalf("got %q %q", d, v)
	}
	if d, v := InstalledProfile(filepath.Join(dir, "missing")); d != "" || v != "" {
		t.Fatalf("missing dir: got %q %q", d, v)
	}
}
