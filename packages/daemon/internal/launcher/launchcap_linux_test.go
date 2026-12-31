//go:build linux

package launcher

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLaunchReporterCapability(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, symptom string
	}{
		{name: "missing manifest"},
		{name: "matching chain"},
		{name: "changed bytes", symptom: "digest"},
		{name: "wrong helper bytes", symptom: "theorem-session"},
		{name: "wrong owner", symptom: "owner"},
		{name: "symlink", symptom: "symlink"},
		{name: "writable path", symptom: "writable"},
		{name: "bad schema", symptom: "unexpected"},
		{name: "duplicate field", symptom: "duplicate"},
		{name: "wrong version", symptom: "version"},
		{name: "oversize", symptom: "size"},
		{name: "mismatched entry", symptom: "entry"},
		{name: "shell is not compiled backing", symptom: "ELF"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			root, filename, manifest := writeLaunchCapabilityFixture(t)
			write := func(name, content string, mode os.FileMode) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(root.Name(), name), []byte(content), mode); err != nil {
					t.Fatal(err)
				}
			}
			entry := "/opt/agent/omp/omp"
			owner := uint32(os.Geteuid())
			switch row.name {
			case "matching chain":
			case "missing manifest":
				if err := os.Remove(filename); err != nil {
					t.Fatal(err)
				}
			case "changed bytes":
				write("opt/agent/omp/omp-reaper", "#!/usr/bin/python3 -I\nprint('other')\n", 0o755)
			case "wrong helper bytes":
				write("usr/local/bin/theorem-session", "\x7fELFwrong helper\n", 0o755)
			case "wrong owner":
				owner++
			case "symlink":
				backing := filepath.Join(root.Name(), "opt/agent/omp/omp.real")
				if err := os.Rename(backing, backing+".target"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("omp.real.target", backing); err != nil {
					t.Fatal(err)
				}
			case "writable path":
				if err := os.Chmod(filepath.Join(root.Name(), "opt/agent"), 0o775); err != nil {
					t.Fatal(err)
				}
			case "bad schema", "duplicate field", "wrong version", "oversize":
				mutation := map[string]string{
					"bad schema":      strings.Replace(manifest, `"version":1`, `"version":1,"extra":true`, 1),
					"duplicate field": strings.Replace(manifest, `"version":1`, `"version":1,"version":1`, 1),
					"wrong version":   strings.Replace(manifest, `"version":1`, `"version":2`, 1),
					"oversize":        manifest + strings.Repeat(" ", 4096),
				}[row.name]
				write("opt/agent/omp/launch-report-v1.json", mutation, 0o644)
			case "mismatched entry":
				entry = "/other/omp"
			case "shell is not compiled backing":
				write("opt/omp/bin/omp.real", "#!/bin/sh\n", 0o755)
			}
			ok, err := verifyLaunchReporter(root, owner, entry)
			if want := row.name == "matching chain"; ok != want {
				t.Fatalf("capability = %t, %v; want available %t", ok, err, want)
			}
			if row.symptom == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), row.symptom) {
				t.Fatalf("bad capability returned %v; want a refusal naming %q", err, row.symptom)
			}
		})
	}
}

func writeLaunchCapabilityFixture(t *testing.T) (*os.File, string, string) {
	t.Helper()
	dir := t.TempDir()
	const outer = "#!/bin/sh\n# agent-session omp wrapper: fixture\nexec /opt/agent/omp/omp.real \"$@\"\n"
	const wrapper = "#!/bin/sh\nexec /opt/agent/omp/omp-reaper /opt/omp/bin/omp.real \"$@\"\n"
	const reaper = "#!/usr/bin/python3 -I\nprint('fixture')\n"
	const sessionHelper = "\x7fELFfixture theorem-session\n"
	for name, content := range map[string]string{
		"opt/agent/omp/omp": outer, "opt/agent/omp/omp.real": wrapper, "opt/agent/omp/omp-reaper": reaper,
		"usr/local/bin/theorem-session": sessionHelper, "opt/omp/bin/omp.real": "\x7fELFfixture OMP\n",
		"usr/bin/dash": "\x7fELFdash", "usr/bin/python3.13": "\x7fELFpython",
		"usr/bin/readlink": "\x7fELFreadlink", "usr/bin/dirname": "\x7fELFdirname", "usr/bin/timeout": "\x7fELFtimeout",
		"opt/agent/session-home": "#!/bin/sh\nexit 0\n", "opt/agent/omp/omp-settings-files": "#!/bin/sh\nexit 0\n",
		"opt/agent/farm-kubeconfig": "#!/bin/sh\nexit 0\n", "opt/agent/omp/route-drift": "#!/bin/sh\nexit 0\n",
	} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, target := range map[string]string{
		"bin": "usr/bin", "usr/bin/sh": "dash", "usr/bin/python3": "python3.13", "opt/omp/bin/omp": "/opt/agent/omp/omp",
	} {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	manifest := fmt.Sprintf(`{"version":1,"outer_sha256":"%x","wrapper_sha256":"%x","reaper_sha256":"%x","session_helper_sha256":"%x"}`,
		sha256.Sum256([]byte(outer)), sha256.Sum256([]byte(wrapper)), sha256.Sum256([]byte(reaper)), sha256.Sum256([]byte(sessionHelper)))
	filename := filepath.Join(dir, "opt/agent/omp/launch-report-v1.json")
	if err := os.WriteFile(filename, []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	root, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return root, filename, manifest
}
