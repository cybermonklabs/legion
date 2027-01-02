package workspace

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestIssueProvisionKeepsWorkAfterRefusedRecovery(t *testing.T) {
	for _, row := range []struct {
		kind, refuse string
	}{
		{kind: "plain", refuse: "update-stale"},
		{kind: "plain", refuse: "update-ref"},
		{kind: "plain", refuse: "status"},
		{kind: "merge", refuse: "update-stale"},
		{kind: "merge", refuse: "update-ref"},
		{kind: "merge", refuse: "none"},
		{kind: "join", refuse: "integrate"},
	} {
		t.Run(row.kind+"/"+row.refuse, func(t *testing.T) {
			t.Parallel()
			run, req := newLocalRunner(t), provisionRequest(t)
			working, err := Provision(t.Context(), run, req)
			if err != nil {
				t.Fatal(err)
			}
			writeFiles(t, working.Dir, map[string]string{"tracked.txt": "base\n"})
			copy := staleWorkspace{t.Context(), run, working}
			var writer, merge string
			if row.kind == "merge" {
				writer, merge = resolvedStaleMerge(t, working)
			} else {
				writer = parentWriter(t, working)
				rewriteWorkspaceParent(t, writer)
			}
			recorded, err := copy.checkoutOperation()
			if err != nil {
				t.Fatal(err)
			}
			if merge != "" {
				if err := copy.keepMerge(recorded); err != nil {
					t.Fatal(err)
				}
			}
			runSetup(t, writer, "jj", "op", "abandon", "..@-")
			if row.kind != "join" {
				runSetup(t, writer, "jj", "util", "gc", "--expire=now")
			}
			writeFiles(t, working.Dir, map[string]string{"tracked.txt": "edit when recovery starts\n"})
			var refusals int
			refusing := answeringRunner{Runner: run, answer: func(command Command) (Result, bool) {
				argv := command.Argv
				var match bool
				switch row.refuse {
				case "update-stale":
					match = commandWith(argv, "jj", "workspace", "update-stale")
				case "update-ref":
					match = argv[0] == "git" && slices.Contains(argv, "update-ref") && slices.Contains(argv, "--no-deref")
				case "status":
					match = commandWith(argv, "jj", "status")
				case "integrate":
					match = argv[0] == "jj" && slices.Contains(argv, "integrate")
				}
				if !match {
					return Result{}, false
				}
				refusals++
				return Result{ExitCode: 1, Stderr: "injected checkout recovery refusal"}, true
			}}
			if opened, err := Provision(t.Context(), refusing, req); err != nil || opened.Dir != working.Dir {
				t.Fatalf("the first launch = %q (%v), want %s", opened.Dir, err, working.Dir)
			}
			state, err := copy.readRecovery(copyRecoveryFile)
			if err != nil {
				t.Fatal(err)
			}
			if row.refuse == "none" {
				if refusals != 0 || state.Operation != "" {
					t.Fatalf("successful recovery left a refused step or checkpoint: %d, %+v", refusals, state)
				}
			} else if refusals != 1 || state.Operation != recorded || state.Merge != merge || (state.Head == "") != (row.kind == "join") {
				t.Fatalf("checkpoint after one refused step = %+v, refusals %d, recorded operation %s, merge %s", state, refusals, recorded, merge)
			}
			if row.kind == "join" {
				runSetup(t, working.Dir, "jj", "--ignore-working-copy", "op", "integrate", recorded)
			}
			runSetup(t, working.Dir, "jj", "workspace", "update-stale")
			writeFiles(t, working.Dir, map[string]string{"role.txt": "committed after the launch\n"})
			runSetup(t, working.Dir, "jj", "commit", "-m", "the role's work after launch")
			role := commitOf(t, working.Dir, "@-")
			runSetup(t, working.Dir, "jj", "bookmark", "create", "legion/role-work", "-r", "@-")
			writeFiles(t, working.Dir, map[string]string{"next.txt": "the role's next edit\n"})
			runSetup(t, working.Dir, "jj", "status")
			at := commitOf(t, working.Dir, "@")
			head := strings.TrimSpace(runSetup(t, working.Dir, "git", "rev-parse", "HEAD"))
			if head != role {
				t.Fatalf("the role's commit is %s but the fixture's Git HEAD is %s", role, head)
			}
			files := readRecoveredFiles(t, working.Dir)
			if opened, err := Provision(t.Context(), run, req); err != nil || opened.Dir != working.Dir {
				t.Fatalf("the next launch = %q (%v), want %s", opened.Dir, err, working.Dir)
			}
			assertRecoveredFiles(t, working.Dir, files)
			if got, parent := commitOf(t, working.Dir, "@"), commitOf(t, working.Dir, "@-"); got != at || parent != role {
				t.Errorf("the next launch moved the role off its revision: @ %s -> %s, parent %s -> %s", at, got, role, parent)
			}
			if got := strings.TrimSpace(runSetup(t, working.Dir, "git", "rev-parse", "HEAD")); got != head {
				t.Errorf("the next launch moved Git HEAD from %s to %s", head, got)
			}
			if got := commitOf(t, working.Dir, "legion/role-work"); got != role {
				t.Errorf("the role's bookmark points to %s, want its unpushed commit %s", got, role)
			}
			if state, err := copy.readRecovery(copyRecoveryFile); err != nil || state.Operation != "" {
				t.Errorf("the next launch left a checkpoint: %+v (%v)", state, err)
			}
		})
	}
}

func TestIssueProvisionDropsKilledRecoveryAfterAGitCommit(t *testing.T) {
	t.Parallel()
	run, req := newLocalRunner(t), provisionRequest(t)
	working, err := Provision(t.Context(), run, req)
	if err != nil {
		t.Fatal(err)
	}
	writer := parentWriter(t, working)
	rewriteWorkspaceParent(t, writer)
	runSetup(t, writer, "jj", "op", "abandon", "..@-")
	runSetup(t, writer, "jj", "util", "gc", "--expire=now")
	interruptRecoveryAfter(t, run, req, "update-stale")
	copy := staleWorkspace{t.Context(), run, working}
	recorded, err := copy.checkoutOperation()
	if err != nil {
		t.Fatal(err)
	}
	state, err := copy.readRecovery(copyRecoveryFile)
	if err != nil || state.Head == "" || state.Operation == recorded {
		t.Fatalf("the killed launch did not leave an interrupted native recovery: %+v (%v)", state, err)
	}
	writeFiles(t, working.Dir, map[string]string{"git-work.txt": "committed by the role in Git\n"})
	runSetup(t, working.Dir, "git", "add", "git-work.txt")
	runSetup(t, working.Dir, "git", "-c", "user.name=Role", "-c", "user.email=role@example.invalid", "commit", "-m", "the role's Git commit")
	head := strings.TrimSpace(runSetup(t, working.Dir, "git", "rev-parse", "HEAD"))
	if current, err := copy.checkoutOperation(); err != nil || current != recorded {
		t.Fatalf("the fixture's Git commit changed the recorded Jujutsu operation: %s (%v)", current, err)
	}
	files := readRecoveredFiles(t, working.Dir)
	if _, err := Provision(t.Context(), run, req); err != nil {
		t.Fatal(err)
	}
	assertRecoveredFiles(t, working.Dir, files)
	if got := strings.TrimSpace(runSetup(t, working.Dir, "git", "rev-parse", "HEAD")); got != head {
		t.Errorf("the next launch moved the role's Git HEAD from %s to %s", head, got)
	}
	runSetup(t, working.Dir, "jj", "status")
	if parent := commitOf(t, working.Dir, "@-"); parent != head {
		t.Errorf("the role's next commit would have parent %s, want %s", parent, head)
	}
	if resulting, err := copy.readRecovery(copyRecoveryFile); err != nil || resulting.Operation != "" {
		t.Errorf("the next launch left a checkpoint: %+v (%v)", resulting, err)
	}
}

func TestIssueProvisionKeepsUnsnapshottedEditsAfterRefusedMergeEdit(t *testing.T) {
	for _, row := range []struct {
		edit, diff string
	}{
		{edit: "none"},
		{edit: "added", diff: "A role.txt"},
		{edit: "changed", diff: "M tracked.txt"},
		{edit: "deleted", diff: "D tracked.txt"},
	} {
		t.Run(row.edit, func(t *testing.T) {
			t.Parallel()
			run, req := newLocalRunner(t), provisionRequest(t)
			working, err := Provision(t.Context(), run, req)
			if err != nil {
				t.Fatal(err)
			}
			writeFiles(t, working.Dir, map[string]string{"tracked.txt": "before collection\n"})
			writer, merge := resolvedStaleMerge(t, working)
			copy := staleWorkspace{t.Context(), run, working}
			recorded, err := copy.checkoutOperation()
			if err != nil {
				t.Fatal(err)
			}
			if err := copy.keepMerge(recorded); err != nil {
				t.Fatal(err)
			}
			wantParents, err := copy.gitParents(merge)
			if err != nil || len(wantParents) != 2 {
				t.Fatalf("the original merge's parents = %v (%v), want two", wantParents, err)
			}
			change, err := copy.read("log", "--no-graph", "-r", byCommitID(merge), "-T", "change_id")
			if err != nil || change == "" {
				t.Fatalf("read the original merge's change ID: %q (%v)", change, err)
			}
			runSetup(t, writer, "jj", "op", "abandon", "..@-")
			runSetup(t, writer, "jj", "util", "gc", "--expire=now")
			writeFiles(t, working.Dir, map[string]string{"tracked.txt": "edit before recovery\n"})
			refusals := 0
			blocked := answeringRunner{Runner: run, answer: func(command Command) (Result, bool) {
				if !commandWith(command.Argv, "jj", "edit") {
					return Result{}, false
				}
				refusals++
				return Result{ExitCode: 1, Stderr: "injected refusal of the final merge edit"}, true
			}}
			if opened, err := Provision(t.Context(), blocked, req); err != nil || opened.Dir != working.Dir {
				t.Fatalf("the first launch = %q (%v), want %s", opened.Dir, err, working.Dir)
			}
			if state, err := copy.readRecovery(copyRecoveryFile); err != nil || state.Merge != merge || state.Operation != recorded || refusals != 1 {
				t.Fatalf("after refusing the final edit, checkpoint = %+v (%v), refusals = %d", state, err, refusals)
			}
			successor := commitOf(t, working.Dir, "@-")
			if successor == merge || successor == "" {
				t.Fatalf("the first launch did not leave the child of a recovered successor: %q", successor)
			}
			if diff, err := copy.read("diff", "--summary", "--from", "@-", "--to", "@"); err != nil || diff != "" {
				t.Fatalf("the recovery child was not empty before the role's work: %q (%v)", diff, err)
			}
			switch row.edit {
			case "added":
				writeFiles(t, working.Dir, map[string]string{"role.txt": "added by the role\n"})
			case "changed":
				writeFiles(t, working.Dir, map[string]string{"tracked.txt": "changed by the role\n"})
			case "deleted":
				if err := os.Remove(filepath.Join(working.Dir, "tracked.txt")); err != nil {
					t.Fatal(err)
				}
			}
			files := readRecoveredFiles(t, working.Dir)
			if opened, err := Provision(t.Context(), run, req); err != nil || opened.Dir != working.Dir {
				t.Fatalf("the next launch = %q (%v), want %s", opened.Dir, err, working.Dir)
			}
			assertRecoveredFiles(t, working.Dir, files)
			at := commitOf(t, working.Dir, "@")
			if parents, err := copy.gitParents(at); err != nil || !slices.Equal(parents, wantParents) {
				t.Errorf("the reopened merge's parents = %v (%v), want %v", parents, err, wantParents)
			}
			if now, err := copy.read("log", "--no-graph", "-r", "@", "-T", "change_id"); err != nil || now != change {
				t.Errorf("the reopened merge's change ID = %q (%v), want %s", now, err, change)
			}
			if diff, err := copy.read("diff", "--summary", "--from", byCommitID(successor), "--to", "@"); err != nil || diff != row.diff {
				t.Errorf("the reopened merge contains %q (%v) relative to its earlier successor, want %q", diff, err, row.diff)
			}
			if state, err := copy.readRecovery(copyRecoveryFile); err != nil || state.Operation != "" {
				t.Errorf("the next launch left a checkpoint: %+v (%v)", state, err)
			}
		})
	}
}
