package hosttool

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func Path(name string) (string, error) {
	path := os.Getenv("PATH")
	for _, dir := range filepath.SplitList(path) {
		if !filepath.IsAbs(dir) {
			continue
		}
		candidate := filepath.Join(dir, name)
		if info, err := os.Stat(candidate); err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
			continue
		}
		target, err := filepath.EvalSymlinks(candidate)
		if err != nil {
			return "", fmt.Errorf("hosttool: resolve %s: %w", candidate, err)
		}
		if filepath.Base(target) != "mise" {
			return candidate, nil
		}
		out, err := exec.Command(target, "which", name).Output()
		if program := strings.TrimSpace(string(out)); err == nil && filepath.IsAbs(program) {
			if _, err := os.Stat(program); err == nil {
				return program, nil
			}
		}
	}
	return "", fmt.Errorf("hosttool: no %s on PATH that is not a mise shim naming none: %s", name, path)
}

func LinkDir(t testing.TB, name string) (dir, program string) {
	t.Helper()
	program, err := Path(name)
	if err != nil {
		t.Fatal(err)
	}
	dir = t.TempDir()
	if err := os.Symlink(program, filepath.Join(dir, name)); err != nil {
		t.Fatal(err)
	}
	return dir, program
}
