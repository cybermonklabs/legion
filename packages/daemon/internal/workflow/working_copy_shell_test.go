package workflow

import (
	"bytes"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// workingCopyShellArgs runs the rendered command with a shell function in place of jj. Its
// NUL-separated output preserves every argument boundary and byte; no repository command runs.
func workingCopyShellArgs(t *testing.T, command, workspace string) []string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "sh", "-c", `jj() { printf '%s\000' "$@"; }; `+command)
	cmd.Dir = t.TempDir()
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=/expanded-home", "LEGION_WORKSPACE=" + workspace}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("run %q in the shell: %v; stderr %s", command, err, stderr.String())
	}
	return strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
}

// A remedy's -R argument preserves a task directory as one literal argument, including spaces,
// both kinds of quote, variable expansion and command substitution. The issue's own working copy
// still expands LEGION_WORKSPACE intentionally. The old double-quoted concatenation either splits
// this path or expands its bytes; neither can satisfy the exact argv assertion.
func TestARemedysWorkingCopyIsOneLiteralShellArgument(t *testing.T) {
	t.Parallel()
	const where = `/work/a space/'single'/"double"/$HOME/$(printf expanded)`
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", Phase: phase.Implementing}
	engine := &Engine{cfg: Config{WorkspaceDir: func(string, ghrepo.Repository, claim.Role) string { return where }}}
	for _, tc := range []struct {
		name    string
		branch  string
		engine  *Engine
		expands bool
	}{
		{"task copy", "legion/LEGION-208.b", engine, false},
		{"issue copy", "legion/LEGION-208", engine, true},
		{"no plan rows", "", engine, true},
		{"no configured directory", "legion/LEGION-208.b", &Engine{}, true},
		{"unknown task branch", "legion/LEGION-209.b", engine, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			arg := tc.engine.WorkingCopyArg(issue, tc.branch)
			workspace := "/not-the-task-copy"
			if tc.expands {
				workspace = where
				if arg != issueWorkingCopyArg {
					t.Fatalf("WorkingCopyArg = %q, want the intentional expansion %s", arg, issueWorkingCopyArg)
				}
			}
			got := workingCopyShellArgs(t, "jj -R "+arg+" new --no-edit --insert-after @- -m 'carry the pull request'", workspace)
			want := []string{"-R", where, "new", "--no-edit", "--insert-after", "@-", "-m", "carry the pull request"}
			if !slices.Equal(got, want) {
				t.Fatalf("the remedy's shell argv = %q, want %q", got, want)
			}
		})
	}
}

// Every repair command names the task directory as exactly one literal argument. Each form of a
// join repair keeps the subsequent argv intact, including the merge message and revset. The old
// bare path concatenation cannot pass these checks. Existing join-text tests retain the complete
// expected repair instructions; this test checks what their commands do at the shell boundary.
func TestTheJoinRepairCommandsKeepTheWorkingCopyAsOneLiteralShellArgument(t *testing.T) {
	t.Parallel()
	const where = `/work/a space/'single'/"double"/$HOME/$(printf expanded)`
	const branch, join, need = "legion/LEGION-208.d", "legion/LEGION-208.d.join", "legion/LEGION-208.c@origin"
	commandsPattern := regexp.MustCompile("`(jj [^`]*)`")
	conflict := []joinConflict{{task: "c", branch: "legion/LEGION-208.c"}}
	for _, tc := range []struct {
		name string
		told planTold
		want [][]string
	}{
		{"one need", planTold{conflicts: conflict}, [][]string{
			{"git", "fetch"},
			{"new", "@-", need, "-m", "LEGION-208: join the work of task c"},
			{"resolve", "--list"},
			{"bookmark", "set", branch, "-r", "@"},
			{"git", "push", "--bookmark", branch},
			{"new"},
		}},
		{"repair join", planTold{base: join, join: join, conflicts: conflict}, [][]string{
			{"git", "fetch"},
			{"bookmark", "track", join + "@origin"},
			{"new", join + "@origin", need, "-m", "LEGION-208: join the work of task c"},
			{"resolve", "--list"},
			{"bookmark", "set", join, "-r", "@"},
			{"git", "push", "--bookmark", join},
			{"new", "heads(" + branch + "@origin | " + join + "@origin)"},
			{"resolve", "--list"},
		}},
		{"merge join", planTold{join: join, unmerged: true}, [][]string{
			{"git", "fetch"},
			{"new", branch + "@origin", join + "@origin", "-m", "LEGION-208: join the work of tasks a, c"},
			{"resolve", "--list"},
			{"bookmark", "set", branch, "-r", "@"},
			{"git", "push", "--bookmark", branch},
			{"new"},
		}},
		{"repair then merge", planTold{join: join, conflicts: conflict, unmerged: true}, [][]string{
			{"git", "fetch"},
			{"bookmark", "track", join + "@origin"},
			{"new", join + "@origin", need, "-m", "LEGION-208: join the work of task c"},
			{"resolve", "--list"},
			{"bookmark", "set", join, "-r", "@"},
			{"git", "push", "--bookmark", join},
			{"new", branch + "@origin", join + "@origin", "-m", "LEGION-208: join the work of tasks a, c"},
			{"resolve", "--list"},
			{"bookmark", "set", branch, "-r", "@"},
			{"git", "push", "--bookmark", branch},
			{"new"},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text := joinToRepair("LEGION-208", branch, where, []string{"a", "c"}, tc.told)
			commands := commandsPattern.FindAllStringSubmatch(text, -1)
			if len(commands) != len(tc.want) {
				t.Fatalf("repair gives %d jj commands, want %d: %s", len(commands), len(tc.want), text)
			}
			for i, command := range commands {
				got := workingCopyShellArgs(t, command[1], "/not-the-task-copy")
				want := append([]string{"-R", where}, tc.want[i]...)
				if !slices.Equal(got, want) {
					t.Errorf("command %d's shell argv = %q, want %q", i+1, got, want)
				}
			}
		})
	}
}
