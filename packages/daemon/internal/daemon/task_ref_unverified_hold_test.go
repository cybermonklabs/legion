package daemon

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// readdUnverified removes task id and gives it back in version 2, as a registration whose read of
// GitHub failed takes it: its earlier ref recorded unread. Then it starts the task as the start of
// a task does.
func readdUnverified(t *testing.T, rig *taskBranchRig, tasks []plannedTask, id, branch string) {
	t.Helper()
	issue := taskBranchIssue
	rows, steps := plannedRows(2, tasks)
	v := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 2, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner, GivenAt: time.Now()}
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		task := storedTaskID(t, tx, rig.records, issue.Key, issue.Generation, id)
		if err := rig.records.StopTask(ctx, tx, task, "old task stopped"); err != nil {
			return err
		}
		if err := rig.records.DeleteTasks(ctx, tx, issue.Key, issue.Generation, []string{id}); err != nil {
			return err
		}
		if err := rig.records.PutPlan(ctx, tx, v, rows, record.NameAgents(nil, nil, nil, steps)); err != nil {
			return err
		}
		if err := record.KeepReaddedRefs(ctx, tx, issue.Key, issue.Generation, id, map[string]record.ReaddedRef{branch: {Unread: true}}); err != nil {
			return err
		}
		task = storedTaskID(t, tx, rig.records, issue.Key, issue.Generation, id)
		if _, err := rig.records.AssignTaskBranch(ctx, tx, task); err != nil {
			return err
		}
		if err := rig.records.MoveTask(ctx, tx, task, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning); err != nil {
			return err
		}
		_, err := rig.records.WaitForJoin(ctx, tx, issue.Key, issue.Generation, id, time.Now())
		return err
	}); err != nil {
		t.Fatalf("remove and give back task %s unverified: %v", id, err)
	}
}

// A readable re-add must not silently move its earlier tip or leave the architect without a
// notice when the work is not known to be kept. The unreadable ref controls that a failed
// GitHub read still leaves the branch row pending and sends no notice.
func TestAnUnverifiedReaddedRefStartsInPlaceAndNotifiesTheArchitect(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		pull       string
		truncated  bool
		unreadable bool
		want       string
	}{
		{name: "unkept commits, earlier pull request closed", pull: "closed"},
		{name: "earlier pull request still open", pull: "open", want: "#43"},
		{name: "comparison answered in part", truncated: true, want: "GitHub did not show a complete list"},
		{name: "GitHub cannot read the ref", unreadable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tasks := []plannedTask{{id: "a"}, {id: "b"}}
			rig := newTaskBranchRig(t, tasks...)
			rig.runner.handlers = []intake.Handler{&outboxFactHandler{}}
			rig.run(t, "b")
			branch := rig.branch(t, "b")
			old := rig.github.Commit(t, branch, map[string]string{"b.txt": "b's own work\n"}, "b's own work")
			gitHub := taskRefReuseHandler(t, rig, tc.truncated)
			rig.serve(t, func(w http.ResponseWriter, r *http.Request) bool {
				if tc.unreadable && r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widgets/git/ref/heads/"+branch {
					w.WriteHeader(http.StatusServiceUnavailable)
					return true
				}
				if tc.pull != "" && r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widgets/pulls" && r.URL.Query().Get("head") == "acme:"+branch {
					_, _ = fmt.Fprintf(w, `[{"number":43,"state":%q,"head":{"ref":%q,"sha":%q,"repo":{"full_name":"acme/widgets"}},"base":{"ref":"main","repo":{"full_name":"acme/widgets"}}}]`, tc.pull, branch, old)
					return true
				}
				return gitHub(w, r)
			})
			readdUnverified(t, rig, tasks, "b", branch)
			if rig.task(t, "b").BranchAllocation == 0 {
				t.Fatal("the given-back task b holds no allocation: the test does not reach the reused-ref path")
			}
			row, err := rig.queue("b")
			if err != nil {
				t.Fatal(err)
			}
			result := rig.execute(row)
			if tc.unreadable {
				if !githubAnswered(result, http.StatusServiceUnavailable) || !taskBranchRowPending(t, rig, row) {
					t.Fatalf("branch preparation = %v, want GitHub's 503 and a pending row", result)
				}
			} else if result != nil || taskBranchRowPending(t, rig, row) {
				t.Fatalf("branch preparation = %v, want the row finished", result)
			}
			if got := rig.github.Head(t, branch); got != old {
				t.Fatalf("%s moved to %s, want it left at %s", branch, got, old)
			}
			var notices []record.Notice
			for _, notice := range queuedPayloadsOf[record.Notice](t, rig, record.OutboxKindNotice) {
				if notice.Kind == record.TaskRefKeptNotice || notice.Kind == record.TaskJoinFailedNotice {
					notices = append(notices, notice)
				}
			}
			if tc.unreadable {
				if len(notices) != 0 {
					t.Fatalf("notices during the outage = %+v, want none", notices)
				}
				return
			}
			want := tc.want
			if want == "" {
				want = "It keeps these commits: " + old
			}
			if len(notices) != 1 || notices[0].Kind != record.TaskRefKeptNotice || notices[0].Role != claim.RoleArchitect ||
				!strings.Contains(notices[0].Reason, branch) || !strings.Contains(notices[0].Reason, want) {
				t.Fatalf("notices = %+v, want one for the architect naming %s and %q", notices, branch, want)
			}
		})
	}
}
