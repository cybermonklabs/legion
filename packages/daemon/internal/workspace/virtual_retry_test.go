package workspace

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/vwsclient/vwstest"
	"github.com/sjawhar/legion/daemon/internal/vwsclient/vwsv1"
)

type failAt struct {
	Runner
	matches func(Command) bool
	reason  string
}

func (r failAt) Run(ctx context.Context, command Command) (Result, error) {
	if r.matches(command) {
		return Result{ExitCode: 1, Stderr: r.reason}, nil
	}
	return r.Runner.Run(ctx, command)
}

func TestASamePodRetryAfterAFailedVirtualProvisionChecksOut(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		later vwsv1.StatusResult_State
	}{{"vwsd still restarting", vwsv1.StatusResult_UNAVAILABLE}, {"vwsd ready again", vwsv1.StatusResult_READY}} {
		t.Run("the earlier attempt's registered workspace, "+row.name, func(t *testing.T) {
			t.Parallel()
			r := newVirtualRig(t)
			r.history.write(map[string]*string{"older.txt": new("older\n")}, "advance main")
			r.history.push("main")
			if _, err := r.tryWith(failUnshallow{r.run}); err == nil || !strings.Contains(err.Error(), "502") {
				t.Fatalf("the first attempt = %v, want commit-history's failure", err)
			}
			if info, err := os.Lstat(r.virtualDir()); err != nil || !info.IsDir() {
				t.Fatalf("the first attempt left no directory at %s (%v), so the retry meets nothing", r.virtualDir(), err)
			}
			checkout, err := Location(r.request.StateDir, r.request.Repo, r.request.Issue)
			if err != nil {
				t.Fatal(err)
			}
			for attempt := 2; attempt <= 4; attempt++ {
				state := vwsv1.StatusResult_UNAVAILABLE
				if attempt > 2 {
					state = row.later
				}
				r.mu.Lock()
				r.status = vwstest.Status(state, "vwsd restarting")
				r.mu.Unlock()
				working, err := r.try()
				if err != nil {
					t.Fatalf("same-pod retry %d, vwsd %s: %v", attempt, state, err)
				}
				if working.Dir != checkout.Dir {
					t.Errorf("same-pod retry %d is at %s, want the checkout %s", attempt, working.Dir, checkout.Dir)
				}
				if target, err := os.Readlink(r.virtualDir()); err != nil || target != checkout.Dir {
					t.Errorf("after retry %d the virtual path %s links to %q (%v), want the checkout", attempt, r.virtualDir(), target, err)
				}
			}
		})
	}
	t.Run("control: a directory that is no workspace of the clone", func(t *testing.T) {
		t.Parallel()
		r := newVirtualRig(t)
		if err := os.MkdirAll(r.virtualDir(), 0o755); err != nil {
			t.Fatal(err)
		}
		planted := filepath.Join(r.virtualDir(), "notes.txt")
		if err := os.WriteFile(planted, []byte("not the provision's\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		r.mu.Lock()
		r.status = vwstest.Status(vwsv1.StatusResult_UNAVAILABLE, "vwsd restarting")
		r.mu.Unlock()
		if _, err := r.try(); err == nil || !strings.Contains(err.Error(), "is no workspace of the issue's clone") {
			t.Fatalf("the provision over a directory that is not its own = %v, want it refused", err)
		}
		checkout, err := Location(r.request.StateDir, r.request.Repo, r.request.Issue)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Lstat(filepath.Join(checkout.Dir, ".jj")); err == nil {
			t.Errorf("the refused provision made the checkout %s, which every later retry would then keep", checkout.Dir)
		}
		if body, err := os.ReadFile(planted); err != nil || string(body) != "not the provision's\n" {
			t.Errorf("the refused provision changed %s: %q, %v", planted, body, err)
		}
	})
}

func TestAVirtualRetryFollowsADefaultBranchRenamedSinceTheLastAttempt(t *testing.T) {
	t.Parallel()
	for _, interrupted := range []bool{true, false} {
		name := "the first attempt failed at its last configuration"
		if !interrupted {
			name = "the first attempt ended whole"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newVirtualRig(t)
			r.history.write(map[string]*string{"file.txt": new("contents\n")}, "main work")
			r.history.push("main")
			r.history.git("branch", "legion/WIDGETS-42", "main")
			r.history.push("legion/WIDGETS-42")
			if interrupted {
				stop := failAt{Runner: r.run, reason: "injected failure in final configuration", matches: func(c Command) bool {
					return len(c.Argv) > 0 && c.Argv[0] == "git" && slices.Contains(c.Argv, "credential.helper")
				}}
				if _, err := r.tryWith(stop); err == nil || !strings.Contains(err.Error(), stop.reason) {
					t.Fatalf("the first attempt = %v, want the injected failure", err)
				}
			} else {
				r.provision()
			}
			r.history.git("branch", "-m", "main", "trunk")
			r.history.push("trunk")
			r.history.git("--git-dir="+r.run.remote, "symbolic-ref", "HEAD", "refs/heads/trunk")
			r.history.git("push", "--quiet", "origin", ":main")
			working, err := r.try()
			if err != nil {
				t.Fatalf("the retry: %v", err)
			}
			ordinary := checkoutOf(t, r, filepath.Join(t.TempDir(), "ordinary"))
			for _, clone := range []struct{ name, dir string }{{"control: the checkout's clone", ordinary.Clone}, {"the virtual clone", working.Clone}} {
				local := strings.TrimSpace(runSetup(t, clone.dir, "git", "symbolic-ref", "HEAD"))
				remote := strings.TrimSpace(runSetup(t, clone.dir, "git", "symbolic-ref", "refs/remotes/origin/HEAD"))
				if local != "refs/heads/trunk" || remote != "refs/remotes/origin/trunk" {
					t.Errorf("%s has HEAD %s and origin/HEAD %s, want refs/heads/trunk and refs/remotes/origin/trunk", clone.name, local, remote)
				}
			}
		})
	}
}

func TestAVirtualRetryStartsNoBranchDeletedBeforeRegistration(t *testing.T) {
	t.Parallel()
	for _, virtual := range []bool{false, true} {
		name := "control: an ordinary retry"
		if virtual {
			name = "a virtual retry"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newVirtualRig(t)
			base := r.history.git("rev-parse", "HEAD")
			r.history.on("legion/WIDGETS-42", base)
			deleted := r.history.write(map[string]*string{"issue.txt": new("deleted issue work\n")}, "deleted issue work")
			r.history.push("legion/WIDGETS-42")
			stop := failAt{Runner: r.run, reason: "injected failure before registration", matches: func(c Command) bool {
				for i := 1; i+1 < len(c.Argv); i++ {
					if c.Argv[0] == "jj" && c.Argv[i] == "workspace" && c.Argv[i+1] == "list" {
						return true
					}
				}
				return false
			}}
			if _, err := r.tryWith(stop); err == nil || !strings.Contains(err.Error(), stop.reason) {
				t.Fatalf("the first attempt = %v, want the injected failure", err)
			}
			location, err := Location(r.request.StateDir, r.request.Repo, r.request.Issue)
			if err != nil {
				t.Fatal(err)
			}
			fetched, err := readBookmark(t.Context(), r.run, location, location.Bookmark)
			if err != nil || !fetched.origin.present || fetched.origin.conflict || !slices.Equal(fetched.origin.added, []string{deleted}) {
				t.Fatalf("the first attempt's origin bookmark = %+v, %v, want the fetched commit %s", fetched.origin, err, deleted)
			}
			r.history.git("push", "--quiet", "origin", ":legion/WIDGETS-42")
			var working Workspace
			if virtual {
				working, err = r.try()
			} else {
				request := r.request
				request.Source = r.checkoutSource()
				working, err = Provision(testwait.Context(t), r.run, request)
			}
			if err != nil {
				t.Fatalf("the retry: %v", err)
			}
			if virtual {
				readableVirtual(t, working)
			}
			parent := strings.TrimSpace(runSetup(t, working.Dir, "jj", "log", "-r", "@-", "--no-graph", "-T", "commit_id"))
			if parent != base {
				t.Errorf("the retry starts at %s, want the default branch %s", parent, base)
			}
			bookmark, err := readBookmark(t.Context(), r.run, working, working.Bookmark)
			if err != nil || bookmark.local.present || bookmark.local.conflict || bookmark.origin.present || bookmark.origin.conflict {
				t.Errorf("the retry bookmark = %+v, %v, want the deleted branch absent locally and at origin", bookmark, err)
			}
			if provisionCommitIn(t, working.Dir, "::working_copies()", deleted) {
				t.Errorf("a registered working copy reaches the deleted branch's commit %s", deleted)
			}
		})
	}
}

func TestProvisionRetryAfterOriginDeletesAnUnregisteredBranch(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name             string
		localWork, prune bool
	}{
		{name: "only fetched history"},
		{name: "with a locally made side head", localWork: true},
		{name: "with no retained provenance", localWork: true, prune: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			run := newLocalRunner(t)
			req := provisionRequest(t)
			req.Source = ForIssuePod(staticToken(testInstallationToken), t.TempDir(), "", "", newTestClock(), 0, nil, req.Log)
			deleted := pushRemoteBranch(t, run.remote, Bookmark(req.Issue), "deleted.txt")
			stop := failAt{Runner: run, reason: "interrupted before the first registration", matches: func(c Command) bool {
				return len(c.Argv) > 2 && c.Argv[0] == "jj" && c.Argv[1] == "workspace" && c.Argv[2] == "add"
			}}
			if _, err := Provision(t.Context(), stop, req); err == nil || !strings.Contains(err.Error(), stop.reason) {
				t.Fatalf("the first provision = %v, want registration interrupted", err)
			}
			location, err := Location(req.StateDir, req.Repo, req.Issue)
			if err != nil {
				t.Fatal(err)
			}
			fetched, err := readBookmark(t.Context(), run, location, location.Bookmark)
			if err != nil || !fetched.origin.present || fetched.origin.conflict || !slices.Equal(fetched.origin.added, []string{deleted}) {
				t.Fatalf("the first provision's origin bookmark = %+v, %v, want the fetched commit %s", fetched.origin, err, deleted)
			}
			var own string
			if row.localWork {
				runSetup(t, location.Clone, "jj", "new", "main@origin", "-m", "local note")
				own = commitOf(t, location.Clone, "@")
				runSetup(t, location.Clone, "jj", "new", "main@origin")
				if row.prune {
					runSetup(t, location.Clone, "jj", "op", "abandon", "..@-")
				}
			}
			runSetup(t, run.remote, "git", "update-ref", "-d", "refs/heads/"+location.Bookmark)
			working, err := Provision(t.Context(), run, req)
			if err != nil {
				t.Fatal(err)
			}
			if parent, base := commitOf(t, working.Dir, "@-"), commitOf(t, working.Clone, "main@origin"); parent != base {
				t.Errorf("retry parent = %s, want default branch %s", parent, base)
			}
			rows, err := readBookmark(t.Context(), run, working, working.Bookmark)
			if err != nil || rows.local.present || rows.local.conflict || rows.origin.present || rows.origin.conflict {
				t.Errorf("retry bookmark = %+v, %v; want the deleted branch absent", rows, err)
			}
			if provisionCommitIn(t, working.Dir, "::working_copies()", deleted) {
				t.Errorf("a registered working copy reaches the deleted branch's commit %s", deleted)
			}
			if own != "" && !provisionCommitIn(t, working.Dir, "all()", own) {
				t.Errorf("the retry lost the local side head %s", own)
			}
		})
	}
}

func TestReleaseReadsPreserveLocalWorkAfterProvenancePruning(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"retain-initial-drop-local-creation", "drop-only-initial-import", "drop-all-provenance", "reparent-later-import"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			run := newLocalRunner(t)
			req := provisionRequest(t)
			req.Source = ForIssuePod(staticToken(testInstallationToken), t.TempDir(), "", "", newTestClock(), 0, nil, req.Log)
			pushRemoteBranch(t, run.remote, Bookmark(req.Issue), "deleted.txt")
			ws, err := Provision(t.Context(), run, req)
			if err != nil {
				t.Fatal(err)
			}
			initialTemplate := `if(description == "import git refs" && stringify(parents.map(|p| p.description()).join(",")) == "add workspace 'default'" && stringify(parents.map(|p| p.parents().map(|g| g.root()).join(",")).join(",")) == "true", id ++ "\n")`
			initial := strings.TrimSpace(runSetup(t, ws.Dir, "jj", "op", "log", "--ignore-working-copy", "--no-graph", "-T", initialTemplate))
			if !operationID.MatchString(initial) {
				t.Fatalf("no unique initial import: %q", initial)
			}
			runSetup(t, ws.Dir, "jj", "new", "main@origin")
			if err := os.WriteFile(filepath.Join(ws.Dir, "unpublished.txt"), []byte("real local side-head work\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			runSetup(t, ws.Dir, "jj", "describe", "-m", "local unpublished work")
			own := commitOf(t, ws.Dir, "@")
			made := strings.TrimSpace(runSetup(t, ws.Dir, "jj", "op", "log", "--limit", "1", "--no-graph", "-T", "id"))
			runSetup(t, ws.Dir, "jj", "new", "main@origin")
			switch mode {
			case "retain-initial-drop-local-creation":
				runSetup(t, ws.Dir, "jj", "op", "abandon", initial+".."+made)
			case "drop-only-initial-import":
				runSetup(t, ws.Dir, "jj", "op", "abandon", initial)
			case "drop-all-provenance":
				runSetup(t, ws.Dir, "jj", "op", "abandon", "..@-")
			case "reparent-later-import":
				runSetup(t, ws.Clone, "git", "update-ref", "refs/remotes/origin/later-import", own)
				before := strings.TrimSpace(runSetup(t, ws.Dir, "jj", "op", "log", "--limit", "1", "--no-graph", "-T", "id", "--ignore-working-copy"))
				runSetup(t, ws.Dir, "jj", "git", "import", "--ignore-working-copy")
				runSetup(t, ws.Dir, "jj", "op", "abandon", initial+"-.."+before)
				runSetup(t, ws.Clone, "git", "update-ref", "-d", "refs/remotes/origin/later-import")
				runSetup(t, ws.Dir, "jj", "git", "import", "--ignore-working-copy")
			}
			runSetup(t, run.remote, "git", "update-ref", "-d", "refs/heads/"+ws.Bookmark)
			ws, err = Provision(t.Context(), run, req)
			if err != nil {
				t.Fatal(err)
			}
			if !provisionCommitIn(t, ws.Dir, "all()", own) {
				t.Errorf("the provisioned workspace lost the local side head %s", own)
			}
		})
	}
}

func provisionCommitIn(t *testing.T, dir, revisions, commit string) bool {
	t.Helper()
	revset := revisions + " & present(" + byCommitID(commit) + ")"
	return strings.TrimSpace(runSetup(t, dir, "jj", "log", "-r", revset, "--no-graph", "-T", "commit_id", "--ignore-working-copy")) == commit
}
