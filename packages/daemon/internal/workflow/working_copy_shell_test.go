package workflow

import (
	"bytes"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// workingCopyShellArgs runs the rendered command with a shell function in place of jj. Its
// NUL-separated output preserves every argument boundary and byte; no repository command runs.
func workingCopyShellArgs(t *testing.T, command, workspace string) []string {
	t.Helper()
	cmd := exec.CommandContext(testwait.Context(t), "sh", "-c", `jj() { printf '%s\000' "$@"; }; `+command)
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
	engine := &Engine{cfg: Config{WorkspaceDir: func(string, ghrepo.Repository) string { return where }}}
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
	const branch, join = "legion/LEGION-208.d", "legion/LEGION-208.d.join"
	const branchRev = `exactly(remote_bookmarks(exact:"legion/LEGION-208.d", exact:"origin"), 1)`
	const joinRev = `exactly(remote_bookmarks(exact:"legion/LEGION-208.d.join", exact:"origin"), 1)`
	const need = `exactly(remote_bookmarks(exact:"legion/LEGION-208.c", exact:"origin"), 1)`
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
			{"new", joinRev, need, "-m", "LEGION-208: join the work of task c"},
			{"resolve", "--list"},
			{"bookmark", "set", join, "-r", "@"},
			{"git", "push", "--bookmark", join},
			{"new", "heads(" + branchRev + " | " + joinRev + ")"},
			{"resolve", "--list"},
		}},
		{"merge join", planTold{join: join, unmerged: true}, [][]string{
			{"git", "fetch"},
			{"new", branchRev, joinRev, "-m", "LEGION-208: join the work of tasks a, c"},
			{"resolve", "--list"},
			{"bookmark", "set", branch, "-r", "@"},
			{"git", "push", "--bookmark", branch},
			{"new"},
		}},
		{"repair then merge", planTold{join: join, conflicts: conflict, unmerged: true}, [][]string{
			{"git", "fetch"},
			{"bookmark", "track", join + "@origin"},
			{"new", joinRev, need, "-m", "LEGION-208: join the work of task c"},
			{"resolve", "--list"},
			{"bookmark", "set", join, "-r", "@"},
			{"git", "push", "--bookmark", join},
			{"new", branchRev, joinRev, "-m", "LEGION-208: join the work of tasks a, c"},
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

func TestJoinRepairSelectsRemoteBranchesNotTheirTags(t *testing.T) {
	t.Parallel()
	const branch, join = "legion/LEGION-208.d", "legion/LEGION-208.d.join"
	const needC, needA = "legion/LEGION-208.c", "legion/LEGION-208.a"
	conflicts := []joinConflict{{task: "c", branch: needC}, {task: "a", branch: needA}}
	newCommands := regexp.MustCompile("`(jj [^`]* new [^`]+)`")
	for _, tc := range []struct {
		name     string
		branch   string
		told     planTold
		withTags bool
		command  int
		parents  []string
	}{
		{"first repair", branch, planTold{conflicts: conflicts}, true, 0, []string{branch, needC, needA}},
		{"repair the join branch", branch, planTold{join: join, conflicts: conflicts}, true, 0, []string{join, needC, needA}},
		// The task is still at the common base, so heads must choose the repaired join alone.
		// The old command also succeeds here, but chooses the tag at main instead.
		{"start from the repaired head", "main", planTold{join: join, conflicts: conflicts}, true, 1, []string{join}},
		{"merge the join branch", branch, planTold{join: join, unmerged: true}, true, 0, []string{branch, join}},
		{"first repair without tags", branch, planTold{conflicts: conflicts}, false, 0, []string{branch, needC, needA}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run, clone, heads, _ := fixturegit.RemoteBranchFixture(t, tc.withTags, branch, join, needC, needA)
			if tc.told.join == "" {
				// Give @- its own sibling commit, so each parent must survive the repair.
				run.Run(clone, "jj", "new", heads[branch])
			}
			text := joinToRepair("LEGION-208", tc.branch, clone, []string{"c", "a"}, tc.told)
			commands := newCommands.FindAllStringSubmatch(text, -1)
			if len(commands) <= tc.command {
				t.Fatalf("missing jj new command %d in repair instructions: %s", tc.command+1, text)
			}
			command := commands[tc.command][1]
			run.Run(clone, "sh", "-c", command)
			got := strings.Fields(run.Out(clone, "jj", "log", "-r", "@", "--no-graph", "-T",
				`parents.map(|c| c.commit_id()).join("\n")`))
			want := make([]string, len(tc.parents))
			for i, parent := range tc.parents {
				want[i] = heads[parent]
			}
			if !slices.Equal(got, want) {
				t.Fatalf("%s chose parents %q, want origin branches %q at %q", command, got, tc.parents, want)
			}
		})
	}
}

func TestJoinRepairRefusesAMissingOriginParent(t *testing.T) {
	t.Parallel()
	const branch, join, missing = "legion/LEGION-208.d", "legion/LEGION-208.d.join", "legion/LEGION-208.c"
	newCommands := regexp.MustCompile("`(jj [^`]* new [^`]+)`")
	for _, tc := range []struct {
		name    string
		told    planTold
		command int
	}{
		{"first repair without its need", planTold{conflicts: []joinConflict{{task: "c", branch: missing}}}, 0},
		{"merge without its join branch", planTold{join: missing, unmerged: true}, 0},
		{"start without its repaired join", planTold{join: missing, conflicts: []joinConflict{{task: "d", branch: join}}}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run, clone, _, _ := fixturegit.RemoteBranchFixture(t, false, branch, join)
			working := func() string {
				return run.Run(clone, "jj", "log", "-r", "@", "--no-graph", "-T", "commit_id")
			}
			before := working()
			text := joinToRepair("LEGION-208", branch, clone, []string{"c"}, tc.told)
			commands := newCommands.FindAllStringSubmatch(text, -1)
			if len(commands) <= tc.command {
				t.Fatalf("missing jj new command %d in repair instructions: %s", tc.command+1, text)
			}
			command := commands[tc.command][1]
			if out, err := run.Try(clone, "sh", "-c", command); err == nil || !strings.Contains(out, "expected 1 revisions") {
				t.Fatalf("%s with origin parent absent = %q, %v; want the missing revision refused", command, out, err)
			}
			if after := working(); before != after {
				t.Fatalf("the refused command moved @ from %s to %s", before, after)
			}
		})
	}
}
