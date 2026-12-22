package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/commitid"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// Keeping the previous join as d's start would keep c after d drops that need.
// The first start contains c; the replacement must start at a alone.
func TestReaddedTaskDropsTheOldJoinsRemovedNeed(t *testing.T) {
	t.Parallel()
	rig, a, c := joinedTaskForReuse(t)
	branch := rig.branch(t, "d")
	old := rig.github.Head(t, branch+claim.JoinBranchSuffix)
	if got := rig.github.Head(t, branch); got != old || !slices.Equal(rig.parents(t, old), []string{a, c}) {
		t.Fatalf("first start d = %s, join = %s; want d at the join of %s and %s", got, old, a, c)
	}
	serveTaskRefReuse(t, rig, false)
	readdJoinedTask(t, rig, branch, []string{"a"})
	rig.run(t, "d")
	if got := rig.github.Head(t, branch); got != a {
		t.Fatalf("d's new head = %s, want a's %s without c's %s", got, a, c)
	}
}

// The first start proves the old base was a need, not work of d's own.
// Without that proof the replacement would retain a rather than start at c and b.
// The old join's two parents control for the new join having different inputs.
func TestReaddedTaskDropsItsOldFirstNeed(t *testing.T) {
	t.Parallel()
	bTask := plannedTask{id: "b"}
	rig, a, c := joinedTaskForReuse(t, bTask)
	branch := rig.branch(t, "d")
	join := branch + claim.JoinBranchSuffix
	old := rig.github.Head(t, join)
	if got := rig.parents(t, old); !slices.Equal(got, []string{a, c}) {
		t.Fatalf("old join %s has parents %v, want %s and %s", old, got, a, c)
	}
	b := rig.github.Commit(t, rig.branch(t, "b"), map[string]string{"b.txt": "b\n"}, "b's work")
	serveTaskRefReuse(t, rig, false)
	readdJoinedTask(t, rig, branch, []string{"c", "b"}, bTask)
	rig.run(t, "d")
	fresh := rig.github.Head(t, join)
	if got := rig.parents(t, fresh); !slices.Equal(got, []string{c, b}) {
		t.Errorf("new join %s has parents %v, want %s and %s", fresh, got, c, b)
	}
	if got := rig.github.Head(t, branch); got != fresh {
		t.Errorf("d's head = %s, want the fresh join %s", got, fresh)
	}
}

// If the new first need already holds the original join, the oldest extra recorded merge
// can be a later one. Its first parent is a manual repair, not the old first need.
func TestReusedJoinKeepsARepairUnderItsFirstExtraRecordedMerge(t *testing.T) {
	t.Parallel()
	rig, _, c := joinedTaskForReuse(t)
	branch := rig.branch(t, "d")
	join := branch + claim.JoinBranchSuffix
	old := rig.github.Head(t, join)
	repair := rig.github.Commit(t, join, map[string]string{"repair.txt": "manual repair\n"}, "repair")
	cBranch := rig.branch(t, "c")
	git := fixturegit.Isolated(t, t.TempDir())
	git.Run(rig.github.Dir(), "git", "update-ref", "refs/heads/"+cBranch, old, c)
	newC := rig.github.Commit(t, cBranch, map[string]string{"c2.txt": "c again\n"}, "c's next commit")
	rig.joinsAgain(t, "d")
	rig.run(t, "d")
	tip := rig.github.Head(t, join)
	if got := rig.parents(t, tip); !slices.Equal(got, []string{repair, newC}) {
		t.Fatalf("later join %s has parents %v, want the repair %s and c's %s", tip, got, repair, newC)
	}

	serveTaskRefReuse(t, rig, false)
	readdJoinedTask(t, rig, branch, []string{"c", "a"})
	rig.run(t, "d")
	if got := rig.github.Head(t, join); got != tip {
		t.Errorf("%s moved to %s, want the join holding the repair at %s", join, got, tip)
	}
	rig.requireRefKeptNotice(t, join, repair)
}

// An unproved ref must keep its commits without blocking the start. The same-needs
// test controls for a complete comparison of the untouched join, which allows a move.
func TestReusedJoinRefWithUnprovedHistoryStartsWithoutDroppingCommits(t *testing.T) {
	t.Parallel()
	for _, truncated := range []bool{false, true} {
		name := "a non-merge commit with a join message"
		if truncated {
			name = "a truncated comparison"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig, _, _ := joinedTaskForReuse(t)
			branch := rig.branch(t, "d")
			join := branch + claim.JoinBranchSuffix
			old := rig.github.Head(t, branch)
			tip := old
			if !truncated {
				tip = rig.github.Commit(t, join, map[string]string{"mine.txt": "save this\n"}, "LEGION-208: join the work of task c")
			}
			serveTaskRefReuse(t, rig, truncated)
			readdJoinedTask(t, rig, branch, []string{"a", "c"})
			id, err := rig.queue("d")
			if err != nil {
				t.Fatal(err)
			}
			if err := rig.execute(id); err != nil {
				t.Fatalf("d's start with %s: %v", name, err)
			}
			if got := rig.github.Head(t, join); got != tip {
				t.Errorf("%s moved to %s, want %s", join, got, tip)
			}
			if got := rig.github.Head(t, branch); got != tip {
				t.Errorf("%s starts at %s, want the kept join head %s", branch, got, tip)
			}
			rig.requireRefKeptNotice(t, join, tip)
		})
	}
}

// A merge message does not identify its author. Each manual merge has the same parents as the
// join Legion made, but adds a file neither need has. The same-needs test controls for the real join.
func TestReusedTaskRefsKeepManualMergesWithLegionMessages(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, suffix string }{
		{"join ref", claim.JoinBranchSuffix},
		{"own ref", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, a, c := joinedTaskForReuse(t)
			branch := rig.branch(t, "d")
			ref := branch + tc.suffix
			old := rig.github.Head(t, ref)
			git := fixturegit.Isolated(t, t.TempDir())
			dir := rig.github.Dir()
			const treeSource = "manual-merge-tree"
			git.Run(dir, "git", "update-ref", "refs/heads/"+treeSource, old)
			change := rig.github.Commit(t, treeSource, map[string]string{"mine.txt": "independent work\n"}, "independent work")
			tree := git.Run(dir, "git", "rev-parse", change+"^{tree}")
			tip := git.Run(dir, "git", "commit-tree", tree, "-p", a, "-p", c, "-m", "LEGION-208: join the work of task c")
			git.Run(dir, "git", "update-ref", "refs/heads/"+ref, tip, old)

			serveTaskRefReuse(t, rig, false)
			readdJoinedTask(t, rig, branch, []string{"a", "c"})
			id, err := rig.queue("d")
			if err != nil {
				t.Fatal(err)
			}
			if err := rig.execute(id); err != nil {
				t.Fatalf("d's start with the manual merge on %s: %v", ref, err)
			}
			if got := rig.github.Head(t, ref); got != tip {
				if _, err := git.Try(dir, "git", "merge-base", "--is-ancestor", tip, got); err != nil {
					t.Errorf("%s moved to %s without keeping its manual merge %s", ref, got, tip)
				}
			}
			rig.requireRefKeptNotice(t, ref, tip)
		})
	}
}

// Checking only a's pull requests or exact merged heads retains a even though integrate's
// recorded head holds it. The squash on main has the same tree as integrate, but not a's commit.
func TestNextChangeReusesATaskHeldByTheRecordedIntegrateHead(t *testing.T) {
	t.Parallel()
	tasks := []plannedTask{{id: "a"}, {id: "integrate", needs: []string{"a"}}}
	rig := newTaskBranchRig(t, tasks...)
	rig.runner.handlers = []intake.Handler{&outboxFactHandler{}}
	branch := rig.branch(t, "a")
	aFiles := map[string]string{"a.txt": "a\n"}
	old := rig.github.Commit(t, branch, aFiles, "a's work")
	rig.run(t, "integrate")
	integrate := rig.github.Commit(t, rig.branch(t, "integrate"), map[string]string{"i.txt": "integrate\n"}, "integrate's work")
	squash := rig.github.Commit(t, "main", map[string]string{"a.txt": "a\n", "i.txt": "integrate\n"}, "squash integrate")
	if old == integrate || old == squash || !slices.Equal(rig.parents(t, integrate), []string{old}) || slices.Contains(rig.parents(t, squash), old) {
		t.Fatal("premise: a must be a proper ancestor of integrate, not an ancestor of main")
	}
	serveTaskRefReuse(t, rig, false)
	next := taskBranchIssue
	next.Generation, next.NextChange = 2, 2
	rows, steps := plannedRows(1, tasks)
	for i := range rows {
		rows[i].Generation = next.Generation
	}
	for i := range steps {
		steps[i].Generation = next.Generation
	}
	version := record.PlanVersion{Issue: next.Key, Generation: next.Generation, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner, GivenAt: time.Now()}
	if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, rig.records, next); err != nil {
			return err
		}
		if err := rig.records.PutNextChangeStart(ctx, tx, next.Key, record.Merge{Number: 42, Base: "main", Head: integrate}); err != nil {
			return err
		}
		if err := rig.records.PutPlan(ctx, tx, version, rows, record.NameAgents(nil, nil, nil, steps)); err != nil {
			return err
		}
		return startReusedTask(t, ctx, tx, rig, next, "a")
	}); err != nil {
		t.Fatal(err)
	}
	task := rig.taskAt(t, next.Generation, "a")
	if task.Branch != branch || task.BranchAllocation == 0 {
		t.Fatalf("next change's task a = %+v, want a new allocation of %s", task, branch)
	}
	id, err := rig.queueAt(next.Generation, "a")
	if err != nil {
		t.Fatal(err)
	}
	if err := rig.execute(id); err != nil {
		t.Fatalf("start a after integrate's squash: %v", err)
	}
	if got := rig.github.Head(t, branch); got != squash {
		t.Errorf("a = %s after the next change's start, want squash %s", got, squash)
	}
	if notices := rig.refKeptNotices(t); len(notices) != 0 {
		t.Errorf("notices = %q, want none", notices)
	}
}

// A transient comparison failure must not settle the start or tell the architect that
// the old tip is unkept. After GitHub recovers, a retry moves a tip main contains and
// leaves a divergent tip in place with a notice.
func TestNextChangeRetriesATransientTaskRefComparisonFailure(t *testing.T) {
	t.Parallel()
	t.Run("ancestry comparison", func(t *testing.T) {
		t.Parallel()
		testNextChangeRetriesTaskRefComparison(t, false)
	})
	t.Run("commit-list comparison", func(t *testing.T) {
		t.Parallel()
		testNextChangeRetriesTaskRefComparison(t, true)
	})
}

func testNextChangeRetriesTaskRefComparison(t *testing.T, commitList bool) {
	t.Helper()
	rig := newTaskBranchRig(t, plannedTask{id: "a"}, plannedTask{id: "b"})
	rig.runner.handlers = []intake.Handler{&outboxFactHandler{}}
	branch := rig.branch(t, "b")
	git := fixturegit.Isolated(t, t.TempDir())
	old := rig.github.Commit(t, branch, map[string]string{"b.txt": "b\n"}, "b at generation 1")
	if !commitList {
		git.Run(rig.github.Dir(), "git", "update-ref", "refs/heads/main", old)
	}
	main := rig.github.Commit(t, "main", map[string]string{"main.txt": "main\n"}, "main moved forward")
	var failing atomic.Bool
	failing.Store(true)
	rig.serve(t, func(w http.ResponseWriter, r *http.Request) bool {
		if strings.HasPrefix(r.URL.Path, "/repos/acme/widgets/compare/") && failing.Load() && (!commitList || r.URL.RawQuery == "") {
			w.WriteHeader(http.StatusBadGateway)
			return true
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /repos/acme/widgets":
			_, _ = fmt.Fprint(w, `{"node_id":"test-repo","full_name":"acme/widgets","default_branch":"main"}`)
		case "POST /graphql":
			var req struct {
				Variables struct {
					Name   string `json:"name"`
					Before string `json:"beforeOid"`
					After  string `json:"afterOid"`
				} `json:"variables"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode ref update: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return true
			}
			v := req.Variables
			if v.Name != "refs/heads/"+branch || v.Before != old || v.After != main {
				t.Errorf("unexpected conditional update: %+v", v)
				w.WriteHeader(http.StatusBadRequest)
				return true
			}
			if _, err := git.Try(rig.github.Dir(), "git", "update-ref", v.Name, v.After, v.Before); err != nil {
				t.Errorf("update %s from %s to %s: %v", v.Name, v.Before, v.After, err)
				_, _ = fmt.Fprint(w, `{"errors":[{"message":"the ref moved"}]}`)
			} else {
				_, _ = fmt.Fprint(w, `{"data":{"updateRefs":{"clientMutationId":null}}}`)
			}
		default:
			return false
		}
		return true
	})
	next := taskBranchIssue
	next.Generation, next.NextChange = 2, 2
	if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, rig.records, next); err != nil {
			return err
		}
		if err := rig.records.CarryPlan(ctx, tx, next.Key, taskBranchIssue.Generation, next.Generation, false); err != nil {
			return err
		}
		return startReusedTask(t, ctx, tx, rig, next, "b")
	}); err != nil {
		t.Fatal(err)
	}
	if task := rig.taskAt(t, next.Generation, "b"); task.Branch != branch || task.BranchAllocation == 0 {
		t.Fatalf("next change's task b = %+v, want a new allocation of %s", task, branch)
	}
	row, err := rig.queueAt(next.Generation, "b")
	if err != nil {
		t.Fatal(err)
	}
	if err := rig.execute(row); !githubAnswered(err, http.StatusBadGateway) {
		t.Fatalf("start during the comparison outage = %v, want GitHub's 502 to retry the row", err)
	}
	if got := rig.github.Head(t, branch); got != old {
		t.Fatalf("during the outage %s moved to %s, want %s", branch, got, old)
	}
	if notices := rig.refKeptNotices(t); len(notices) != 0 {
		t.Fatalf("comparison outage sent notices: %q", notices)
	}
	failing.Store(false)
	if err := rig.execute(row); err != nil {
		t.Fatalf("retry the start after GitHub recovers: %v", err)
	}
	if commitList {
		if got := rig.github.Head(t, branch); got != old {
			t.Fatalf("the complete comparison did not keep %s at its divergent tip %s: got %s", branch, old, got)
		}
		rig.requireRefKeptNotice(t, branch, old)
		return
	}
	if got := rig.github.Head(t, branch); got != main {
		t.Fatalf("after GitHub recovers %s stands at %s, want main's head %s", branch, got, main)
	}
}

// An open pull request must not follow the name of its ref into the next change.
// The proposed start contains the old tip, so without the open pull request it could move.
// Losing GitHub's close response must not let a retry reset the ref after the pull request closes.
func TestNextChangeKeepsTheRefAndRetiresItsEarlierOpenPullRequest(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, plannedTask{id: "a"})
	branch := rig.branch(t, "a")
	closing := &closingGitHub{}
	rig.pullRequestsOnGitHub(t, closing, branch)
	var closeApplied atomic.Bool
	rig.serve(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodPatch || r.URL.Path != "/repos/acme/widgets/pulls/1" {
			return closing.handle(w, r)
		}
		reply := httptest.NewRecorder()
		if !rig.github.Handler(reply, r) || reply.Code != http.StatusOK {
			t.Errorf("GitHub fixture could not apply the close: %d %s", reply.Code, reply.Body.String())
		} else {
			closeApplied.Store(true)
		}
		w.WriteHeader(http.StatusServiceUnavailable)
		return true
	})
	old := rig.github.Head(t, branch)
	git := fixturegit.Isolated(t, t.TempDir())
	git.Run(rig.github.Dir(), "git", "update-ref", "refs/heads/main", old)
	rig.github.Commit(t, "main", map[string]string{"main.txt": "new base\n"}, "advance main")

	next := taskBranchIssue
	next.Generation, next.NextChange = 2, 2
	if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, rig.records, next); err != nil {
			return err
		}
		if err := rig.records.CarryPlan(ctx, tx, next.Key, taskBranchIssue.Generation, next.Generation, false); err != nil {
			return err
		}
		return startReusedTask(t, ctx, tx, rig, next, "a")
	}); err != nil {
		t.Fatal(err)
	}
	task := rig.taskAt(t, next.Generation, "a")
	if task.Branch != branch || task.BranchAllocation == 0 {
		t.Fatalf("next change's task a = %+v, want a new allocation of %s", task, branch)
	}
	row, err := rig.queueAt(next.Generation, "a")
	if err != nil {
		t.Fatal(err)
	}
	if err := rig.execute(row); err == nil || !closeApplied.Load() {
		t.Fatalf("first preparation = %v, close applied = %v; want a lost close response", err, closeApplied.Load())
	}
	if err := rig.execute(row); err != nil {
		t.Fatalf("retry the next change after the lost response: %v", err)
	}
	if got := rig.github.Head(t, branch); got != old {
		t.Errorf("reused ref = %s, want its old tip %s", got, old)
	}
	if got := rig.pullRequestStates()[1]; got != "closed" {
		t.Errorf("earlier pull request #1 = %q, want closed", got)
	}
	if bodies := closing.bodies(1); len(bodies) != 1 || !strings.Contains(bodies[0], "\n\n<!-- legion-key: ") {
		t.Errorf("comments on the earlier pull request = %q, want one keyed comment", bodies)
	}
	if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		clear, _, err := rig.records.PullRequestOpening(ctx, tx, "acme/widgets", "", 1, next.Key, branch)
		if err != nil {
			return err
		}
		if !clear.RetiredTask {
			t.Error("the earlier pull request's number was not retired")
		}
		pr, err := rig.records.PullRequestOfTask(ctx, tx, task.ID)
		if pr != nil {
			t.Errorf("the new task owns pull request #%d, want none", pr.Number)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	rig.requireRefKeptNotice(t, branch, old)
	if got := rig.refKeptNotices(t); len(got) != 1 || !strings.Contains(got[0], "#1") {
		t.Errorf("notices = %q, want one naming the earlier pull request #1", got)
	}
}

// Reusing .join would leave the old first parent; resetting only .join would leave d blocked
// at its old merge. The two fresh parents prove the new start, and the rejoin proves that the
// same allocation does not reset .join again even after another commit appears on it.
func TestReaddedTaskWithTheSameNeedsRebuildsItsOwnRef(t *testing.T) {
	t.Parallel()
	t.Run("old task ref at the join", func(t *testing.T) {
		t.Parallel()
		testReaddedTaskRebuildsItsOwnRef(t, false)
	})
	t.Run("old task ref at a merge of the join", func(t *testing.T) {
		t.Parallel()
		testReaddedTaskRebuildsItsOwnRef(t, true)
	})
}

func testReaddedTaskRebuildsItsOwnRef(t *testing.T, wrapped bool) {
	t.Helper()
	rig, a, c := joinedTaskForReuse(t)
	branch := rig.branch(t, "d")
	join := branch + claim.JoinBranchSuffix
	old := rig.github.Head(t, join)
	if got := rig.github.Head(t, branch); got != old || !slices.Equal(rig.parents(t, old), []string{a, c}) {
		t.Fatalf("first start d = %s, join = %s; want d at the join of %s and %s", got, old, a, c)
	}
	if wrapped {
		c = rig.github.Commit(t, rig.branch(t, "c"), map[string]string{"c2.txt": "c again\n"}, "c's next commit")
		rig.joinsAgain(t, "d")
		rig.run(t, "d")
		priorJoin := rig.github.Head(t, join)
		if got := rig.parents(t, rig.github.Head(t, branch)); !slices.Equal(got, []string{old, priorJoin}) {
			t.Fatalf("old d has parents %v, want its first start %s and later join %s", got, old, priorJoin)
		}
	}
	newA := rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"a2.txt": "a again\n"}, "a's next commit")
	serveTaskRefReuse(t, rig, false)
	readdJoinedTask(t, rig, branch, []string{"a", "c"})
	rig.run(t, "d")
	fresh := rig.github.Head(t, join)
	if got := rig.parents(t, fresh); !slices.Equal(got, []string{newA, c}) {
		t.Fatalf("new join %s has parents %v, want %s and %s", fresh, got, newA, c)
	}
	if got := rig.github.Head(t, branch); got != fresh {
		t.Errorf("d's head = %s, want the fresh join %s", got, fresh)
	}
	if notices := rig.refKeptNotices(t); len(notices) != 0 {
		t.Errorf("a proven start sent notices: %q", notices)
	}

	kept := rig.github.Commit(t, join, map[string]string{"repair.txt": "manual repair\n"}, "repair the join")
	rig.joinsAgain(t, "d")
	rig.run(t, "d")
	if got := rig.github.Head(t, join); got != kept {
		t.Errorf("a rejoin in the same allocation moved %s from %s to %s", join, kept, got)
	}
}

func joinedTaskForReuse(t *testing.T, extra ...plannedTask) (*taskBranchRig, string, string) {
	t.Helper()
	rig := newTaskBranchRig(t, append(twoNeeds, extra...)...)
	rig.runner.handlers = []intake.Handler{&outboxFactHandler{}}
	a := rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"a.txt": "a\n"}, "a's work")
	c := rig.github.Commit(t, rig.branch(t, "c"), map[string]string{"c.txt": "c\n"}, "c's work")
	rig.run(t, "d")
	return rig, a, c
}

func readdJoinedTask(t *testing.T, rig *taskBranchRig, branch string, needs []string, extra ...plannedTask) {
	t.Helper()
	issue := taskBranchIssue
	rows, steps := plannedRows(2, append([]plannedTask{{id: "a"}, {id: "c"}, {id: "d", needs: needs}}, extra...))
	version := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 2, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner, GivenAt: time.Now()}
	if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		task := storedTaskID(t, tx, rig.records, issue.Key, issue.Generation, "d")
		if err := rig.records.StopTask(ctx, tx, task, "removed"); err != nil {
			return err
		}
		if err := rig.records.DeleteTasks(ctx, tx, issue.Key, issue.Generation, []string{"d"}); err != nil {
			return err
		}
		if err := rig.records.PutPlan(ctx, tx, version, rows, record.NameAgents(nil, nil, nil, steps)); err != nil {
			return err
		}
		return startReusedTask(t, ctx, tx, rig, issue, "d")
	}); err != nil {
		t.Fatal(err)
	}
	if task := rig.task(t, "d"); task.Branch != branch || task.BranchAllocation == 0 {
		t.Fatalf("new task d = %+v, want a new allocation of %s", task, branch)
	}
}

func startReusedTask(t *testing.T, ctx context.Context, tx pgx.Tx, rig *taskBranchRig, issue record.Issue, id string) error {
	task := storedTaskID(t, tx, rig.records, issue.Key, issue.Generation, id)
	if _, err := rig.records.AssignTaskBranch(ctx, tx, task); err != nil {
		return err
	}
	if err := rig.records.MoveTask(ctx, tx, task, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning); err != nil {
		return err
	}
	_, err := rig.records.WaitForJoin(ctx, tx, issue.Key, issue.Generation, id, time.Now())
	return err
}

// The GitHub fixture has no updateRefs or compare commit list; both use its real Git repository.
func serveTaskRefReuse(t *testing.T, rig *taskBranchRig, truncated bool, updates ...func(before, after string)) {
	t.Helper()
	rig.serve(t, taskRefReuseHandler(t, rig, truncated, updates...))
}

func taskRefReuseHandler(t *testing.T, rig *taskBranchRig, truncated bool, updates ...func(before, after string)) func(http.ResponseWriter, *http.Request) bool {
	t.Helper()
	git := fixturegit.Isolated(t, t.TempDir())
	dir := rig.github.Dir()
	return func(w http.ResponseWriter, r *http.Request) bool {
		switch r.Method + " " + r.URL.Path {
		case "GET /repos/acme/widgets":
			_, _ = fmt.Fprint(w, `{"node_id":"test-repo","full_name":"acme/widgets","default_branch":"main"}`)
			return true
		case "POST /graphql":
			var request struct {
				Query     string `json:"query"`
				Variables struct {
					RepositoryID string `json:"repositoryId"`
					Name         string `json:"name"`
					Before       string `json:"beforeOid"`
					After        string `json:"afterOid"`
					Force        bool   `json:"force"`
				} `json:"variables"`
			}
			err := json.NewDecoder(r.Body).Decode(&request)
			v := request.Variables
			if err != nil || !strings.Contains(request.Query, "updateRefs") || v.RepositoryID != "test-repo" ||
				!strings.HasPrefix(v.Name, "refs/heads/") || !commitid.Valid(v.Before) || !commitid.Valid(v.After) || !v.Force {
				t.Errorf("invalid conditional ref update: %+v (%v)", request, err)
				w.WriteHeader(http.StatusBadRequest)
				return true
			}
			for _, update := range updates {
				update(v.Before, v.After)
			}
			if _, err := git.Try(dir, "git", "update-ref", v.Name, v.After, v.Before); err != nil {
				_, _ = fmt.Fprint(w, `{"errors":[{"message":"the ref moved"}]}`)
			} else {
				_, _ = fmt.Fprint(w, `{"data":{"updateRefs":{"clientMutationId":null}}}`)
			}
			return true
		}
		rangePath, ok := strings.CutPrefix(r.URL.Path, "/repos/acme/widgets/compare/")
		if !ok || r.Method != http.MethodGet || r.URL.RawQuery != "" {
			return false
		}
		base, head, ok := strings.Cut(rangePath, "...")
		if !ok || !commitid.Valid(base) || !commitid.Valid(head) {
			t.Errorf("compare range = %q, want two immutable commit IDs", rangePath)
			w.WriteHeader(http.StatusBadRequest)
			return true
		}
		commits, err := git.Try(dir, "git", "log", "--reverse", "--topo-order", "--format=%H%x00%P%x00%B%x00", base+".."+head)
		if err != nil {
			t.Errorf("compare %s: %v: %s", rangePath, err, commits)
			w.WriteHeader(http.StatusInternalServerError)
			return true
		}
		fields := strings.Split(commits, "\x00")
		list := make([]map[string]any, 0, len(fields)/3)
		for i := 0; i+2 < len(fields); i += 3 {
			var parents []map[string]string
			for _, parent := range strings.Fields(fields[i+1]) {
				parents = append(parents, map[string]string{"sha": parent})
			}
			list = append(list, map[string]any{"sha": strings.TrimSpace(fields[i]), "parents": parents,
				"commit": map[string]string{"message": strings.TrimRight(fields[i+2], "\n")}})
		}
		other, err := git.Try(dir, "git", "rev-list", "--count", head+".."+base)
		if err != nil {
			t.Errorf("compare %s: %v: %s", rangePath, err, other)
			w.WriteHeader(http.StatusInternalServerError)
			return true
		}
		ahead := len(list)
		status := "diverged"
		switch {
		case ahead == 0 && strings.TrimSpace(other) == "0":
			status = "identical"
		case ahead == 0:
			status = "behind"
		case strings.TrimSpace(other) == "0":
			status = "ahead"
		}
		if truncated && ahead > 0 {
			list = list[:ahead-1]
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"status": status, "ahead_by": ahead, "total_commits": ahead, "commits": list}); err != nil {
			t.Errorf("write compare %s: %v", rangePath, err)
		}
		return true
	}
}

func (rig *taskBranchRig) refKeptNotices(t *testing.T) []string {
	t.Helper()
	rows, err := rig.pool.Query(t.Context(), `select payload->>'role' || ': ' || (payload->>'reason')
		from outbox where kind = 'notice' and payload->>'kind' = 'task-ref-kept'`)
	if err != nil {
		t.Fatal(err)
	}
	notices, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return notices
}

func (rig *taskBranchRig) requireRefKeptNotice(t *testing.T, branch, commit string) {
	t.Helper()
	var matching []string
	for _, notice := range rig.refKeptNotices(t) {
		if strings.HasPrefix(notice, "architect: The new task is starting on "+branch+" at ") {
			matching = append(matching, notice)
		}
	}
	if len(matching) != 1 || !strings.Contains(matching[0], commit) {
		t.Fatalf("notices for %s = %q, want exactly one naming %s", branch, matching, commit)
	}
}
