package workspace

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
)

// A session's working copy that another workspace of the clone made stale, with edits on its disk
// that no jj command recorded: the next provision of it (ProvisionTask, as `legion working-copy`
// runs it) brings it up to date, which leaves those edits in a commit that is not checked out and
// no longer on disk, and the provision logs one line naming that commit, which holds them. The
// other workspace either rebases the copy's commit or abandons it, where the edits go to a commit
// of the change the copy had before. A stale copy with no such edits names nothing, and neither
// does a fresh one, whose edits stay on its disk.
//
// A provision that runs `jj workspace update-stale` and reads nothing around it fails both rows
// that name a commit: no line names one.
func TestAProvisionOfAStaleCopyNamesTheCommitThatHoldsItsUnrecordedEdits(t *testing.T) {
	t.Parallel()
	const branch = "legion/WIDGETS-42.d"
	edits := map[string]string{"change.txt": "the working copy's change, edited again\n", "new.txt": "a file no jj command recorded\n"}
	// rebased makes the copy stale by a rebase of its commit, from the issue's own workspace.
	rebased := func(t *testing.T, issue, copy string) {
		writeFiles(t, copy, map[string]string{"change.txt": "the working copy's change\n"})
		runSetup(t, copy, "jj", "describe", "-m", "the working copy's change")
		change := strings.TrimSpace(runSetup(t, copy, "jj", "log", "-r", "@", "--no-graph", "-T", "change_id", "--ignore-working-copy"))
		runSetup(t, issue, "jj", "rebase", "-r", change, "-d", "main@origin")
	}
	for _, tc := range []struct {
		name string
		// stale makes the copy stale from the issue's own workspace; nil leaves it fresh.
		stale func(t *testing.T, issue, copy string)
		// edits is whether edits are written to the copy's disk after stale, with no jj command.
		edits bool
		// named is whether the provision's log names one commit, which holds the edits.
		named bool
	}{
		{name: "stale by a rebase, with edits", stale: rebased, edits: true, named: true},
		{name: "stale by a rebase, clean", stale: rebased},
		{name: "stale by an abandon, with edits", edits: true, named: true,
			stale: func(t *testing.T, issue, copy string) {
				writeFiles(t, copy, map[string]string{"recorded.txt": "a change jj recorded\n"})
				runSetup(t, copy, "jj", "status")
				change := strings.TrimSpace(runSetup(t, copy, "jj", "log", "-r", "@", "--no-graph", "-T", "change_id", "--ignore-working-copy"))
				runSetup(t, issue, "jj", "abandon", change)
			}},
		{name: "fresh, with edits", edits: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			run := newLocalRunner(t)
			req := provisionRequest(t)
			issue, err := Provision(ctx, run, req)
			if err != nil {
				t.Fatalf("Provision: %v", err)
			}
			pushRemoteBranch(t, run.remote, branch, "d.txt")
			copy, err := ProvisionTask(ctx, ctx, run, issue.Dir, branch, testAgent, req.Log)
			if err != nil {
				t.Fatalf("ProvisionTask(%s): %v", branch, err)
			}
			if tc.stale != nil {
				tc.stale(t, issue.Dir, copy.Dir)
				if status, err := (fixturegit.Runner{TB: t, Env: setupEnvironment()}).Try(copy.Dir, "jj", "status"); err == nil || !strings.Contains(status, "The working copy is stale") {
					t.Fatalf("jj status in the copy after the other workspace's change ended %v and printed:\n%s\nwant the stale working copy: the row's own premise", err, status)
				}
			}
			if tc.edits {
				writeFiles(t, copy.Dir, edits)
			}

			var mu sync.Mutex
			var named []string
			log := func(line string) {
				t.Log(line)
				if strings.Contains(line, "no longer on disk") {
					mu.Lock()
					named = append(named, line)
					mu.Unlock()
				}
			}
			if _, err := ProvisionTask(ctx, ctx, run, issue.Dir, branch, testAgent, log); err != nil {
				t.Fatalf("the provision of the copy that is there: %v", err)
			}
			if !tc.named {
				if len(named) > 0 {
					t.Fatalf("the provision logged %q, want no commit named", named)
				}
				if tc.edits {
					if body, err := os.ReadFile(filepath.Join(copy.Dir, "new.txt")); err != nil || string(body) != edits["new.txt"] {
						t.Errorf("new.txt on the fresh copy's disk after its provision = %q, %v; want the edit kept", body, err)
					}
				}
				return
			}
			if len(named) != 1 {
				t.Fatalf("the provision logged %q, want one line naming the commit that holds the edits", named)
			}
			commit := namedCommit(t, named[0])
			if at := commitOf(t, copy.Dir, "@"); at == commit {
				t.Errorf("the named commit %s is the copy's @, want the commit the update left beside it", commit)
			}
			if body := runSetup(t, copy.Dir, "jj", "file", "show", "-r", commit, "new.txt", "--ignore-working-copy"); body != edits["new.txt"] {
				t.Errorf("new.txt in the named commit %s = %q, want the edit no jj command recorded, %q", commit, body, edits["new.txt"])
			}
			if _, err := os.Stat(filepath.Join(copy.Dir, "new.txt")); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("new.txt on the copy's disk after its update: %v, want it gone, as the line says", err)
			}
		})
	}
}

// namedCommit is the one commit id a line of staleEditsLine names.
func namedCommit(t *testing.T, line string) string {
	t.Helper()
	_, rest, ok := strings.Cut(line, " in commit ")
	commit, _, _ := strings.Cut(rest, ",")
	if !ok || !hexDigits(commit) {
		t.Fatalf("the line %q names no one commit", line)
	}
	return commit
}
