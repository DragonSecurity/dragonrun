package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func oldBinary(t *testing.T) string {
	t.Helper()
	self := filepath.Join(t.TempDir(), "dragonrun")
	if err := os.WriteFile(self, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	return self
}

// assertOnly checks self's contents and that no staging directory survived.
func assertOnly(t *testing.T, self, want string) {
	t.Helper()
	got, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Errorf("binary = %q, want %q", got, want)
	}
	entries, err := os.ReadDir(filepath.Dir(self))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Errorf("left %d entries beside the binary, want just the binary", len(entries))
	}
}

func TestReplaceBinaryReplacesInPlace(t *testing.T) {
	self := oldBinary(t)
	err := replaceBinary(self, func(dir string) error {
		return os.WriteFile(filepath.Join(dir, "some-fork"), []byte("new"), 0o755)
	})
	if err != nil {
		t.Fatal(err)
	}
	assertOnly(t, self, "new")
	info, err := os.Stat(self)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o100 == 0 {
		t.Errorf("replacement is not executable: %v", info.Mode())
	}
}

func TestReplaceBinaryKeepsOldOnFailure(t *testing.T) {
	boom := errors.New("boom")
	for name, tc := range map[string]struct {
		install func(string) error
		is      error
	}{
		"install fails":   {func(string) error { return boom }, boom},
		"nothing written": {func(string) error { return nil }, nil},
	} {
		t.Run(name, func(t *testing.T) {
			self := oldBinary(t)
			err := replaceBinary(self, tc.install)
			if err == nil {
				t.Fatal("want an error")
			}
			if tc.is != nil && !errors.Is(err, tc.is) {
				t.Errorf("err = %v, want %v", err, tc.is)
			}
			assertOnly(t, self, "old")
		})
	}
}

func TestInGoBuildDir(t *testing.T) {
	for path, want := range map[string]bool{
		"/tmp/go-build123/b001/exe/dragonrun":                true,
		"/Users/x/Library/Caches/go-build/ab/ab-d/dragonrun": true,
		"/Users/x/.local/bin/dragonrun":                      false,
		"/usr/local/bin/go-build-thing":                      false,
	} {
		if got := inGoBuildDir(path); got != want {
			t.Errorf("inGoBuildDir(%q) = %v, want %v", path, got, want)
		}
	}
}
