package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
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
		`insert into person_holds (conversion_id, issue, generation, plan_version, task, hold_reason, waits_for, held_at, captured_seq)
		select c.conversion_id, h.issue, h.generation, 1, h.task, h.reason, h.waits, now(), 1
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

const (
	operatorHeld   = claim.Token("legion-test-test-7-implementer")
	controllerHeld = claim.Token("legion-test-test-7-tester")
	unheldWorker   = claim.Token("legion-test-test-7-reviewer")
	controllerOwn  = claim.Token("legion-test-controller")
)

func seedConsumableHolds(t *testing.T, st *Store) {
	t.Helper()
	execAll(t, st,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('TEST-7', 'TEST-7', 'TEST', 'a held issue', 'implementing', 2, 'in_progress', 'A', 1)`,
		`insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ('legion-test-test-7-implementer', 'TEST', 'TEST-7', 'TEST-7', 'implementer', 3, 1, 'ses_held', '', 'queued', 0, 0, 0, 0),
			('legion-test-test-7-tester', 'TEST', 'TEST-7', 'TEST-7', 'tester', 3, 1, 'ses_held', '', 'queued', 0, 0, 0, 0),
			('legion-test-test-7-reviewer', 'TEST', 'TEST-7', 'TEST-7', 'reviewer', 3, 1, '', '', 'queued', 0, 0, 0, 0),
			('legion-test-controller', 'TEST', '', '', 'controller', 3, 1, 'ses_controller', '', 'queued', 0, 0, 0, 0)`,
		`insert into claim_holds (conversion_id, token, class, project, tree, issue, role, tree_epoch, claim_generation,
			issue_generation, session, held_at)
		select c.conversion_id, h.token, h.class, 'TEST', h.tree, h.issue, h.role, 1, 3, h.issue_generation, 'ses_held', now()
		from upgrade_cutover c, (values
			('legion-test-test-7-implementer', 'operator', 'implementer', 'TEST-7', 'TEST-7', 2::bigint),
			('legion-test-test-7-tester', 'controller', 'tester', 'TEST-7', 'TEST-7', 2::bigint),
			('legion-test-controller', 'controller', 'controller', '', '', null::bigint)
		) as h (token, class, role, tree, issue, issue_generation)
		where c.state <> 'reversed'`)
}

func standingHolds(t *testing.T, st *Store) []string {
	t.Helper()
	rows, err := st.Pool().Query(t.Context(), `select token from claim_holds where consumed_at is null order by token`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var tokens []string
	for rows.Next() {
		var token string
		if err := rows.Scan(&token); err != nil {
			t.Fatal(err)
		}
		tokens = append(tokens, token)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return tokens
}

func TestAnOperatorConsumesAClaimHoldOnceAndASecondConsumptionAnswersTheFirst(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	seedConsumableHolds(t, st)

	first, err := ConsumeClaimHold(t.Context(), st.Pool(), ConsumeClaimHoldRequest{
		Token: operatorHeld, By: HoldByOperator, Session: "ses_operator", ConsumptionID: "resume-1", OutOfWorkflow: record.OutOfWorkflow})
	if err != nil {
		t.Fatal(err)
	}
	if !first.Consumed || first.Hold.Class != HoldByOperator || first.By != HoldByOperator || first.ConsumptionID != "resume-1" {
		t.Fatalf("the operator's consumption = %+v, want the operator's hold consumed under resume-1", first)
	}

	again, err := ConsumeClaimHold(t.Context(), st.Pool(), ConsumeClaimHoldRequest{
		Token: operatorHeld, By: HoldByOperator, Session: "ses_operator", ConsumptionID: "resume-2", OutOfWorkflow: record.OutOfWorkflow})
	if err != nil {
		t.Fatal(err)
	}
	if again.Consumed || again.ConsumptionID != "resume-1" || !again.At.Equal(first.At) {
		t.Fatalf("the second consumption = %+v, want the first, resume-1 at %s, and no consumption of its own", again, first.At)
	}
	if got := standingHolds(t, st); !slices.Equal(got, []string{string(controllerOwn), string(controllerHeld)}) {
		t.Fatalf("the standing holds after the consumption = %q, want the two the operator did not take", got)
	}

	if _, err := ConsumeClaimHold(t.Context(), st.Pool(), ConsumeClaimHoldRequest{
		Token: unheldWorker, By: HoldByOperator, Session: "ses_operator", ConsumptionID: "resume-3", OutOfWorkflow: record.OutOfWorkflow}); !errors.Is(err, ErrClaimNotHeld) {
		t.Fatalf("the consumption of a claim no hold ever stood on = %v, want ErrClaimNotHeld", err)
	}
}

func TestTheLaunchAConsumedHoldOwesNamesTheHoldAndTheGenerationItCaptured(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		moved []string
		owed  bool
	}{
		{name: "the claim has not launched since the consumption", owed: true},
		{name: "control: the claim launched since the consumption",
			moved: []string{`update claims set generation = 4 where token = 'legion-test-test-7-implementer'`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			seedConsumableHolds(t, st)
			taken, err := ConsumeClaimHold(t.Context(), st.Pool(), ConsumeClaimHoldRequest{
				Token: operatorHeld, By: HoldByOperator, Session: "ses_operator", ConsumptionID: "resume-1", OutOfWorkflow: record.OutOfWorkflow})
			if err != nil || !taken.Consumed {
				t.Fatalf("the consumption = %+v, %v, want it consumed", taken, err)
			}
			execAll(t, st, tc.moved...)

			owed, err := OwedHoldLaunches(t.Context(), st.Pool(), record.OutOfWorkflow)
			if err != nil {
				t.Fatal(err)
			}

			var want []OwedHoldLaunch
			if tc.owed {
				want = []OwedHoldLaunch{{Token: operatorHeld, By: HoldByOperator, Hold: taken.Hold.ID, Generation: 3}}
			}
			if !slices.Equal(owed, want) {
				t.Fatalf("the launches consumed holds owe = %+v, want %+v", owed, want)
			}
		})
	}
}

var secondConversion = []string{
	`update upgrade_cutover set state = 'reversed', state_at = now() where state <> 'reversed'`,
	`insert into upgrade_cutover (state, recorded_versions, admission_contract) values ('converted', '{}', 'legion-upgrade-repair-1')`,
}

func TestAReplayedConsumptionTakesNoLaterHoldOfTheClaim(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	seedConsumableHolds(t, st)
	consume := func(consumption string) ClaimHoldConsumption {
		t.Helper()
		taken, err := ConsumeClaimHold(t.Context(), st.Pool(), ConsumeClaimHoldRequest{
			Token: operatorHeld, By: HoldByOperator, Session: "ses_operator", ConsumptionID: consumption, OutOfWorkflow: record.OutOfWorkflow})
		if err != nil {
			t.Fatal(err)
		}
		return taken
	}
	first := consume("resume-1")
	if !first.Consumed {
		t.Fatalf("the first consumption = %+v, want the hold consumed", first)
	}
	execAll(t, st, append(slices.Clone(secondConversion), `insert into claim_holds (conversion_id, token, class, project, tree, issue,
			role, tree_epoch, claim_generation, issue_generation, session, held_at)
		select c.conversion_id, h.token, h.class, h.project, h.tree, h.issue, h.role, h.tree_epoch, h.claim_generation,
			h.issue_generation, h.session, now()
		from claim_holds h, upgrade_cutover c where h.token = 'legion-test-test-7-implementer' and c.state = 'converted'`)...)

	replayed := consume("resume-1")
	if replayed.Consumed || replayed.Hold.ID != first.Hold.ID || replayed.ConsumptionID != "resume-1" || !replayed.At.Equal(first.At) {
		t.Fatalf("the replayed consumption = %+v, want the first, of hold %d under resume-1 at %s, and no consumption of its own",
			replayed, first.Hold.ID, first.At)
	}
	if got := standingHolds(t, st); !slices.Equal(got, []string{string(controllerOwn), string(operatorHeld), string(controllerHeld)}) {
		t.Fatalf("the standing holds after the replay = %q, want the second conversion's hold of %s still standing", got, operatorHeld)
	}

	fresh := consume("resume-2")
	if !fresh.Consumed || fresh.Hold.ID == first.Hold.ID || fresh.Hold.ConversionID == first.Hold.ConversionID || fresh.ConsumptionID != "resume-2" {
		t.Fatalf("a new consumption = %+v, want the second conversion's hold consumed under resume-2", fresh)
	}
	if got := standingHolds(t, st); !slices.Equal(got, []string{string(controllerOwn), string(controllerHeld)}) {
		t.Fatalf("the standing holds after the new consumption = %q, want the two the operator did not take", got)
	}
}

func TestTheControllerConsumesAControllerHoldAndNotAnOperators(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	seedConsumableHolds(t, st)

	var refused *HoldAuthorityError
	_, err := ConsumeClaimHold(t.Context(), st.Pool(), ConsumeClaimHoldRequest{
		Token: operatorHeld, By: HoldByController, Session: "ses_controller", ConsumptionID: "resume-1", OutOfWorkflow: record.OutOfWorkflow})
	if !errors.As(err, &refused) || refused.Hold.Class != HoldByOperator {
		t.Fatalf("the controller's consumption of an operator's hold = %v, want a HoldAuthorityError naming the operator's class", err)
	}
	if got := standingHolds(t, st); !slices.Equal(got, []string{string(controllerOwn), string(operatorHeld), string(controllerHeld)}) {
		t.Fatalf("the standing holds after the refusal = %q, want all three still standing", got)
	}

	own, err := ConsumeClaimHold(t.Context(), st.Pool(), ConsumeClaimHoldRequest{
		Token: controllerHeld, By: HoldByController, Session: "ses_controller", ConsumptionID: "resume-2", OutOfWorkflow: record.OutOfWorkflow})
	if err != nil || !own.Consumed || own.By != HoldByController {
		t.Fatalf("the controller's consumption of a controller hold = %+v, %v, want it consumed", own, err)
	}
	byOperator, err := ConsumeClaimHold(t.Context(), st.Pool(), ConsumeClaimHoldRequest{
		Token: operatorHeld, By: HoldByOperator, Session: "ses_operator", ConsumptionID: "resume-3", OutOfWorkflow: record.OutOfWorkflow})
	if err != nil || !byOperator.Consumed {
		t.Fatalf("the operator's consumption of the hold the controller could not take = %+v, %v, want it consumed", byOperator, err)
	}
}

func TestAConsumptionIsStaleWhenTheClaimOrItsIssueMovedSinceTheCapture(t *testing.T) {
	t.Parallel()
	located := func(token claim.Token, incarnation string) string {
		return `update claims set locator = '{"runtime":"fake","claim":"` + string(token) + `","incarnation":"` + incarnation +
			`"}'::jsonb where token = '` + string(token) + `'`
	}
	for _, tc := range []struct {
		name  string
		moved []string
		by    HoldClass
		token claim.Token
		stale bool
	}{
		{name: "nothing moved", by: HoldByOperator, token: operatorHeld},
		{name: "the claim generation moved", by: HoldByOperator, token: operatorHeld, stale: true,
			moved: []string{`update claims set generation = 4 where token = 'legion-test-test-7-implementer'`}},
		{name: "the tree epoch moved", by: HoldByOperator, token: operatorHeld, stale: true,
			moved: []string{`update claims set tree_epoch = 2 where token = 'legion-test-test-7-implementer'`}},
		{name: "the claim is gone", by: HoldByOperator, token: operatorHeld, stale: true,
			moved: []string{`delete from claims where token = 'legion-test-test-7-implementer'`}},
		{name: "the issue generation moved", by: HoldByOperator, token: operatorHeld, stale: true,
			moved: []string{`update issues set generation = 3 where key = 'TEST-7'`}},
		{name: "the issue's phase is done under a workflow status", by: HoldByOperator, token: operatorHeld, stale: true,
			moved: []string{`update issues set phase = 'done' where key = 'TEST-7'`}},
		{name: "the issue is in backlog", by: HoldByOperator, token: operatorHeld, stale: true,
			moved: []string{`update issues set status = 'backlog' where key = 'TEST-7'`}},
		{name: "the issue is done", by: HoldByOperator, token: operatorHeld, stale: true,
			moved: []string{`update issues set phase = 'done', status = 'done' where key = 'TEST-7'`}},
		{name: "the conversion cleared the locator of the incarnation the hold captured, and nothing launched since",
			by: HoldByOperator, token: operatorHeld,
			moved: []string{`update claim_holds set incarnation = 'inc-1' where token = 'legion-test-test-7-implementer'`}},
		{name: "the incarnation the hold captured still runs", by: HoldByOperator, token: operatorHeld,
			moved: []string{`update claim_holds set incarnation = 'inc-1' where token = 'legion-test-test-7-implementer'`,
				located(operatorHeld, "inc-1")}},
		{name: "another incarnation runs than the one the hold captured", by: HoldByOperator, token: operatorHeld, stale: true,
			moved: []string{`update claim_holds set incarnation = 'inc-1' where token = 'legion-test-test-7-implementer'`,
				located(operatorHeld, "inc-2")}},
		{name: "an incarnation runs where the hold captured none", by: HoldByOperator, token: operatorHeld, stale: true,
			moved: []string{located(operatorHeld, "inc-1")}},
		{name: "the delivery the hold captured is gone", by: HoldByOperator, token: operatorHeld, stale: true,
			moved: []string{`update claim_holds set delivery_id = 'd-1' where token = 'legion-test-test-7-implementer'`}},
		{name: "the entry the hold captured is not the entry the claim serves now", by: HoldByOperator, token: operatorHeld, stale: true,
			moved: []string{`update claim_holds set entry = 1 where token = 'legion-test-test-7-implementer'`,
				`update claims set served_entry = 2 where token = 'legion-test-test-7-implementer'`}},
		{name: "the entry the hold captured is the entry the claim serves now", by: HoldByOperator, token: operatorHeld,
			moved: []string{`update claim_holds set entry = 2 where token = 'legion-test-test-7-implementer'`,
				`update claims set served_entry = 2 where token = 'legion-test-test-7-implementer'`}},
		{name: "a controller hold of a worker whose claim generation moved", by: HoldByController, token: controllerHeld, stale: true,
			moved: []string{`update claims set generation = 4 where token = 'legion-test-test-7-tester'`}},
		{name: "a controller hold of a worker whose delivery the hold captured is gone", by: HoldByController, token: controllerHeld, stale: true,
			moved: []string{`update claim_holds set delivery_id = 'd-1' where token = 'legion-test-test-7-tester'`}},
		{name: "the token the hold captured as the controller holds a tree's role now", by: HoldByController, token: controllerOwn, stale: true,
			moved: []string{`update claims set role = 'implementer', tree = 'TEST-7', issue = 'TEST-7' where token = 'legion-test-controller'`}},
		{name: "the controller's own claim is gone", by: HoldByController, token: controllerOwn, stale: true,
			moved: []string{`delete from claims where token = 'legion-test-controller'`}},
		{name: "the controller's own claim, whose captured incarnation's locator the conversion cleared", by: HoldByController, token: controllerOwn,
			moved: []string{`update claim_holds set incarnation = 'inc-1' where token = 'legion-test-controller'`}},
		{name: "the controller's own claim, where another incarnation runs than the one the hold captured", by: HoldByController, token: controllerOwn, stale: true,
			moved: []string{`update claim_holds set incarnation = 'inc-1' where token = 'legion-test-controller'`,
				located(controllerOwn, "inc-2")}},
		{name: "the controller's own claim, where an incarnation runs and the hold captured none", by: HoldByController, token: controllerOwn, stale: true,
			moved: []string{located(controllerOwn, "inc-1")}},
		{name: "the controller's own claim, whose generation and tree epoch moved, which its comparison does not read",
			by: HoldByController, token: controllerOwn,
			moved: []string{`update claims set generation = 9, tree_epoch = 7 where token = 'legion-test-controller'`}},
		{name: "the controller's own claim, whose entry moved, which its comparison does not read", by: HoldByController, token: controllerOwn,
			moved: []string{`update claim_holds set entry = 1 where token = 'legion-test-controller'`,
				`update claims set served_entry = 2 where token = 'legion-test-controller'`}},
		{name: "a spawned claim whose issue the store held at no generation then and holds none now", by: HoldByOperator, token: operatorHeld,
			moved: []string{`update claim_holds set issue_generation = 0 where token = 'legion-test-test-7-implementer'`,
				`delete from issues where key = 'TEST-7'`}},
		{name: "a spawned claim whose issue generation the hold left empty and the store holds none now", by: HoldByOperator, token: operatorHeld,
			moved: []string{`update claim_holds set issue_generation = null where token = 'legion-test-test-7-implementer'`,
				`delete from issues where key = 'TEST-7'`}},
		{name: "the issue the hold captured at a generation is gone", by: HoldByOperator, token: operatorHeld, stale: true,
			moved: []string{`delete from issues where key = 'TEST-7'`}},
		{name: "an issue the store did not hold at the capture is in the workflow now", by: HoldByOperator, token: operatorHeld, stale: true,
			moved: []string{`update claim_holds set issue_generation = 0 where token = 'legion-test-test-7-implementer'`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			seedConsumableHolds(t, st)
			execAll(t, st, tc.moved...)

			got, err := ConsumeClaimHold(t.Context(), st.Pool(), ConsumeClaimHoldRequest{
				Token: tc.token, By: tc.by, Session: "ses_actor", ConsumptionID: "resume-1", OutOfWorkflow: record.OutOfWorkflow})
			if !tc.stale {
				if err != nil || !got.Consumed {
					t.Fatalf("the consumption = %+v, %v, want it consumed", got, err)
				}
				return
			}
			var stale *HoldStaleError
			if !errors.As(err, &stale) {
				t.Fatalf("the consumption = %+v, %v, want a HoldStaleError", got, err)
			}
			if !slices.Contains(standingHolds(t, st), string(tc.token)) {
				t.Fatalf("the standing holds after the stale consumption = %q, want %s still held", standingHolds(t, st), tc.token)
			}
		})
	}
}

func TestAConsumptionComparesTheRunKeyTheHoldCapturedWithTheClaimsCurrentRun(t *testing.T) {
	t.Parallel()
	runKey := func(task string, generation, place, starts int) string {
		return fmt.Sprintf(`{"issue": "TEST-7", "generation": %d, "task": %q, "kind": "step", "place": %d, "starts": %d}`,
			generation, task, place, starts)
	}
	held := func(token claim.Token, key string) string {
		return `update claim_holds set run_key = '` + key + `'::jsonb where token = '` + string(token) + `'`
	}
	const runs = `insert into step_starts (issue, generation, task, kind, attempt.place, attempt.starts, claim, started_at, run, entry, branch, role)
		values ('TEST-7', 1, 'a', 'step', 1, 1, 'legion-test-test-7-implementer', '2026-12-20T09:00:00Z', 'ended', 1, 'legion/TEST-7', 'implementer'),
			('TEST-7', 2, 'a', 'step', 1, 1, 'legion-test-test-7-implementer', '2026-12-20T08:00:00Z', 'ended', 2, 'legion/TEST-7', 'implementer'),
			('TEST-7', 2, 'a', 'step', 1, 2, 'legion-test-test-7-implementer', '2026-12-20T07:00:00Z', 'open', 2, 'legion/TEST-7', 'implementer'),
			('TEST-7', 2, 'a', 'step', 2, 1, 'legion-test-test-7-tester', '2026-12-20T10:00:00Z', 'open', 2, 'legion/TEST-7', 'tester')`
	const openRunEnded = `update step_starts set run = 'ended'
		where issue = 'TEST-7' and generation = 2 and claim = 'legion-test-test-7-implementer'`
	const laterStart = `insert into step_starts (issue, generation, task, kind, attempt.place, attempt.starts, claim, started_at, run, entry, branch, role)
		values ('TEST-7', 2, 'a', 'step', 1, 3, 'legion-test-test-7-implementer', '2026-12-20T11:00:00Z', 'open', 3, 'legion/TEST-7', 'implementer')`
	current := runKey("a", 2, 1, 2)
	for _, tc := range []struct {
		name  string
		moved []string
		by    HoldClass
		token claim.Token
		stale bool
	}{
		{name: "the hold captured the claim's open run at its issue's generation, which an ended run started later than",
			by: HoldByOperator, token: operatorHeld, moved: []string{runs, held(operatorHeld, current)}},
		{name: "the claim's open run ended, and the hold captured its latest run at its issue's generation, not a later run at an earlier generation",
			by: HoldByOperator, token: operatorHeld, moved: []string{runs, openRunEnded, held(operatorHeld, runKey("a", 2, 1, 1))}},
		{name: "the hold captured no run, and the claim runs one", by: HoldByOperator, token: operatorHeld, moved: []string{runs}},
		{name: "the hold captured no run, and the claim runs none", by: HoldByOperator, token: operatorHeld},
		{name: "a later start of the step the hold captured opened since", by: HoldByOperator, token: operatorHeld, stale: true,
			moved: []string{runs, held(operatorHeld, current), openRunEnded, laterStart}},
		{name: "the hold captured an earlier start of the step than the open one", by: HoldByOperator, token: operatorHeld, stale: true,
			moved: []string{runs, held(operatorHeld, runKey("a", 2, 1, 1))}},
		{name: "the hold captured a run of another task", by: HoldByOperator, token: operatorHeld, stale: true,
			moved: []string{runs, held(operatorHeld, runKey("b", 2, 1, 2))}},
		{name: "the hold captured a run at another place, another claim's", by: HoldByOperator, token: operatorHeld, stale: true,
			moved: []string{runs, held(operatorHeld, runKey("a", 2, 2, 1))}},
		{name: "the hold captured the claim's latest run at a generation its issue has left", by: HoldByOperator, token: operatorHeld, stale: true,
			moved: []string{runs, openRunEnded, held(operatorHeld, runKey("a", 1, 1, 1))}},
		{name: "the hold captured a run, and the claim runs none at its issue's generation", by: HoldByOperator, token: operatorHeld, stale: true,
			moved: []string{held(operatorHeld, current)}},
		{name: "the controller's own hold, whose run key its comparison does not read", by: HoldByController, token: controllerOwn,
			moved: []string{runs, held(controllerOwn, current)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			seedConsumableHolds(t, st)
			execAll(t, st, tc.moved...)

			got, err := ConsumeClaimHold(t.Context(), st.Pool(), ConsumeClaimHoldRequest{
				Token: tc.token, By: tc.by, Session: "ses_actor", ConsumptionID: "resume-1", OutOfWorkflow: record.OutOfWorkflow})
			if !tc.stale {
				if err != nil || !got.Consumed {
					t.Fatalf("the consumption = %+v, %v, want it consumed", got, err)
				}
				return
			}
			var stale *HoldStaleError
			if !errors.As(err, &stale) || stale.Of != "the run" {
				t.Fatalf("the consumption = %+v, %v, want a HoldStaleError of the run", got, err)
			}
			if !slices.Contains(standingHolds(t, st), string(tc.token)) {
				t.Fatalf("the standing holds after the stale consumption = %q, want %s still held", standingHolds(t, st), tc.token)
			}
		})
	}
}
