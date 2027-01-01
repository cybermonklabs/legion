package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func digest(data string) string {
	sum := sha256.Sum256([]byte(data))
	return hex.EncodeToString(sum[:])
}

func TestBuildRefusesAnInputThatItsPinDoesNotName(t *testing.T) {
	t.Parallel()
	native := machines[runtime.GOARCH] + "-linux-gnu"
	good := "6.8 7 " + digest("archive") + "\n"
	for name, c := range map[string]struct{ manifest, target, want string }{
		"digest":     {"6.8 7 " + digest("another") + "\n", native, "its pin says " + digest("another")},
		"size":       {"6.8 8 " + digest("archive") + "\n", native, "has 7 bytes, and its pin says 8"},
		"header":     {"6.8 7\n", native, "not a version, a size and a digest"},
		"patch path": {good + "../a.patch " + digest("") + "\n", native, "not a patch's file name and a digest"},
		"worker":     {good, "riscv64-linux-gnu", "needs a native riscv64 build worker"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			b := build{archive: filepath.Join(dir, "archive"), manifest: filepath.Join(dir, "manifest"), target: c.target}
			for path, text := range map[string]string{b.archive: "archive", b.manifest: c.manifest} {
				if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := b.run(); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("run() = %v, want an error with %q", err, c.want)
			}
		})
	}
}

func TestSetInterpreterReplacesTheFirstLineAlone(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "helper.sh")
	if err := os.WriteFile(path, []byte("#!/bin/sh -e\n#!second\nrest\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := setInterpreter(path, "/work/sh"); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := "#!/work/sh\n#!second\nrest\n"; string(got) != want {
		t.Errorf("the helper is %q, want %q", got, want)
	}
}
