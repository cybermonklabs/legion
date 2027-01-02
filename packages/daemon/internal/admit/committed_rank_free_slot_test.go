package admit

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

// TestOneFreeSlotFollowsOnlyTheRankDispatchCommitted gives one free slot to an unrelated issue or to a child
// that Dispatch created after it. With no committed rank, creation order gives the slot to the unrelated issue.
// The child's rank that Dispatch has not committed does not change that: the child's own board rank, a reply
// to an outstanding rank question, an older order, and an order at the committed revision with other keys.
// The child takes the slot only when Dispatch commits an order that places it first.
func TestOneFreeSlotFollowsOnlyTheRankDispatchCommitted(t *testing.T) {
	t.Parallel()
	const holder, parent, unrelated, child = "LEGION-1", "LEGION-2", "LEGION-3", "LEGION-4"
	creationOrder := []string{holder, parent, unrelated, child}
	childFirst := []string{child, holder, parent, unrelated}
	for _, tc := range []struct {
		name        string
		childRank   string
		uncommitted bool
		committed   bool
		winner      string
	}{
		{name: "no rank, so creation order", childRank: "D", winner: unrelated},
		{name: "a rank Dispatch has not committed", childRank: "0", uncommitted: true, winner: unrelated},
		{name: "a rank Dispatch committed", childRank: "0", committed: true, winner: child},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			seedSlottedInPhase(t, pool, testProject, holder, "A", phase.Admitted, nil)
			p0Tree(t, pool, parent, "B", record.NoPriority, true)
			p0Queued(t, pool, unrelated, "C", record.NoPriority, nil)
			matrixMember(t, pool, parent, child, tc.childRank, phase.Admitted, "todo", func(issue *record.Issue) { issue.HandedOver = true })
			assertStandsAs(t, pool, unrelated, record.LineQueuedRoot, record.PartStarting, false)
			assertStandsAs(t, pool, child, record.LineFirstPhase, record.PartStarting, false)

			admission := quiet(t, 2)
			granted := make(map[string]bool)
			admission.UseTaskAdmission(func(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
				view := dispatch.WorkflowSnapshot{Issue: key, Project: testProject, Revision: 2, Open: true, Labeled: true,
					Status: "todo", Admission: dispatch.WorkflowAdmission{Eligible: true}}
				switch key {
				case holder:
					view.Status = "in_progress"
				case parent:
					view.Status = "needs_review"
				case child:
					view.Parent = &dispatch.WorkflowTaskReference{Issue: parent, TaskKey: "child"}
				}
				if granted[key] {
					view.Revision, view.Status = 3, "in_progress"
				}
				return view, nil
			}, func(string) {})
			admission.UseTaskGrantFence(func(_ context.Context, reservation record.SlotReservation) (int64, error) {
				if !reservation.MoveToActive {
					t.Errorf("the todo reservation of %s did not ask Dispatch for the checked status", reservation.Issue)
				}
				granted[reservation.Issue] = true
				return 3, nil
			})
			apply := func(ctx context.Context, fact intake.Fact) {
				t.Helper()
				if err := store.TransactAdmission(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					_, err := admission.Apply(ctx, tx, fact)
					return err
				}); err != nil {
					t.Fatalf("apply %T: %v", fact, err)
				}
			}
			order := func(revision int64, keys []string) {
				t.Helper()
				apply(t.Context(), intake.RankOrder{Project: testProject, Seq: revision, Revision: revision, Keys: keys})
			}
			pending := func() []record.SlotReservation {
				t.Helper()
				rows, err := store.ReadOnly(t.Context(), pool, "read pending admission slots", record.NewStore().SlotReservations)
				if err != nil {
					t.Fatal(err)
				}
				return rows
			}
			read := admission.ReadTaskAdmission(t.Context(), creationOrder)

			apply(read, intake.ControllerTick{})
			if rows := pending(); len(rows) != 0 || !slices.Equal(slottedKeys(t, pool), []string{holder}) {
				t.Fatalf("before Dispatch committed any order, admission reserved %+v and slotted %v, want the free slot left free",
					rows, slottedKeys(t, pool))
			}
			ask := rankAsk(t, admission)
			reply := buildTestRank(t, pool, admission, ask, record.PriorityFirst)
			if starting := reply.Bands[0].Starting; tc.uncommitted && (len(starting) == 0 || starting[0] != child) {
				t.Fatalf("premise: the reply to the outstanding rank question starts %v, want %s first by its board rank", starting, child)
			}

			order(2, creationOrder)
			if tc.uncommitted {
				apply(t.Context(), intake.RankDecisionRead{Ask: ask, Answer: &reply})
				order(2, childFirst)
				order(1, childFirst)
			}
			if tc.committed {
				order(3, childFirst)
			}
			if got := readTestRank(t, pool, admission); got.Unread != nil || got.Decision == nil || got.Decision.Committed == nil {
				t.Fatalf("rank state = %+v, want a current committed order", got)
			}

			apply(read, intake.ControllerTick{})
			reserved := pending()
			if len(reserved) != 1 || reserved[0].Issue != tc.winner {
				t.Fatalf("the one free slot was reserved for %+v, want %s alone (committed order %v)",
					reserved, tc.winner, readTestRank(t, pool, admission).Decision.Committed)
			}
			checked, err := admission.ReadTaskGrantChecks(read, reserved)
			if err != nil {
				t.Fatal(err)
			}
			apply(checked, intake.ControllerTick{})
			if got, want := slottedKeys(t, pool), []string{holder, tc.winner}; !slices.Equal(got, want) {
				t.Fatalf("slots after Dispatch granted the reservation = %v, want %v", got, want)
			}
			if rows := pending(); len(rows) != 0 {
				t.Fatalf("reservations left after the grant: %+v", rows)
			}
		})
	}
}
