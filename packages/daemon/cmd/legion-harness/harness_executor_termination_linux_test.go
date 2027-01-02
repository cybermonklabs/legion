package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// A check in a real pod runs this command twice in one container start and reads the pod's status
// afterwards, so it must append in the writer's canonical form, refuse without writing, and need
// nothing but the file.
func TestTheExecutorWritesItsTerminationEvidence(t *testing.T) {
	t.Parallel()
	path := writeFile(t, "termination-log", "")
	write := func(args ...string) (int, string) {
		t.Helper()
		code, stdout, stderr := harnessRun(t, append([]string{"executor", "write-termination-evidence"}, args...)...)
		if stdout != "" {
			t.Fatalf("stdout = %q, want nothing", stdout)
		}
		return code, stderr
	}
	first, second := uuid.New(), uuid.New()
	for _, inc := range []uuid.UUID{first, second} {
		if code, stderr := write("--incarnation", strings.ToUpper(inc.String()), "--path", path); code != 0 || stderr != "" {
			t.Fatalf("write %s = %d, stderr %q", inc, code, stderr)
		}
	}
	want := first.String() + "\n" + second.String() + "\n"
	read := func() string {
		t.Helper()
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	if got := read(); got != want {
		t.Fatalf("the termination message = %q, want %q", got, want)
	}

	for _, tc := range []struct {
		name string
		args []string
		code int
		says string
	}{
		{"no incarnation", []string{"--path", path}, 2, "is not a UUID"},
		{"not a UUID", []string{"--incarnation", "not-a-uuid", "--path", path}, 2, "is not a UUID"},
		{"the nil UUID", []string{"--incarnation", uuid.Nil.String(), "--path", path}, 2, "is not a UUID"},
		{"a missing file", []string{"--incarnation", uuid.NewString(), "--path", filepath.Join(t.TempDir(), "termination-log")}, 1, "open the termination message"},
		{"a device", []string{"--incarnation", uuid.NewString(), "--path", os.DevNull}, 1, "not a regular file"},
	} {
		code, stderr := write(tc.args...)
		if code != tc.code || !strings.Contains(stderr, tc.says) {
			t.Errorf("%s: exit %d, stderr %q; want exit %d saying %q", tc.name, code, stderr, tc.code, tc.says)
		}
	}
	if got := read(); got != want {
		t.Fatalf("a refused write changed the termination message to %q", got)
	}
}
