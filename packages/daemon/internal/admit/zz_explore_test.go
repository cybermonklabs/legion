package admit

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestExploreNewerRevisionAfterHold(t *testing.T) {
	for _, mode := range []string{"newer wait", "newer testing"} {
		t.Run(mode, func(t *testing.T) {
			const child = "LEGION-930"
			pool := migratedPool(t)
			seedWaiting(t, pool, child, "A")
			seedNoRankRoute(t, pool)
			admission := quiet(t, 1)
			held := useCapacityGate(admission)
			status, revision := "todo", int64(7)
			compatible := dispatch.WorkflowAdmission{Eligible: true}
			var sent []string
			admission.UseTaskAdmission(func(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
				return dispatch.WorkflowSnapshot{Issue: issue, Project: testProject, Revision: revision, Open: true,
					Labeled: true, Status: status, Admission: compatible}, nil
			}, func(string) {})
			admission.UseTaskGrantFence(func(_ context.Context, reservation record.SlotReservation) (int64, error) {
				sent = append(sent, fmt.Sprintf("%s move=%t rev=%d local=%d", reservation.ID, reservation.MoveToActive, reservation.Revision, reservation.LocalRevision))
				if revision == 7 {
					status, revision = "in_progress", 8
					return 8, nil
				}
				if reservation.MoveToActive {
					return 8, nil
				}
				return revision, nil
			})
			read := func() context.Context { return admission.ReadTaskAdmission(t.Context(), []string{child}) }
			pass := func(ctx context.Context) {
				t.Helper()
				if err := store.TransactAdmission(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					_, err := admission.Apply(ctx, tx, intake.ControllerTick{})
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			reservations := func() []record.SlotReservation {
				rows, err := store.ReadOnly(t.Context(), pool, "read", record.NewStore().SlotReservations)
				if err != nil {
					t.Fatal(err)
				}
				return rows
			}
			check := func(ctx context.Context) context.Context {
				c, err := admission.ReadTaskGrantChecks(ctx, reservations())
				if err != nil {
					t.Fatal(err)
				}
				return c
			}
			dump := func(step string) {
				i := issue(t, pool, child)
				t.Logf("%s: sent=%v reservations=%+v slots=%+v starts=%d status=%s dispatch=%s seq=%d statusWrites=%d",
					step, sent, reservations(), slots(t, pool), architectStarts(t, pool, child), i.Status, i.DispatchStatus, i.LastDispatchSeq, statusWrites(t, pool, child))
			}
			pass(read())
			checked := check(read())
			held.Store(true)
			check(read())
			pass(checked)
			dump("during hold")
			held.Store(false)
			if mode == "newer wait" {
				revision = 9
				compatible = dispatch.WorkflowAdmission{BlockedBy: []string{"OTHER-55"}}
				if _, err := pool.Exec(t.Context(), `update issues set last_dispatch_seq = $2, status = 'in_progress' where key = $1`, child, revision); err != nil {
					t.Fatal(err)
				}
			} else {
				status, revision = "testing", 9
				if _, err := pool.Exec(t.Context(), `update issues set last_dispatch_seq = $2, status = $3, dispatch_status = $3 where key = $1`, child, revision, status); err != nil {
					t.Fatal(err)
				}
				admission.now = func() time.Time { return fixedNow.Add(time.Minute) }
			}
			for i := range 3 {
				pass(check(read()))
				dump(fmt.Sprintf("after hold pass %d", i+1))
			}
			if mode == "newer wait" {
				revision = 10
				compatible = dispatch.WorkflowAdmission{Eligible: true}
				for i := range 3 {
					pass(check(read()))
					dump(fmt.Sprintf("eligible pass %d", i+1))
				}
			}
		})
	}
}
