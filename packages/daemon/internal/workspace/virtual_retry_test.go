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

// An init retry of a virtual provision ends where a first provision of the same refs would: these
// cases each stop a first attempt partway, change the world it left, and hold the retry to the
// answer an ordinary checkout gives, which is the control.

// failAt is a runner whose first command that matches fails as a process failure would, after
// which it runs every command: one interrupted init attempt.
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

// A same-pod retry after a virtual provision that failed once it had registered the workspace,
// with vwsd now unavailable, checks out instead: the earlier attempt's directory at the virtual
// path, this issue's own workspace of the shared clone and no mount, is taken away before the
// link, and every further retry ends, whether vwsd is still unavailable or ready again, at the
// checkout the link names, never in a loop of failed links. The control is a directory at the
// virtual path that is no workspace of the clone: the retry refuses it, makes no checkout, and
// leaves it as it was.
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

// A retry of a virtual provision on the clone an interrupted attempt left follows a default branch
// renamed in between, as a checkout does: the local HEAD and origin/HEAD name the new default,
// whether the first attempt failed at its last configuration or ended whole. The control is an
// ordinary checkout of the same refs.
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

// An issue branch deleted from GitHub between an attempt that stopped before registration and its
// retry is no start of the retry's workspace: the retry registers the workspace at the default
// branch and its read lists no work, as an ordinary checkout's retry on the same clone does, which
// is the control.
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
			r.history.git("push", "--quiet", "origin", ":legion/WIDGETS-42")
			var working Workspace
			var err error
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
			_, _, work, err := ReadWork(readsIn(working.Dir), "jj", working.Dir, t.TempDir(), nil)
			if err != nil {
				t.Fatal(err)
			}
			if parent != base || slices.Contains(work, deleted) {
				t.Errorf("the retry starts at %s with work %v, want the default branch's %s and none of %s, the deleted branch's commit", parent, work, base, deleted)
			}
		})
	}
}

// A clone left before its first workspace registration holds fetched issue commits but no role's
// work. If origin deletes that branch before retry, start at the default branch and do not count
// the fetched commits as unpublished work. Locally made side heads must still hold the release.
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
			_, _, work, err := ReadWork(readsIn(working.Dir), "jj", working.Dir, t.TempDir(), nil)
			if err != nil {
				t.Fatal(err)
			}
			if slices.Contains(work, deleted) != row.prune || (own != "" && !slices.Contains(work, own)) || (own == "" && len(work) != 0) {
				t.Errorf("retry work = %v, want deleted commit %s counted only without provenance (%t), preserving local side head %q", work, deleted, row.prune, own)
			}
		})
	}
}

// Pruning can reparent a later import onto the initial workspace operation.
// Origin holding a local commit only at that later import is not initial-fetch provenance.
// Both release reads must retain the local file and description without evolution history.
func TestReleaseReadsPreserveLocalWorkAfterProvenancePruning(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"retain-initial-drop-local-creation", "drop-only-initial-import", "drop-all-provenance", "reparent-later-import"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			run := newLocalRunner(t)
			req := provisionRequest(t)
			req.Source = ForIssuePod(staticToken(testInstallationToken), t.TempDir(), "", "", newTestClock(), 0, nil, req.Log)
			deleted := pushRemoteBranch(t, run.remote, Bookmark(req.Issue), "deleted.txt")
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
			for _, scope := range []struct {
				name string
				read func(func(...string) (string, error), string, string, string, []string, ...string) (string, bool, []string, error)
			}{{"ordinary", ReadWork}, {"paused", ReadAllWork}} {
				_, changed, work, err := scope.read(readsIn(ws.Dir), "jj", ws.Dir, t.TempDir(), nil)
				if err != nil {
					t.Fatal(err)
				}
				if changed || !slices.Contains(work, own) {
					t.Errorf("%s release lost local side-head work %s: work=%v changed=%t", scope.name, own, work, changed)
				}
				if scope.name == "paused" && !slices.Contains(work, deleted) {
					t.Errorf("paused release lost deleted fetched history %s: %v", deleted, work)
				}
			}
		})
	}
}
