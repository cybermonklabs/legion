package record

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type pauseQueued struct {
	name    string
	issue   string
	payload OutboxPayload
	held    bool
	claim   claim.Token
}

var pauseQueue = []pauseQueued{
	{name: "a start", issue: "LEGION-301", held: true, claim: "legion-legion-legion-301-implementer",
		payload: SuperviseRequest{Op: "start", Tree: "LEGION-301", Role: claim.RoleImplementer, Generation: 1, Task: "implement it"}},
	{name: "an architect's notice", issue: "LEGION-302", held: true,
		payload: Notice{Kind: "child-closed", Role: claim.RoleArchitect, Reason: "LEGION-320 is done"}},
	{name: "a hook's words", issue: "LEGION-304", held: true, claim: "legion-legion-legion-304-implementer",
		payload: HookPrompt{Hook: "back-to-implementing", Role: claim.RoleImplementer, From: phase.Reviewing, To: phase.Implementing, Count: 1, Prompt: "Read the thread."}},
	{name: "a role message", issue: "LEGION-305", held: true, claim: "legion-legion-legion-305-reviewer",
		payload: RoleMessage{Role: "legion-legion-legion-305-reviewer", Body: "Pull request #42: CI settled at c0de."}},
	{name: "an update ask", issue: "LEGION-306", held: true, claim: "legion-legion-legion-306-architect",
		payload: UpdateAsk{Role: claim.RoleArchitect, Round: "pod:9d3f0c7a", Pod: "9d3f0c7a", Text: "Push your work."}},
	{name: "a check's wake", issue: "LEGION-308", held: true, payload: CheckWakeDue{Look: 1, Reason: "the tester's own wake"}},
	{name: "a check's bound", issue: "LEGION-310", held: true, payload: CheckBound{}},
	{name: "a hook's words to a keyed agent", issue: "LEGION-314", held: true, claim: "legion-legion-legion-314-implementer",
		payload: HookPrompt{Hook: "back-to-implementing", Role: claim.RoleTester, Claim: "legion-legion-legion-314-implementer",
			From: phase.Reviewing, To: phase.Implementing, Count: 1, Prompt: "Read the thread."}},
	{name: "an update ask to a keyed agent", issue: "LEGION-315", held: true, claim: "legion-legion-legion-315-implementer",
		payload: UpdateAsk{Role: claim.RoleTester, Claim: "legion-legion-legion-315-implementer", Round: "pod:9d3f0c7a", Pod: "9d3f0c7a", Text: "Push your work."}},
	{name: "the review round cap's prompt", issue: "LEGION-316", held: true, claim: "legion-legion-legion-316-planner",
		payload: CapPrompt{Role: claim.RoleImplementer, Claim: "legion-legion-legion-316-planner", Body: "Agree on one list."}},
	{name: "a message for a released agent", issue: "LEGION-317", held: true, claim: "legion-legion-legion-317-implementer",
		payload: AgentMessage{Role: claim.RoleImplementer, Session: "ses_implementer", Text: "user:person@example.com sent you, in a Dispatch message on LEGION-317:\nThanks."}},
	{name: "the controller's notice", issue: "LEGION", payload: ControllerNotice{Kind: TickNotice}},
	{name: "a suspend", issue: "LEGION-311",
		payload: SuperviseRequest{Op: "end_session", Tree: "LEGION-311", Role: claim.RoleImplementer, Generation: 1, Reason: "parked"}},
	{name: "a pause's stop", issue: "LEGION-312",
		payload: SuperviseRequest{Op: "pause_stop", Tree: "LEGION-312", Role: claim.RoleTester, Generation: 1, Pause: 1}},
	{name: "another project's notice", issue: "INFRA-5",
		payload: Notice{Kind: "child-closed", Role: claim.RoleArchitect, Reason: "INFRA-6 is done"}},
	{name: "another project's start", issue: "INFRA-6",
		payload: SuperviseRequest{Op: "start", Tree: "INFRA-6", Role: claim.RoleImplementer, Generation: 1, Task: "implement it"}},
}

func TestAPausedProjectsHeldRowsAreNotClaimable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC)
	st := migratedStore(t)
	records := NewStore()

	ids := make([]int64, len(pauseQueue))
	inTx(t, st, func(tx pgx.Tx) {
		for i, queued := range pauseQueue {
			row, err := NewOutboxRow(queued.issue, queued.payload, now)
			must(t, err)
			ids[i], err = records.EnqueueID(ctx, tx, row)
			must(t, err)
		}
	})
	var running OutboxRow
	inTx(t, st, func(tx pgx.Tx) {
		const issue = "LEGION-318"
		row, err := NewOutboxRow(issue, SuperviseRequest{Op: "start", Tree: issue,
			Role: claim.RoleImplementer, Generation: 1, Task: "implement it"}, now)
		must(t, err)
		id, err := records.EnqueueID(ctx, tx, row)
		must(t, err)
		var claimed bool
		running, claimed, err = records.ClaimRow(ctx, tx, id, now, time.Minute)
		must(t, err)
		if !claimed {
			t.Fatalf("could not lease start %d before pausing", id)
		}
	})
	idsWhere := func(keep func(pauseQueued) bool) []int64 {
		var out []int64
		for i, queued := range pauseQueue {
			if keep(queued) {
				out = append(out, ids[i])
			}
		}
		return out
	}
	due := func(project string) []int64 {
		t.Helper()
		var out []int64
		inTx(t, st, func(tx pgx.Tx) {
			rows, err := records.DueRows(ctx, tx, project, "", nil, now)
			must(t, err)
			for _, row := range rows {
				out = append(out, row.ID)
			}
		})
		slices.Sort(out)
		return out
	}
	claimRow := func(id int64) bool {
		t.Helper()
		var ok bool
		inTx(t, st, func(tx pgx.Tx) {
			var err error
			_, ok, err = records.ClaimRow(ctx, tx, id, now, time.Minute)
			must(t, err)
		})
		return ok
	}

	pause, asked, err := st.Pause(ctx, store.PauseRequest{Project: "LEGION", By: store.PauseActor{Kind: store.PauseByOperator},
		Reason: "the model provider is down", At: now,
		StopRow: func(store.Pause, store.PauseStopClaim) (store.PauseRow, error) {
			return store.PauseRow{}, errors.New("this project has no claim to stop")
		}})
	must(t, err)
	if len(asked) != 0 {
		t.Fatalf("the pause asked to stop %+v, want nothing: the project has no claim", asked)
	}

	legionFree := idsWhere(func(q pauseQueued) bool { return !q.held && q.issue != "INFRA-5" && q.issue != "INFRA-6" })
	if got := due("LEGION"); !reflect.DeepEqual(got, legionFree) {
		t.Fatalf("DueRows of LEGION while it is paused = %v, want the rows the pause does not hold %v", got, legionFree)
	}
	infra := idsWhere(func(q pauseQueued) bool { return q.issue == "INFRA-5" || q.issue == "INFRA-6" })
	if got := due("INFRA"); !reflect.DeepEqual(got, infra) {
		t.Fatalf("DueRows of INFRA while LEGION is paused = %v, want every row of it %v", got, infra)
	}

	var heldRows []PauseHeldRow
	inTx(t, st, func(tx pgx.Tx) {
		heldRows, err = records.PauseHeldRows(ctx, tx, "LEGION", now)
		must(t, err)
	})
	var want []int64
	for i, queued := range pauseQueue {
		if !queued.held {
			continue
		}
		want = append(want, ids[i])
		found := false
		for _, row := range heldRows {
			if row.ID == ids[i] {
				found = true
				if row.Claim != queued.claim || row.Issue != queued.issue || row.WaitedSeconds != 0 {
					t.Errorf("the held row of %s = claim %q, issue %s, waited %ds; want claim %q, issue %s, waited 0s",
						queued.name, row.Claim, row.Issue, row.WaitedSeconds, queued.claim, queued.issue)
				}
			}
		}
		if !found {
			t.Errorf("PauseHeldRows does not list %s, which the pause holds", queued.name)
		}
	}
	if len(heldRows) != len(want) {
		t.Fatalf("PauseHeldRows lists %d rows, want the %d the pause holds", len(heldRows), len(want))
	}
	inTx(t, st, func(tx pgx.Tx) {
		other, err := records.PauseHeldRows(ctx, tx, "INFRA", now)
		must(t, err)
		if len(other) != 0 {
			t.Fatalf("PauseHeldRows of INFRA = %+v, want none: INFRA is not paused", other)
		}
	})

	for i, queued := range pauseQueue {
		ok := claimRow(ids[i])
		if ok == queued.held {
			t.Fatalf("ClaimRow of %s while LEGION is paused = %t, want %t", queued.name, ok, !queued.held)
		}
		if !queued.held {
			continue
		}
		var attempts int
		var lease string
		var leaseUntil *time.Time
		var nextAt time.Time
		if err := st.Pool().QueryRow(ctx, `select attempts, lease_token, lease_until, next_at from outbox where id = $1`, ids[i]).
			Scan(&attempts, &lease, &leaseUntil, &nextAt); err != nil {
			t.Fatalf("read %s: %v", queued.name, err)
		}
		if attempts != 0 || lease != "" || leaseUntil != nil || !nextAt.Equal(now) {
			t.Fatalf("%s after its refused claim = attempts %d, lease %q until %v, next %s; want the row as it was queued",
				queued.name, attempts, lease, leaseUntil, nextAt)
		}
	}
	t.Logf("while LEGION is paused, %d held rows are refused and %d rows are claimed", len(want), len(pauseQueue)-len(want))

	var released []PauseHeldRow
	resumed, err := st.Resume(ctx, store.ResumeRequest{Project: "LEGION", By: store.PauseActor{Kind: store.PauseByOperator}, At: now,
		MarkHeld: func(ctx context.Context, tx pgx.Tx, held store.Pause) error {
			var err error
			released, err = records.MarkPauseHeldRows(ctx, tx, "LEGION", held.ID, PauseRelease{Due: now, Released: now})
			return err
		}})
	must(t, err)
	if resumed.Pause.ID != pause.ID || len(released) != len(want) {
		t.Fatalf("the resume ended pause %d and read %d held rows, want pause %d and the %d held rows", resumed.Pause.ID, len(released), pause.ID, len(want))
	}
	var runningMarked bool
	if err := st.Pool().QueryRow(ctx, `select held_by_pause is not null or hold_released_at is not null
		from outbox where id = $1`, running.ID).Scan(&runningMarked); err != nil {
		t.Fatal(err)
	}
	if runningMarked {
		t.Fatalf("resume marked start %d, which was still leased", running.ID)
	}

	for i, queued := range pauseQueue {
		var marked int64
		if err := st.Pool().QueryRow(ctx, `select coalesce((select held_by_pause from outbox where id = $1), 0)`, ids[i]).Scan(&marked); err != nil {
			t.Fatalf("read the mark of %s: %v", queued.name, err)
		}
		if wantMark := map[bool]int64{true: pause.ID}[queued.held]; marked != wantMark {
			t.Errorf("%s after the resume is marked with pause %d, want %d", queued.name, marked, wantMark)
		}
	}

	if got := due("LEGION"); !reflect.DeepEqual(got, want) {
		t.Fatalf("DueRows of LEGION after the resume = %v, want every row the pause held %v", got, want)
	}
	for i, queued := range pauseQueue {
		if queued.held && !claimRow(ids[i]) {
			t.Fatalf("ClaimRow of %s after the resume claimed nothing, want it claimed", queued.name)
		}
	}
	inTx(t, st, func(tx pgx.Tx) {
		left, err := records.PauseHeldRows(ctx, tx, "LEGION", now)
		must(t, err)
		if len(left) != 0 {
			t.Fatalf("PauseHeldRows after the resume = %+v, want none", left)
		}
	})
}

func TestPauseHeldRowsNamesAKeyedClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC)
	st := migratedStore(t)
	records := NewStore()
	const (
		keyedAsk   = claim.Token("legion-legion-legion-401-implementer-2")
		keyedStart = claim.Token("legion-legion-legion-402-worker-a")
		ownAsk     = claim.Token("legion-legion-legion-403-implementer")
	)
	cases := []struct {
		name    string
		issue   string
		payload OutboxPayload
		want    claim.Token
	}{
		{name: "keyed update_ask", issue: "LEGION-401", want: keyedAsk,
			payload: UpdateAsk{Role: claim.RoleImplementer, Claim: keyedAsk, Round: "release:1", Pod: "uid-401", Text: "Push your work."}},
		{name: "keyed supervise start", issue: "LEGION-402", want: keyedStart,
			payload: ReleaseStoppedStart("LEGION-402", claim.RoleTester, keyedStart, 1)},
		{name: "unkeyed update_ask", issue: "LEGION-403", want: ownAsk,
			payload: UpdateAsk{Role: claim.RoleImplementer, Round: "pod:9d3f0c7a", Pod: "9d3f0c7a", Text: "Push your work."}},
	}
	ids := make([]int64, len(cases))
	inTx(t, st, func(tx pgx.Tx) {
		for i, tc := range cases {
			row, err := NewOutboxRow(tc.issue, tc.payload, now)
			must(t, err)
			ids[i], err = records.EnqueueID(ctx, tx, row)
			must(t, err)
		}
	})
	_, _, err := st.Pause(ctx, store.PauseRequest{Project: "LEGION", By: store.PauseActor{Kind: store.PauseByOperator},
		Reason: "outage", At: now,
		StopRow: func(store.Pause, store.PauseStopClaim) (store.PauseRow, error) {
			return store.PauseRow{}, errors.New("no claim to stop")
		}})
	must(t, err)

	check := func(label string, rows []PauseHeldRow) {
		t.Helper()
		byID := make(map[int64]claim.Token, len(rows))
		for _, row := range rows {
			byID[row.ID] = row.Claim
		}
		for i, tc := range cases {
			if got := byID[ids[i]]; got != tc.want {
				t.Errorf("%s for %s = %q, want %q", label, tc.name, got, tc.want)
			}
		}
	}

	var listed []PauseHeldRow
	inTx(t, st, func(tx pgx.Tx) {
		listed, err = records.PauseHeldRows(ctx, tx, "LEGION", now)
		must(t, err)
	})
	check("PauseHeldRows", listed)

	var marked []PauseHeldRow
	_, err = st.Resume(ctx, store.ResumeRequest{Project: "LEGION", By: store.PauseActor{Kind: store.PauseByOperator}, At: now,
		MarkHeld: func(ctx context.Context, tx pgx.Tx, held store.Pause) error {
			var err error
			marked, err = records.MarkPauseHeldRows(ctx, tx, "LEGION", held.ID, PauseRelease{Due: now, Released: now})
			return err
		}})
	must(t, err)
	check("MarkPauseHeldRows", marked)
}

// TestTheResumeFloorsTheOverdueAgeOfARowDueAfterIt covers a retry whose first failure predates
// the pause, so its next attempt can still be in the future while its failure contributes age.
func TestTheResumeFloorsTheOverdueAgeOfARowDueAfterIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	failed := time.Date(2026, 11, 15, 8, 45, 0, 0, time.UTC)
	paused := failed.Add(5 * time.Minute)
	released := paused.Add(10 * time.Minute)
	dueAgain := released.Add(5 * time.Second)
	read := released.Add(20 * time.Second)

	var id int64
	inTx(t, st, func(tx pgx.Tx) {
		row, err := NewOutboxRow("LEGION-301", SuperviseRequest{Op: "start", Tree: "LEGION-301",
			Role: claim.RoleImplementer, Generation: 1, Task: "implement it"}, failed)
		must(t, err)
		id, err = records.EnqueueID(ctx, tx, row)
		must(t, err)
		leased, claimed, err := records.ClaimRow(ctx, tx, id, failed, time.Minute)
		must(t, err)
		if !claimed {
			t.Fatalf("the start row %d was not claimed at its due time", id)
		}
		must(t, records.RetryOutbox(ctx, tx, id, leased.LeaseToken,
			OutboxRetry{NextAt: dueAgain, LastError: "effect failed", FailedAt: &failed}))
	})
	age := func(at time.Time) float64 {
		t.Helper()
		var seconds float64
		inTx(t, st, func(tx pgx.Tx) {
			var err error
			seconds, err = records.OldestOverdueLifecycle(ctx, tx, "LEGION", at)
			must(t, err)
		})
		return seconds
	}
	if got := age(paused); got != paused.Sub(failed).Seconds() {
		t.Fatalf("before the pause, the oldest overdue = %g seconds, want %g, since the first failure", got, paused.Sub(failed).Seconds())
	}

	pause, asked, err := st.Pause(ctx, store.PauseRequest{Project: "LEGION", By: store.PauseActor{Kind: store.PauseByOperator},
		Reason: "the model provider is down", At: paused,
		StopRow: func(store.Pause, store.PauseStopClaim) (store.PauseRow, error) {
			return store.PauseRow{}, errors.New("this project has no claim to stop")
		}})
	must(t, err)
	if len(asked) != 0 {
		t.Fatalf("the pause asked to stop %+v, want nothing: the project has no claim", asked)
	}
	if got := age(released); got != 0 {
		t.Fatalf("while the project is paused, the oldest overdue = %g seconds, want 0: a held row is not overdue", got)
	}

	var listed []PauseHeldRow
	resumed, err := st.Resume(ctx, store.ResumeRequest{Project: "LEGION", By: store.PauseActor{Kind: store.PauseByOperator}, At: released,
		MarkHeld: func(ctx context.Context, tx pgx.Tx, held store.Pause) error {
			var err error
			listed, err = records.MarkPauseHeldRows(ctx, tx, "LEGION", held.ID, PauseRelease{Due: released, Released: released})
			return err
		}})
	must(t, err)
	if resumed.Pause.ID != pause.ID {
		t.Fatalf("the resume ended pause %d, want pause %d", resumed.Pause.ID, pause.ID)
	}
	if len(listed) != 0 {
		t.Errorf("the resume listed %+v as released, want none: the row is not due until %s", listed, dueAgain)
	}
	if got, want := age(read), read.Sub(released).Seconds(); got != want {
		t.Errorf("%s after the release, the oldest overdue = %g seconds, want %g", read.Sub(released), got, want)
	}
	var marked int64
	var floor, firstFailure *time.Time
	var nextAt time.Time
	if err := st.Pool().QueryRow(ctx, `select coalesce(held_by_pause, 0), hold_released_at, failing_since, next_at
		from outbox where id = $1`, id).Scan(&marked, &floor, &firstFailure, &nextAt); err != nil {
		t.Fatal(err)
	}
	if marked != 0 || floor == nil || !floor.Equal(released) {
		t.Errorf("the future retry has pause wake marker %d and age floor %v, want no marker and floor %v", marked, floor, released)
	}
	if firstFailure == nil || !firstFailure.Equal(failed) || !nextAt.Equal(dueAgain) {
		t.Errorf("the retry after resume has first failure %v and next attempt %v, want %v and %v",
			firstFailure, nextAt, failed, dueAgain)
	}
}
