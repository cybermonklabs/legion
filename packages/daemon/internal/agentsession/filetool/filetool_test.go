package filetool_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/filetool"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/tools"
)

func args(t *testing.T, v any) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func run(t *testing.T, name string, a any) (string, int) {
	t.Helper()
	var out bytes.Buffer
	code := filetool.Main(name, bytes.NewReader(args(t, a)), &out)
	return out.String(), code
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestWritesRespectWorkspaceModes(t *testing.T) {
	// Not parallel: syscall.Umask changes permissions for the whole process.
	previous := syscall.Umask(0o077)
	defer syscall.Umask(previous)
	path := filepath.Join(t.TempDir(), "file")
	write := func(content string) {
		t.Helper()
		if out, code := run(t, filetool.Write, map[string]string{"path": path, "content": content}); code != 0 {
			t.Fatalf("write: %d %s", code, out)
		}
	}
	checkMode := func(want os.FileMode) {
		t.Helper()
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Errorf("the write did not respect workspace permissions: got %04o, want %04o", got, want)
		}
	}
	write("new")
	checkMode(0o600)
	if err := os.Chmod(path, 0o750); err != nil {
		t.Fatal(err)
	}
	write("replacement")
	checkMode(0o750)
	if got := readFile(t, path); got != "replacement" {
		t.Errorf("file contents: got %q, want replacement", got)
	}
}

// TestTheFileToolsChangeTheWorkspace writes, reads, edits and patches files of a workspace through
// the tools' process entry, and checks each refusal leaves the files as they were.
func TestTheFileToolsChangeTheWorkspace(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	at := func(name string) string { return filepath.Join(dir, name) }

	if out, code := run(t, filetool.Write, map[string]string{"path": at("pkg/a.go"), "content": "package a\n\nfunc A() int {\n\treturn 1\n}\n"}); code != 0 {
		t.Fatalf("write: %d %s", code, out)
	}
	out, code := run(t, filetool.Read, map[string]any{"path": at("pkg/a.go"), "offset": 3, "limit": 2})
	if code != 0 || out != "     3\tfunc A() int {\n     4\t\treturn 1\n[more lines follow line 4; read on with offset 5]\n" {
		t.Errorf("read lines 3 and 4: %d %q", code, out)
	}
	if out, code := run(t, filetool.Read, map[string]string{"path": at("pkg")}); code != 0 || out != "a.go\n" {
		t.Errorf("read a directory: %d %q", code, out)
	}

	if out, code := run(t, filetool.Edit, map[string]string{"path": at("pkg/a.go"), "old_string": "return 1", "new_string": "return 2"}); code != 0 {
		t.Fatalf("edit: %d %s", code, out)
	}
	if got := readFile(t, at("pkg/a.go")); !strings.Contains(got, "return 2") {
		t.Errorf("after the edit: %q", got)
	}
	before := readFile(t, at("pkg/a.go"))
	for _, bad := range []map[string]any{
		{"path": at("pkg/a.go"), "old_string": "\n", "new_string": "\r\n"},
		{"path": at("pkg/a.go"), "old_string": "absent", "new_string": "x"},
		{"path": at("pkg/a.go"), "old_string": "package a"},
	} {
		if out, code := run(t, filetool.Edit, bad); code != 1 || out == "" {
			t.Errorf("edit %v: %d %q; want a refusal with its reason", bad, code, out)
		}
	}
	if out, code := run(t, filetool.Edit, map[string]any{"path": at("pkg/a.go"), "old_string": "\n", "new_string": "\n\n", "replace_all": true}); code != 0 ||
		!strings.Contains(out, "replaced 5 occurrences") {
		t.Errorf("edit every occurrence: %d %q", code, out)
	}
	if err := os.WriteFile(at("pkg/a.go"), []byte(before), 0o644); err != nil {
		t.Fatal(err)
	}

	for name, content := range map[string]string{"old.txt": "moved\n", "gone.txt": "bye\n"} {
		if err := os.WriteFile(at(name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	patch := strings.Join([]string{
		"*** Begin Patch",
		"*** Add File: " + at("new/b.txt"),
		"+first",
		"+second",
		"*** Update File: " + at("pkg/a.go"),
		"@@ func A() int {",
		"-\treturn 2",
		"+\treturn 3",
		" }",
		"*** Update File: " + at("old.txt"),
		"*** Move to: " + at("moved.txt"),
		"*** Delete File: " + at("gone.txt"),
		"*** End Patch",
	}, "\n")
	if out, code := run(t, filetool.ApplyPatch, map[string]string{"input": patch}); code != 0 {
		t.Fatalf("apply_patch: %d %s", code, out)
	}
	if got := readFile(t, at("new/b.txt")); got != "first\nsecond\n" {
		t.Errorf("the added file: %q", got)
	}
	if got := readFile(t, at("pkg/a.go")); !strings.Contains(got, "\treturn 3\n}") || strings.Contains(got, "return 2") {
		t.Errorf("the updated file: %q", got)
	}
	if got := readFile(t, at("moved.txt")); got != "moved\n" {
		t.Errorf("the moved file: %q", got)
	}
	for _, gone := range []string{"old.txt", "gone.txt"} {
		if _, err := os.Stat(at(gone)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s still there after the patch: %v", gone, err)
		}
	}

	failing := strings.Join([]string{
		"*** Begin Patch",
		"*** Add File: " + at("never.txt"),
		"+x",
		"*** Update File: " + at("pkg/a.go"),
		"@@",
		"-\treturn 99",
		"+\treturn 100",
		"*** End Patch",
	}, "\n")
	if out, code := run(t, filetool.ApplyPatch, map[string]string{"input": failing}); code != 1 || !strings.Contains(out, "return 99") {
		t.Errorf("a patch whose hunk is not in the file: %d %q; want a refusal that quotes the hunk", code, out)
	}
	if _, err := os.Stat(at("never.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Error("a refused patch added a file")
	}

	twice := strings.Join([]string{
		"*** Begin Patch",
		"*** Update File: " + at("pkg/a.go"),
		"@@ func A() int {",
		"-\treturn 3",
		"+\treturn 4",
		"*** Update File: " + at("pkg/a.go"),
		"@@",
		"-package a",
		"+package b",
		"*** End Patch",
	}, "\n")
	if out, code := run(t, filetool.ApplyPatch, map[string]string{"input": twice}); code != 0 {
		t.Fatalf("a patch with two sections of one file: %d %s", code, out)
	}
	if got := readFile(t, at("pkg/a.go")); !strings.Contains(got, "package b") || !strings.Contains(got, "\treturn 4") {
		t.Errorf("after two sections of one file: %q; want both changes", got)
	}
	for _, deletedAs := range []string{at("pkg/a.go"), dir + "/pkg/./a.go"} {
		conflict := strings.Join([]string{
			"*** Begin Patch",
			"*** Update File: " + at("pkg/a.go"),
			"@@",
			"-package b",
			"+package c",
			"*** Delete File: " + deletedAs,
			"*** End Patch",
		}, "\n")
		if out, code := run(t, filetool.ApplyPatch, map[string]string{"input": conflict}); code != 1 || !strings.Contains(readFile(t, at("pkg/a.go")), "package b") {
			t.Errorf("a patch that updates pkg/a.go and deletes %s: %d %q; want a refusal that changes nothing", deletedAs, code, out)
		}
	}
	ontoItself := strings.Join([]string{
		"*** Begin Patch",
		"*** Update File: " + at("pkg/a.go"),
		"*** Move to: " + at("pkg/a.go"),
		"@@",
		"-package b",
		"+package c",
		"*** End Patch",
	}, "\n")
	if out, code := run(t, filetool.ApplyPatch, map[string]string{"input": ontoItself}); code != 0 || !strings.Contains(readFile(t, at("pkg/a.go")), "package c") {
		t.Errorf("an update that moves a file onto its own path: %d %q; want the file updated in place", code, out)
	}
}

func TestFileToolsShareArgumentErrors(t *testing.T) {
	t.Parallel()
	registry, err := tools.NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, args, want string }{
		{"missing", `{}`, "write: the arguments miss path"},
		{"wrong_type", `{"path":1}`, "write: the arguments do not fit the tool: json: cannot unmarshal number into Go struct field writeArgs.path of type string"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, problem := registry.Plan("call", tools.Write, json.RawMessage(tc.args), []string{tools.Write})
			var out bytes.Buffer
			code := filetool.Main(filetool.Write, strings.NewReader(tc.args), &out)
			if problem == nil || code != 1 {
				t.Fatalf("both file tool entry points must refuse %s: plan %v, exit %d: %s", tc.args, problem, code, out.String())
			}
			if problem.Error() != tc.want || out.String() != problem.Error()+"\n" {
				t.Fatalf("file tool argument errors differ: tools %q, filetool %q; want %q", problem, out.String(), tc.want)
			}
		})
	}
}
