package admit

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

const (
	acHeldTask   = "Continue LEGION-300. Issue: LEGION-300. Phase: implementing."
	acHeldReason = "a review asked for changes, while these Dispatch children of LEGION-300 were open: LEGION-301 (backlog)"
)

func TestTheTickNamesAWaitingParentBlockedByItsOpenChildren(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 2)
	spWaiting(t, pool, spParent, phase.Implementing, acHeldTask, acHeldReason, nil)
	seedMirrorChild(t, pool, spChild, "backlog", spParent)
	seedMirrorChild(t, pool, "LEGION-302", "done", spParent)

	var held []record.HeldIssue
	var blocked []record.BlockedIssue
	inTx(t, pool, func(tx pgx.Tx) {
		reading, err := admission.tickRead(context.Background(), tx, func() (*passJudgement, error) {
			return (&operation{Admission: admission}).finalJudgement(context.Background(), tx)
		})
		if err != nil {
			t.Fatalf("read the tick's rows: %v", err)
		}
		held, blocked = reading.held, reading.blocked
	})
	if want := []record.BlockedIssue{{Issue: spParent, BlockedBy: []string{spChild}}}; !reflect.DeepEqual(blocked, want) {
		t.Fatalf("the tick's blocked list = %+v, want %+v: the waiting parent with its one open child", blocked, want)
	}
	want := record.HeldIssue{Issue: spParent, Reason: record.HeldAwaitingChildren, HeldBy: []string{spChild}}
	if !slices.ContainsFunc(held, func(row record.HeldIssue) bool { return reflect.DeepEqual(row, want) }) {
		t.Fatalf("the tick's held list = %+v, want %+v beside it", held, want)
	}
}

func TestAFactsPassStartsNoRoleOfAWaitingParent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		at     phase.Phase
		starts int
	}{
		{name: "in implementing, the control", at: phase.Implementing, starts: 1},
		{name: "in awaiting_children", at: phase.AwaitingChildren},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, 1)
			spSeedParent(t, pool, spParent, tc.at, true, func(issue *record.Issue) {
				if tc.at == phase.AwaitingChildren {
					waited := fixedNow.Add(-2 * time.Hour)
					issue.ChildrenWait = &record.ChildrenWait{Start: phase.Implementing, Task: acHeldTask, Reason: acHeldReason, Since: waited}
					issue.ChildrenWaitedAt = &waited
				}
			})
			if tc.at == phase.AwaitingChildren {
				seedMirrorChild(t, pool, spChild, "backlog", spParent)
			}
			token := putWorkerClaim(t, pool, spParent, spParent, claim.RoleImplementer, 1, supervise.StateQueued)
			markGivenEntry(t, pool, token, seededEntry-1)
			seedStandingEntry(t, pool, record.PhaseRow{Issue: spParent, Role: claim.RoleImplementer, Claim: token},
				seededEntry, seededEntryTask(spParent), fixedNow.Add(-time.Hour))

			applyPlannedFactPass(t, pool, admission, "pass")

			if starts := convergeStarts(t, pool, spParent); len(starts) != tc.starts {
				t.Fatalf("the start rows of %s in %s = %+v, want %d", spParent, tc.at, starts, tc.starts)
			}
		})
	}
}

func TestARestartBetweenTheMoveAndTheReturnChangesNothing(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	given := "Continue LEGION-300. Issue: LEGION-300. Phase: implementing. Reason: a review asked for changes."
	spSeedParent(t, pool, spParent, phase.Implementing, true, nil)
	seedPullRequest(t, pool, spParent, 42, record.PullRequestOpen)
	seedStandingEntry(t, pool, record.PhaseRow{Issue: spParent, Role: claim.RoleImplementer, Claim: "implementer"}, 3, given, fixedNow.Add(-time.Hour))
	seedMirrorChild(t, pool, spChild, "backlog", spParent)

	spPass(t, pool, quiet(t, 2))
	moved := issue(t, pool, spParent)
	if moved.Phase != phase.AwaitingChildren || moved.ChildrenWait == nil || moved.ChildrenWait.Task != given {
		t.Fatalf("the parent after the move = phase %s, held start %+v; want awaiting_children holding implementing on %q", moved.Phase, moved.ChildrenWait, given)
	}

	restarted := quiet(t, 2)
	spPass(t, pool, restarted)
	if again := issue(t, pool, spParent); again.Phase != phase.AwaitingChildren || !sameHeldStart(again.ChildrenWait, moved.ChildrenWait) ||
		again.ChildrenWaitedAt == nil || !again.ChildrenWaitedAt.Equal(*moved.ChildrenWaitedAt) {
		t.Fatalf("the parent after the restarted daemon's first pass = %+v, want it waiting still as the move wrote it, %+v", again, moved)
	}

	spMirror(t, pool, spChild, "done", spParent, 2)
	spPass(t, pool, restarted)
	back := issue(t, pool, spParent)
	if back.Phase != phase.Implementing || back.ChildrenWait != nil {
		t.Fatalf("the parent after its child is done = phase %s, held start %+v; want implementing with nothing held", back.Phase, back.ChildrenWait)
	}
	starts := startsOf(t, pool, spParent)
	if len(starts) != 1 || starts[0].role != claim.RoleImplementer || !strings.HasPrefix(starts[0].task, given) {
		t.Fatalf("starts of %s = %+v, want the implementer's on the task it held", spParent, starts)
	}
}

func sameHeldStart(a, b *record.ChildrenWait) bool {
	return a != nil && b != nil && a.Start == b.Start && a.Task == b.Task && a.Reason == b.Reason && a.Since.Equal(b.Since)
}

func TestTheWaitOfAnImportedParentEndsWhenItsLastChildCloses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		staged, imported bool
	}{
		{name: "staged by the upgrade", staged: true},
		{name: "imported by Dispatch", staged: true, imported: true},
		{name: "control: an issue with no import row"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			admission := quiet(t, 2)
			given := "Continue LEGION-300. Issue: LEGION-300. Phase: implementing. Reason: a review asked for changes."
			spSeedParent(t, pool, spParent, phase.Implementing, true, nil)
			seedPullRequest(t, pool, spParent, 42, record.PullRequestOpen)
			seedStandingEntry(t, pool, record.PhaseRow{Issue: spParent, Role: claim.RoleImplementer, Claim: "implementer"}, 3, given, fixedNow.Add(-time.Hour))
			seedMirrorChild(t, pool, spChild, "backlog", spParent)
			spPass(t, pool, admission)
			waiting := issue(t, pool, spParent)
			if waiting.Phase != phase.AwaitingChildren || waiting.ChildrenWait == nil {
				t.Fatalf("premise: %s with its child open stands in %s holding %+v, want awaiting_children holding its start", spParent, waiting.Phase, waiting.ChildrenWait)
			}
			if tc.staged {
				inTx(t, pool, func(tx pgx.Tx) {
					ctx := context.Background()
					if _, err := tx.Exec(ctx, `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy)
						select key, project, gen_random_uuid(), generation, '[]', jsonb_build_object('issue', to_jsonb(i)) from issues i where key = $1`, spParent); err != nil {
						t.Fatalf("stage %s for the native import: %v", spParent, err)
					}
					if tc.imported {
						if _, err := tx.Exec(ctx, `update task_workflow_imports set payload = '{}', imported_at = now(),
							receipt = jsonb_build_object('import_id', import_id) where issue = $1`, spParent); err != nil {
							t.Fatalf("record Dispatch's import of %s: %v", spParent, err)
						}
					}
				})
			}
			spPass(t, pool, admission)
			if open := issue(t, pool, spParent); open.Phase != phase.AwaitingChildren || !sameHeldStart(open.ChildrenWait, waiting.ChildrenWait) {
				t.Fatalf("%s after a pass with its child still open stands in %s holding %+v, want the wait as it stood, %+v", spParent, open.Phase, open.ChildrenWait, waiting.ChildrenWait)
			}
			starts := startsOf(t, pool, spParent)

			spMirror(t, pool, spChild, "done", spParent, 2)
			spPass(t, pool, admission)

			back := issue(t, pool, spParent)
			if back.Phase != phase.Implementing || back.ChildrenWait != nil {
				t.Errorf("%s after its last child closed stands in %s holding %+v, want implementing with the wait ended", spParent, back.Phase, back.ChildrenWait)
			}
			inTx(t, pool, func(tx pgx.Tx) {
				ctx := context.Background()
				reading, err := admission.tickRead(ctx, tx, func() (*passJudgement, error) {
					return (&operation{Admission: admission}).finalJudgement(ctx, tx)
				})
				if err != nil {
					t.Fatalf("read the tick's rows: %v", err)
				}
				if i := slices.IndexFunc(reading.held, func(row record.HeldIssue) bool {
					return row.Issue == spParent && row.Reason == record.HeldAwaitingChildren
				}); i >= 0 {
					t.Errorf("the tick's held list after the last child closed names %+v, want no wait on children", reading.held[i])
				}
			})
			after := startsOf(t, pool, spParent)
			if !tc.staged {
				if len(after) != len(starts)+1 || after[len(after)-1].role != claim.RoleImplementer || !strings.HasPrefix(after[len(after)-1].task, given) {
					t.Fatalf("control: starts of %s after the return = %+v, want one more, the implementer's on the task it held", spParent, after)
				}
				return
			}
			if !reflect.DeepEqual(after, starts) {
				t.Fatalf("starts of %s after its last child closed = %+v, want them as they stood, %+v: Dispatch starts the tasks of an issue its import holds", spParent, after, starts)
			}
		})
	}
}
