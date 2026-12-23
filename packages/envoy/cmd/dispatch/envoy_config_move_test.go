package main

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestTheServerWritesTheMoveCommandOnALineThatRunsAsWritten(t *testing.T) {
	t.Parallel()
	for _, file := range []struct {
		kind, logged, newDir, oldFile, newFile string
	}{
		{"checkout warning", `level=WARN msg="dispatch: a checkout's .opencode/envoy.json is not read"`, ".envoy", ".opencode/envoy.json", ".envoy/envoy.json"},
		{"user file refusal", `level=ERROR msg="dispatch: load envoy config"`, ".config/legion", ".config/opencode/envoy.json", ".config/legion/envoy.json"},
	} {
		t.Run(file.kind, func(t *testing.T) {
			t.Parallel()
			for _, row := range []struct{ name, quoted string }{
				{"x y", "x y"},
				{"sq'x", `sq'\''x`},
				{`dq"x`, `dq"x`},
				{`back\slash`, `back\slash`},
				{"x'$(echo RAN)'y", `x'\''$(echo RAN)'\''y`},
				{"x$(echo RAN)y", "x$(echo RAN)y"},
			} {
				t.Run(row.name, func(t *testing.T) {
					t.Parallel()
					root := t.TempDir()
					if strings.Contains(root, "'") {
						t.Fatalf("the temporary directory %s holds a quote, so the expected command cannot be written as one quoted word", root)
					}
					dir := filepath.Join(root, row.name)
					oldPath, newPath := filepath.Join(dir, file.oldFile), filepath.Join(dir, file.newFile)
					if err := os.MkdirAll(filepath.Dir(oldPath), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(oldPath, []byte(`{"dispatch": {"serverUrl": "https://old.dispatch.example"}}`), 0o600); err != nil {
						t.Fatal(err)
					}
					cmd := releaseCommand(t, map[string]string{
						"HOME": dir, "XDG_CONFIG_HOME": filepath.Join(dir, ".config"),
						// A served address without the server's own URL stops the start right after the
						// config load, before the server opens any connection.
						"DISPATCH_SERVED_ORIGINS": "https://served.dispatch.example",
					})
					cmd.Dir = dir
					var stdout, stderr strings.Builder
					cmd.Stdout, cmd.Stderr = &stdout, &stderr
					var exit *exec.ExitError
					if err := cmd.Run(); !errors.As(err, &exit) || exit.ExitCode() != 1 {
						t.Fatalf("the server: %v, want exit 1\nstdout:\n%s\nstderr:\n%s", err, &stdout, &stderr)
					}

					word := func(rel string) string { return "'" + root + "/" + row.quoted + "/" + rel + "'" }
					want := "mkdir -p " + word(file.newDir) + " && mv " + word(file.oldFile) + " " + word(file.newFile)
					lines := strings.Split(stderr.String(), "\n")
					at := slices.Index(lines, want)
					if at < 0 {
						t.Fatalf("no line of the server's stderr is the command\n%s\nstderr:\n%s", want, &stderr)
					}
					if at == 0 || !strings.Contains(lines[at-1], file.logged) || !strings.Contains(lines[at-1], `fix="run the command on the next line"`) {
						t.Errorf("the line before the command is %q, want the %s pointing to the next line", lines[max(at-1, 0)], file.kind)
					}
					for index, line := range lines {
						if index != at && strings.Contains(line, " && mv ") {
							t.Errorf("stderr line %d holds the command a second time: %s", index+1, line)
						}
					}

					sh := exec.Command("sh", "-c", lines[at])
					sh.Dir = root
					if out, err := sh.CombinedOutput(); err != nil || len(out) != 0 {
						t.Fatalf("sh -c %s: %v, output %q; want no output", lines[at], err, out)
					}
					if entries, err := os.ReadDir(root); err != nil || len(entries) != 1 || entries[0].Name() != row.name {
						t.Errorf("%s holds %v (%v) after the command, want only %q", root, entries, err, row.name)
					}
					var files []string
					err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
						if err == nil && !entry.IsDir() {
							files = append(files, path)
						}
						return err
					})
					if err != nil || !slices.Equal(files, []string{newPath}) {
						t.Errorf("the files under %s after the command are %q (%v), want only %s", root, files, err, newPath)
					}
					if got, err := os.ReadFile(newPath); err != nil || !strings.Contains(string(got), "old.dispatch.example") {
						t.Errorf("%s after the command = %q (%v), want the moved file", newPath, got, err)
					}
				})
			}
		})
	}
}
