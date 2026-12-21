package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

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

// Treating an existing join as ready would pass its manual commit to the new task.
// A complete comparison of the untouched join is the positive control in the same-needs test.
// The truncated case leaves out a commit from a comparison whose complete history would allow reuse.
func TestReusedJoinRefWithUnprovedHistoryHoldsAndTellsTheArchitectOnce(t *testing.T) {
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
			for attempt := 1; attempt <= 2; attempt++ {
				if err := rig.execute(id); err == nil || !strings.Contains(err.Error(), join) {
					t.Fatalf("try %d of d's start: %v, want a hold naming %s", attempt, err, join)
				}
			}
			if got := rig.github.Head(t, join); got != tip {
				t.Errorf("%s moved to %s, want %s", join, got, tip)
			}
			if got := rig.github.Head(t, branch); got != old {
				t.Errorf("%s moved to %s, want %s", branch, got, old)
			}
			notices := rig.joinFailedNotices(t)
			if len(notices) != 1 || !strings.HasPrefix(notices[0], "architect: ") || !strings.Contains(notices[0], join) ||
				!strings.Contains(notices[0], tip) || !strings.Contains(notices[0], "stop_task") {
				t.Fatalf("notices after two tries = %q, want one to the architect naming %s at %s and the remedy", notices, join, tip)
			}
		})
	}
}

// Checking only the repeated task's own pull requests or exact merged heads holds a even though
// the integrate task's squash merged its work. Main has the same tree as integrate, but not a's commit.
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
	if notices := rig.joinFailedNotices(t); len(notices) != 0 {
		t.Errorf("notices = %q, want none", notices)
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

	kept := rig.github.Commit(t, join, map[string]string{"repair.txt": "manual repair\n"}, "repair the join")
	rig.joinsAgain(t, "d")
	rig.run(t, "d")
	if got := rig.github.Head(t, join); got != kept {
		t.Errorf("a rejoin in the same allocation moved %s from %s to %s", join, kept, got)
	}
}

func joinedTaskForReuse(t *testing.T) (*taskBranchRig, string, string) {
	t.Helper()
	rig := newTaskBranchRig(t, twoNeeds...)
	rig.runner.handlers = []intake.Handler{&outboxFactHandler{}}
	a := rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"a.txt": "a\n"}, "a's work")
	c := rig.github.Commit(t, rig.branch(t, "c"), map[string]string{"c.txt": "c\n"}, "c's work")
	rig.run(t, "d")
	return rig, a, c
}

func readdJoinedTask(t *testing.T, rig *taskBranchRig, branch string, needs []string) {
	t.Helper()
	issue := taskBranchIssue
	rows, steps := plannedRows(2, []plannedTask{{id: "a"}, {id: "c"}, {id: "d", needs: needs}})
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
func serveTaskRefReuse(t *testing.T, rig *taskBranchRig, truncated bool) {
	t.Helper()
	git := fixturegit.Isolated(t, t.TempDir())
	dir := rig.github.Dir()
	rig.serve(t, func(w http.ResponseWriter, r *http.Request) bool {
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
				!strings.HasPrefix(v.Name, "refs/heads/") || !record.IsCommitID(v.Before) || !record.IsCommitID(v.After) || !v.Force {
				t.Errorf("invalid conditional ref update: %+v (%v)", request, err)
				w.WriteHeader(http.StatusBadRequest)
				return true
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
		if !ok || !record.IsCommitID(base) || !record.IsCommitID(head) {
			t.Errorf("compare range = %q, want two immutable commit IDs", rangePath)
			w.WriteHeader(http.StatusBadRequest)
			return true
		}
		commits, err := git.Try(dir, "git", "log", "--format=%H%x00%P%x00%B%x00", base+".."+head)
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
	})
}
