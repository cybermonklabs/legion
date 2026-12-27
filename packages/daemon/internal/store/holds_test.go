package store

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

const (
	heldWorker = claim.Token("legion-test-test-7-implementer")
	freeWorker = claim.Token("legion-test-test-7-tester")
)

func seedHolds(t *testing.T, st *Store) {
	t.Helper()
	execAll(t, st, `insert into claim_holds (conversion_id, token, class, project, tree, issue, role, tree_epoch, claim_generation,
			issue_generation, session, held_at, consumed_at, consumed_by, consumed_by_session, consumption_id)
		select c.conversion_id, h.token, h.class, 'TEST', 'TEST-7', 'TEST-7', h.role, 1, 3, 2, 'ses_held', now(),
			h.consumed_at, h.consumed_by, h.consumed_by_session, h.consumption_id
		from upgrade_cutover c, (values
			('legion-test-test-7-implementer', 'operator', 'implementer', null::timestamptz, null, null, null),
			('legion-test-test-7-tester', 'controller', 'tester', now(), 'operator', '', 'resume-1')
		) as h (token, class, role, consumed_at, consumed_by, consumed_by_session, consumption_id)
		where c.state <> 'reversed'`,
		`insert into person_holds (conversion_id, issue, generation, plan_version, task, hold_reason, waits_for, held_at)
		select c.conversion_id, h.issue, h.generation, 1, h.task, h.reason, h.waits, now()
		from upgrade_cutover c, (values
			('TEST-7', 2, 'a', 'escalated', 'a person'),
			('TEST-8', 2, '', '', '')
		) as h (issue, generation, task, reason, waits)
		where c.state <> 'reversed'`)
}

func TestTheStandingClaimHoldsAreTheUnconsumedOnesOfTheTokensAsked(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	seedHolds(t, st)
	var holds map[claim.Token]ClaimHold
	if err := TransactWith(t.Context(), st.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		holds, err = StandingClaimHoldsTx(ctx, tx, []claim.Token{heldWorker, freeWorker, "legion-test-test-9-reviewer"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	hold, held := holds[heldWorker]
	if len(holds) != 1 || !held {
		t.Fatalf("standing holds = %v, want %s's alone: the tester's hold is consumed and the reviewer has none", holds, heldWorker)
	}
	if hold.Class != HoldByOperator || hold.Issue != "TEST-7" || hold.ClaimGeneration != 3 || hold.IssueGeneration == nil ||
		*hold.IssueGeneration != 2 || hold.Session != "ses_held" {
		t.Fatalf("the standing hold reads %+v, want the operator's hold of TEST-7 at claim generation 3, issue generation 2, session ses_held", hold)
	}
}

func TestTheStandingPersonHoldsOfAnIssueGenerationAreItsTasksAndItsOwnPhase(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	seedHolds(t, st)
	read := func(issue string, generation uint64) []string {
		var got []string
		if err := TransactWith(t.Context(), st.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			holds, err := StandingPersonHoldsTx(ctx, tx, issue, generation)
			for _, h := range holds {
				got = append(got, h.Issue+"/"+h.Task+"/"+h.HoldReason+"/"+h.WaitsFor)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := read("TEST-7", 2); !slices.Equal(got, []string{"TEST-7/a/escalated/a person"}) {
		t.Fatalf("person holds of TEST-7 at 2 = %q, want task a's", got)
	}
	if got := read("TEST-8", 2); !slices.Equal(got, []string{"TEST-8///"}) {
		t.Fatalf("person holds of TEST-8 at 2 = %q, want the issue's own", got)
	}
	if got := read("TEST-7", 3); len(got) != 0 {
		t.Fatalf("person holds of TEST-7 at a later generation = %q, want none", got)
	}
}
