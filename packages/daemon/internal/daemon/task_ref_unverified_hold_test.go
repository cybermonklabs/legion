package daemon

import (
	"context"
	"fmt"
	"net/http"
	"slices"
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

func unverifiedHoldNotices(t *testing.T, rig *taskBranchRig, branch string) []string {
	t.Helper()
	var held []string
	for _, n := range queuedPayloadsOf[record.Notice](t, rig, record.OutboxKindNotice) {
		if n.Kind == record.TaskJoinFailedNotice && n.Role == claim.RoleArchitect && strings.Contains(n.Reason, branch) {
			held = append(held, n.Reason)
		}
	}
	return held
}

// A re-added task whose ref registration could not read waits while GitHub shows a reason not to
// move the ref. Each reason that does not end on its own tells the architect once: an earlier pull
// request still open on the ref, and a comparison GitHub answers only in part, as unkept commits do.
//
// The fault it catches is a hold nobody hears of: the row retries for ever while the architect saw
// only the ref listed as unverified at registration. Its control is the unkept-commits case, which
// told the architect before this test.
func TestAnUnverifiedReaddedRefTellsTheArchitectOfEachHold(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		pull      string
		truncated bool
	}{
		{name: "control: unkept commits, earlier pull request closed", pull: "closed"},
		{name: "earlier pull request still open", pull: "open"},
		{name: "comparison answered in part", truncated: true},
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
			var errs []string
			for range 2 {
				if err := rig.execute(row); err == nil {
					t.Fatalf("the start of b over unverified history finished, want it held (tip %s)", old)
				} else {
					errs = append(errs, err.Error())
				}
			}
			if got := rig.github.Head(t, branch); got != old {
				t.Fatalf("%s moved to %s while unverified, want it left at %s", branch, got, old)
			}
			if notices := unverifiedHoldNotices(t, rig, branch); len(notices) != 1 {
				t.Fatalf("architect notices naming %s = %d %q, want exactly 1; the row answered %q",
					branch, len(notices), notices, slices.Compact(errs))
			}
		})
	}
}
