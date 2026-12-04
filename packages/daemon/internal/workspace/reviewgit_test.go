package workspace

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestReviewerGitAllowsOrdinaryDiffsButRefusesUnsupportedDiffModes(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	base := f.commit("base", map[string]string{"notes.txt": "one\n"})
	head := f.commit("topic", map[string]string{"notes.txt": "one\ntwo\n"})
	shim, err := InstallReviewGit(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	worker, err := filepath.Abs("../../docker/git")
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"diff", "--no-renames", base, head}
	plainTrace := filepath.Join(t.TempDir(), "git.jsonl")
	want := f.fixture.With("GIT_TRACE2_EVENT="+plainTrace).Out(f.ws.Clone, append([]string{f.git}, args...)...)
	requireReviewDiffPolicy(t, plainTrace, false)
	if !strings.Contains(want, "\n+two") {
		t.Fatalf("ordinary diff lacks the fixture change: %s", want)
	}
	for _, wrapper := range []struct{ name, path string }{
		{"tmux", filepath.Join(shim.Bin, "git")}, {"sandbox", worker},
	} {
		t.Run(wrapper.name, func(t *testing.T) {
			t.Parallel()
			fixture := f.fixture.With("LEGION_ROLE=reviewer", "PATH="+shim.Bin+string(filepath.ListSeparator)+filepath.Dir(f.git))
			fixture.Ctx = t.Context()
			run := func(args ...string) (string, error) {
				return fixture.Try(f.ws.Clone, append([]string{wrapper.path}, args...)...)
			}
			trace := filepath.Join(t.TempDir(), "git.jsonl")
			traced := fixture.With("GIT_TRACE2_EVENT=" + trace)
			if got, err := traced.Try(f.ws.Clone, append([]string{wrapper.path}, args...)...); err != nil || got != want {
				t.Fatalf("reviewer Git returned %v and %q; want ordinary diff %q", err, got, want)
			}
			requireReviewDiffPolicy(t, trace, true)
			for _, args := range [][]string{
				{"diff", "--ext-diff", base, head},
				{"diff", "--textconv", base, head},
				{"range-diff", base + ".." + head, base + ".." + head},
				{"format-patch", "--range-diff=" + base + ".." + head, base + ".." + head},
			} {
				got, err := run(args...)
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != 2 || !strings.Contains(got, "legion: a reviewer's git runs no") || strings.Contains(got, "+two") {
					t.Fatalf("reviewer Git %v returned %v and %q; want refusal without a diff", args, err, got)
				}
			}
		})
	}
}

// Read the actual Git process's invocation. A plain fixture diff looks the same
// with or without the protections; the trace distinguishes them without installing drivers.
func requireReviewDiffPolicy(t *testing.T, trace string, protected bool) {
	t.Helper()
	data, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	for line := range bytes.SplitSeq(bytes.TrimSpace(data), []byte{'\n'}) {
		var event struct {
			Event string   `json:"event"`
			Argv  []string `json:"argv"`
		}
		if err := json.Unmarshal(line, &event); err != nil {
			t.Fatalf("reading Git Trace2: %v", err)
		}
		if event.Event != "start" {
			continue
		}
		diff := slices.Index(event.Argv, "diff")
		if diff < 1 {
			t.Fatalf("expected a Git diff start, got %q", event.Argv)
		}
		for _, flag := range []string{"--no-ext-diff", "--no-textconv"} {
			if slices.Contains(event.Argv[diff+1:], flag) != protected {
				t.Errorf("Git diff has wrong protection for %s (want present: %t): %q", flag, protected, event.Argv)
			}
		}
		for _, setting := range []string{"core.fsmonitor=false", "core.hooksPath=/dev/null"} {
			found := false
			for i := 2; i < diff; i++ {
				if event.Argv[i-1] == "-c" && event.Argv[i] == setting {
					found = true
					break
				}
			}
			if found != protected {
				t.Errorf("Git diff has wrong protection for %s (want present: %t): %q", setting, protected, event.Argv)
			}
		}
		return
	}
	t.Fatal("Git Trace2 contains no start event")
}
