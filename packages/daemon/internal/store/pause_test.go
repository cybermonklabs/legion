package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// pausedAt is the moment the pause tests begin their pause.
var pausedAt = time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC)

// seedPauseClaims is project legion as a pause finds it: an idle implementer of LEGION-208 and a
// working tester of LEGION-209, which the pause stops; the architect of LEGION-208 an idle release
// left released, a failed reviewer and a retired merger, which run nothing to stop; the project's
// controller, which the pause never stops; and an idle implementer of another project on the same
// database, which is no claim of this one.
func seedPauseClaims(t *testing.T, st *Store) {
	t.Helper()
	for _, c := range []supervise.Claim{
		{Token: "legion-legion-legion-208-implementer", Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
			Role: claim.RoleImplementer, Generation: 1, State: supervise.StateIdle},
		{Token: "legion-legion-legion-209-tester", Project: "legion", Tree: "LEGION-208", Issue: "LEGION-209",
			Role: claim.RoleTester, Generation: 2, State: supervise.StateWorking},
		{Token: "legion-legion-legion-208-architect", Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
			Role: claim.RoleArchitect, Generation: 1, State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByDaemon},
		{Token: "legion-legion-legion-210-reviewer", Project: "legion", Tree: "LEGION-208", Issue: "LEGION-210",
			Role: claim.RoleReviewer, Generation: 1, State: supervise.StateFailed},
		{Token: "legion-legion-legion-210-merger", Project: "legion", Tree: "LEGION-208", Issue: "LEGION-210",
			Role: claim.RoleMerger, Generation: 1, State: supervise.StateRetired},
		{Token: claim.ControllerToken("legion"), Project: "legion", Role: claim.RoleController, State: supervise.StateIdle},
		{Token: "legion-infra-infra-5-implementer", Project: "infra", Tree: "INFRA-5", Issue: "INFRA-5",
			Role: claim.RoleImplementer, Generation: 1, State: supervise.StateIdle},
	} {
		if err := st.PutClaim(context.Background(), c); err != nil {
			t.Fatalf("seed claim %s: %v", c.Token, err)
		}
	}
}

// pauseStopRow is the pause service's stop row, keyed as the daemon's pause.StopRow and
// pause.StopKey do (which this package's tests cannot import): by the claim's issue, or by the
// pause's project naming the claim's issue for a claim of another project's issue. It names no
// claim, where the daemon's StopRow names one for a claim that is not its role's own
// (record.SuperviseClaimNamed).
func pauseStopRow(pause Pause, stop PauseStopClaim) (PauseRow, error) {
	request := record.SuperviseRequest{Op: "pause_stop", Tree: stop.Tree, Role: stop.Role,
		Generation: stop.Generation, Pause: pause.ID}
	key := stop.Issue
	if project, _, _ := strings.Cut(stop.Issue, "-"); project != pause.Project {
		key, request.Issue = pause.Project, stop.Issue
	}
	row, err := record.NewOutboxRow(key, request, pause.Since)
	if err != nil {
		return PauseRow{}, err
	}
	return PauseRow{Issue: row.Issue, Kind: string(row.Kind), Payload: row.Payload}, nil
}

// pauseNoticeRow is the controller's notice of a pause or a resume, encoded as the daemon encodes it.
func pauseNoticeRow(kind record.NoticeKind) func(Pause) (PauseRow, error) {
	return func(p Pause) (PauseRow, error) {
		account := &record.ProjectPause{ID: p.ID, By: record.PauseActor{Kind: string(p.By.Kind), Session: p.By.Session}, At: p.Since, Reason: p.Reason}
		if kind == record.ProjectResumedNotice {
			account = &record.ProjectPause{ID: p.ID, By: record.PauseActor{Kind: string(p.EndedBy.Kind), Session: p.EndedBy.Session}, At: p.EndedAt}
		}
		row, err := record.NewOutboxRow(p.Project, record.ControllerNotice{Kind: kind, Pause: account}, p.Since)
		if err != nil {
			return PauseRow{}, err
		}
		return PauseRow{Issue: row.Issue, Kind: string(row.Kind), Payload: row.Payload}, nil
	}
}

// pauseLegion pauses project LEGION as the operator, through the store's own transaction.
func pauseLegion(t *testing.T, st *Store, at time.Time) (Pause, []PauseStopClaim) {
	t.Helper()
	return pauseProject(t, st, "LEGION", at)
}

// pauseProject pauses project, a Dispatch key, as the operator, through the store's own
// transaction.
func pauseProject(t *testing.T, st *Store, project string, at time.Time) (Pause, []PauseStopClaim) {
	t.Helper()
	pause, stops, err := st.Pause(context.Background(), PauseRequest{Project: project, By: PauseActor{Kind: PauseByOperator},
		Reason: "the model provider is down", At: at, StopRow: pauseStopRow, Notice: pauseNoticeRow(record.ProjectPausedNotice)})
	if err != nil {
		t.Fatalf("pause %s: %v", project, err)
	}
	return pause, stops
}

// pauseCount is the one number sql counts.
func pauseCount(t *testing.T, st *Store, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := st.Pool().QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatalf("count %q: %v", sql, err)
	}
	return n
}

// openPauseStops is pause's open stops, read in a transaction of its own (OpenPauseStopsTx).
func openPauseStops(t *testing.T, st *Store, pause int64) []PauseStop {
	t.Helper()
	var open []PauseStop
	if err := Transact(context.Background(), st.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		open, err = OpenPauseStopsTx(context.Background(), tx, pause)
		return err
	}); err != nil {
		t.Fatalf("read the open stops of pause %d: %v", pause, err)
	}
	return open
}

// The pause's transaction writes one stop row and one pause_stop outbox row for each live claim
// of the project, and for none of the rest: not a claim already released, failed or retired, not
// the controller's, and not another project's on the same database. The operator's pause queues
// the controller's notice under the project's key. A second pause is refused with the pause that
// stands and writes nothing.
func TestAPauseStopsEveryLiveRoleButTheControllerAndRefusesASecond(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	seedPauseClaims(t, st)

	pause, stops := pauseLegion(t, st, pausedAt)
	if pause.ID == 0 || pause.Project != "LEGION" || !pause.Since.Equal(pausedAt) || pause.By.Kind != PauseByOperator || pause.Ended() {
		t.Fatalf("pause = %+v, want an open pause of LEGION by the operator at %s", pause, pausedAt)
	}
	want := []claim.Token{"legion-legion-legion-208-implementer", "legion-legion-legion-209-tester"}
	if len(stops) != len(want) {
		t.Fatalf("the pause asked to stop %+v, want %v", stops, want)
	}
	for i, stop := range stops {
		if stop.Claim != want[i] {
			t.Fatalf("the pause asked to stop %+v, want %v in token order", stops, want)
		}
	}
	open := openPauseStops(t, st, pause.ID)
	if len(open) != 2 || open[0].Claim != want[0] || open[1].Claim != want[1] || !open[0].AskedAt.Equal(pausedAt) {
		t.Fatalf("open stops = %+v, want the two live claims asked at %s", open, pausedAt)
	}

	rows, err := st.Pool().Query(ctx, `select issue, payload from outbox where kind = 'supervise' order by id`)
	if err != nil {
		t.Fatalf("read the stop rows: %v", err)
	}
	var stopRows []record.OutboxRow
	for rows.Next() {
		var row record.OutboxRow
		if err := rows.Scan(&row.Issue, &row.Payload); err != nil {
			t.Fatal(err)
		}
		row.Kind = record.OutboxKindSupervise
		stopRows = append(stopRows, row)
	}
	rows.Close()
	if len(stopRows) != 2 {
		t.Fatalf("supervise rows = %d, want one pause_stop row per live claim", len(stopRows))
	}
	for i, row := range stopRows {
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			t.Fatalf("decode the stop row of %s: %v", row.Issue, err)
		}
		request := payload.(record.SuperviseRequest)
		if request.Op != "pause_stop" || request.Pause != pause.ID || row.Issue != stops[i].Issue || request.Role != stops[i].Role {
			t.Fatalf("stop row %d = %s %+v, want the pause_stop of %s's %s for pause %d", i, row.Issue, request, stops[i].Issue, stops[i].Role, pause.ID)
		}
	}
	if got := pauseCount(t, st, `select count(*) from outbox where kind = 'controller_notice' and issue = 'LEGION'
		and payload->>'kind' = 'project-paused' and (payload->'pause'->>'id')::bigint = $1`, pause.ID); got != 1 {
		t.Fatalf("project-paused notices = %d, want the operator's pause to tell the controller once", got)
	}
	if got := pauseCount(t, st, `select count(*) from outbox where issue like 'INFRA-%'`); got != 0 {
		t.Fatalf("rows of another project = %d, want none: its claims are not this project's", got)
	}

	_, _, err = st.Pause(ctx, PauseRequest{Project: "LEGION", By: PauseActor{Kind: PauseByController, Session: "session-1"},
		Reason: "again", At: pausedAt.Add(time.Minute), StopRow: pauseStopRow})
	var standing *AlreadyPausedError
	if !errors.As(err, &standing) || standing.Standing.ID != pause.ID {
		t.Fatalf("a second pause = %v, want an AlreadyPausedError naming pause %d", err, pause.ID)
	}
	t.Logf("a second pause is refused: %v", err)
	if got := pauseCount(t, st, `select count(*) from project_pauses`); got != 1 {
		t.Fatalf("pauses = %d after the refusal, want the one that stands", got)
	}
	if got := pauseCount(t, st, `select count(*) from project_pause_stops`); got != 2 {
		t.Fatalf("stops = %d after the refusal, want the first pause's two", got)
	}

	read, found, err := st.OpenPause(ctx, "LEGION")
	if err != nil || !found || read.ID != pause.ID || read.Reason != pause.Reason {
		t.Fatalf("OpenPause = %+v, %t, %v; want pause %d", read, found, err, pause.ID)
	}
	if _, found, err := st.LastEndedPause(ctx, "LEGION"); err != nil || found {
		t.Fatalf("LastEndedPause while the pause stands = %t, %v; want none", found, err)
	}
	if _, found, err := st.OpenPause(ctx, "INFRA"); err != nil || found {
		t.Fatalf("OpenPause of another project = %t, %v; want none", found, err)
	}
}

// The resume ends the pause with who ended it, deletes the pause_stop rows no lane is running,
// cancels the stops still open, hands the rows the pause held to its reader before the pause
// ends, and tells the controller. A resume of a project that is not paused is refused. A stop that
// ends after the resume is still recorded as stopped.
func TestAResumeEndsThePauseAndWhatItStillWaitedOn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	seedPauseClaims(t, st)
	records := record.NewStore()
	operator := PauseActor{Kind: PauseByOperator}

	_, err := st.Resume(ctx, ResumeRequest{Project: "LEGION", By: operator, At: pausedAt})
	var notPaused *NotPausedError
	if !errors.As(err, &notPaused) {
		t.Fatalf("resuming a running project = %v, want a NotPausedError", err)
	}
	t.Logf("a resume of a running project is refused: %v", err)

	pause, stops := pauseLegion(t, st, pausedAt)
	implementer, tester := stops[0], stops[1]
	// The tester's stop row is running when the resume commits; the implementer's has not run.
	if _, err := st.Pool().Exec(ctx, `update outbox set lease_token = 'lane', lease_until = $2
		where kind = 'supervise' and issue = $1`, tester.Issue, pausedAt.Add(time.Hour)); err != nil {
		t.Fatalf("lease the tester's stop row: %v", err)
	}
	// A notice for the architect is held by the pause; a controller notice is not.
	held, err := record.NewOutboxRow("LEGION-208", record.Notice{Kind: "child-closed", Role: claim.RoleArchitect, Reason: "LEGION-210 is done"}, pausedAt)
	if err != nil {
		t.Fatal(err)
	}
	tick, err := record.NewOutboxRow("LEGION", record.ControllerNotice{Kind: record.TickNotice}, pausedAt)
	if err != nil {
		t.Fatal(err)
	}
	inTx(t, st, func(tx pgx.Tx) error {
		if err := records.Enqueue(ctx, tx, held); err != nil {
			return err
		}
		return records.Enqueue(ctx, tx, tick)
	})

	resumedAt := pausedAt.Add(30 * time.Minute)

	var heldRows []record.PauseHeldRow
	resumed, err := st.Resume(ctx, ResumeRequest{Project: "LEGION", By: operator, At: resumedAt,
		MarkHeld: func(ctx context.Context, tx pgx.Tx, held Pause) error {
			var err error
			heldRows, err = records.MarkPauseHeldRows(ctx, tx, "LEGION", held.ID, resumedAt)
			return err
		},
		Notice: pauseNoticeRow(record.ProjectResumedNotice)})
	if err != nil {
		t.Fatalf("resume LEGION: %v", err)
	}
	if resumed.Pause.ID != pause.ID || !resumed.Pause.EndedAt.Equal(resumedAt) || resumed.Pause.EndedBy != operator {
		t.Fatalf("resumed pause = %+v, want pause %d ended at %s by the operator", resumed.Pause, pause.ID, resumedAt)
	}
	if resumed.DeletedStopRows != 1 {
		t.Fatalf("deleted stop rows = %d, want the implementer's, which had not run", resumed.DeletedStopRows)
	}
	if got := pauseCount(t, st, `select count(*) from outbox where kind = 'supervise' and payload->>'op' = 'pause_stop' and issue = $1`, tester.Issue); got != 1 {
		t.Fatalf("the tester's running stop row: %d left, want it kept to run to its end", got)
	}
	if got := pauseCount(t, st, `select count(*) from outbox where kind = 'supervise' and issue = $1`, implementer.Issue); got != 0 {
		t.Fatalf("the implementer's unrun stop row: %d left, want it deleted", got)
	}
	if len(resumed.Cancelled) != 2 || resumed.Cancelled[0].End != PauseStopCancelled || !resumed.Cancelled[0].EndedAt.Equal(resumedAt) {
		t.Fatalf("cancelled stops = %+v, want both open stops cancelled at %s", resumed.Cancelled, resumedAt)
	}
	if open := openPauseStops(t, st, pause.ID); len(open) != 0 {
		t.Fatalf("open stops after the resume = %+v; want none", open)
	}
	if len(heldRows) != 1 || heldRows[0].ID == 0 || heldRows[0].Kind != record.OutboxKindNotice || heldRows[0].Issue != "LEGION-208" ||
		heldRows[0].WaitedSeconds != int64(resumedAt.Sub(pausedAt).Seconds()) || heldRows[0].HeldByPause != pause.ID {
		t.Fatalf("held rows marked in the resume = %+v, want the architect's notice alone, held 1800s and marked with pause %d", heldRows, pause.ID)
	}
	if got := pauseCount(t, st, `select count(*) from outbox where kind = 'controller_notice' and issue = 'LEGION'
		and payload->>'kind' = 'project-resumed' and (payload->'pause'->>'id')::bigint = $1`, pause.ID); got != 1 {
		t.Fatalf("project-resumed notices = %d, want the operator's resume to tell the controller once", got)
	}

	if _, err := st.Resume(ctx, ResumeRequest{Project: "LEGION", By: operator, At: resumedAt}); !errors.As(err, &notPaused) {
		t.Fatalf("a second resume = %v, want a NotPausedError", err)
	}
	if _, found, err := st.OpenPause(ctx, "LEGION"); err != nil || found {
		t.Fatalf("OpenPause after the resume = %t, %v; want none", found, err)
	}
	last, found, err := st.LastEndedPause(ctx, "LEGION")
	if err != nil || !found || last.ID != pause.ID || !last.EndedAt.Equal(resumedAt) {
		t.Fatalf("LastEndedPause = %+v, %t, %v; want pause %d", last, found, err, pause.ID)
	}

	// The tester's stop ends after the resume: its stop row, which the resume cancelled, ends
	// stopped, with the launch it was owed.
	if err := Transact(ctx, st.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := RecordPauseStoppedTx(ctx, tx, pause, tester, resumedAt.Add(time.Minute), true)
		return err
	}); err != nil {
		t.Fatalf("record the tester's late stop: %v", err)
	}
	var end string
	var owed bool
	if err := st.Pool().QueryRow(ctx, `select ended_as, launch_owed from project_pause_stops where pause_id = $1 and claim = $2`,
		pause.ID, string(tester.Claim)).Scan(&end, &owed); err != nil {
		t.Fatalf("read the tester's stop: %v", err)
	}
	if end != string(PauseStopStopped) || !owed {
		t.Fatalf("the tester's stop ended %s, owed %t; want stopped with its launch owed", end, owed)
	}
}

// The resume starts each claim its pause stopped, and the store names them: a claim whose stop of
// the pause, or a stop that ended while the pause stood, is `stopped` and that still stands
// suspended by the daemon, where its issue stands in the workflow, or where the daemon records no
// issue of it (an operator's spawn) and its stop was owed a launch; a spawn of another project's
// issue, whose stop the pause records under its own project, among them, and so is such a spawn
// whose issue another project's daemon records on the same database: that record is of another
// project, so it is no record of this one's. Not a spawn whose stop was owed nothing, not a claim
// that runs again or that the operator has suspended since, not a claim of an issue moved to
// backlog, and not a stop of an earlier pause that ended before this one began.
func TestTheResumeStartsTheClaimsItsPauseStopped(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	operator := PauseActor{Kind: PauseByOperator}
	if _, err := st.Pool().Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-208', 'LEGION-208', 'LEGION', 'root', 'implementing', 1, 'in_progress', 'A', 1),
			('LEGION-90', 'LEGION-90', 'LEGION', 'parked', 'implementing', 1, 'backlog', 'A', 1),
			('OTHER-6', 'OTHER-6', 'OTHER', 'root', 'planning', 1, 'in_progress', 'A', 1)`); err != nil {
		t.Fatalf("record LEGION-208, the backlogged LEGION-90 and OTHER's OTHER-6: %v", err)
	}
	stopOf := func(issue string, state supervise.ClaimState, by supervise.SuspendSource) PauseStopClaim {
		t.Helper()
		token, err := claim.NewToken("legion", issue, claim.RoleArchitect)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.PutClaim(ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue, Issue: issue, Role: claim.RoleArchitect,
			Generation: 1, State: state, SuspendedBy: by}); err != nil {
			t.Fatalf("seed the claim of %s: %v", issue, err)
		}
		return PauseStopClaim{Claim: token, Tree: issue, Issue: issue, Role: claim.RoleArchitect, Generation: 1}
	}
	suspended, daemon := supervise.StateSuspended, supervise.SuspendedByDaemon
	stopped := func(pause Pause, stop PauseStopClaim, at time.Time, owed bool) {
		t.Helper()
		if err := Transact(ctx, st.pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := RecordPauseStoppedTx(ctx, tx, pause, stop, at, owed)
			return err
		}); err != nil {
			t.Fatalf("record the stop of %s: %v", stop.Claim, err)
		}
	}

	earlier, _ := pauseLegion(t, st, pausedAt.Add(-2*time.Hour))
	stopped(earlier, stopOf("LEGION-81", suspended, daemon), pausedAt.Add(-90*time.Minute), true)
	if _, err := st.Resume(ctx, ResumeRequest{Project: "LEGION", By: operator, At: pausedAt.Add(-time.Hour)}); err != nil {
		t.Fatalf("resume the earlier pause: %v", err)
	}
	pause, _ := pauseLegion(t, st, pausedAt)
	spawn := stopOf("LEGION-77", suspended, daemon)
	stopped(pause, spawn, pausedAt.Add(time.Minute), true)
	stopped(pause, stopOf("LEGION-78", suspended, daemon), pausedAt.Add(time.Minute), false)
	inWorkflow := stopOf("LEGION-208", suspended, daemon)
	stopped(pause, inWorkflow, pausedAt.Add(time.Minute), true)
	stopped(pause, stopOf("LEGION-79", supervise.StateIdle, ""), pausedAt.Add(time.Minute), true)
	stopped(pause, stopOf("LEGION-90", suspended, daemon), pausedAt.Add(time.Minute), true)
	stopped(pause, stopOf("LEGION-80", suspended, supervise.SuspendedByOperator), pausedAt.Add(time.Minute), true)
	// A spawn of another project's issue, stopped under this project's pause, and one whose issue
	// the OTHER project's daemon records.
	foreign := stopOf("OTHER-5", suspended, daemon)
	stopped(pause, foreign, pausedAt.Add(time.Minute), true)
	recordedForeign := stopOf("OTHER-6", suspended, daemon)
	stopped(pause, recordedForeign, pausedAt.Add(time.Minute), true)
	late := stopOf("LEGION-82", suspended, daemon)
	stopped(earlier, late, pausedAt.Add(10*time.Minute), true)
	ended, err := st.Resume(ctx, ResumeRequest{Project: "LEGION", By: operator, At: pausedAt.Add(time.Hour)})
	if err != nil {
		t.Fatalf("resume LEGION: %v", err)
	}

	resumed, err := st.PauseStoppedClaims(ctx, ended.Pause, []string{"backlog", "done", "canceled"})
	if err != nil {
		t.Fatalf("read the claims the pause stopped: %v", err)
	}
	if want := []claim.Token{inWorkflow.Claim, spawn.Claim, late.Claim, foreign.Claim, recordedForeign.Claim}; !slices.Equal(resumed, want) {
		t.Fatalf("the claims pause %d stopped that its resume starts = %v, want %v", ended.Pause.ID, resumed, want)
	}
}

// The last pause is the newest a resume ended (LastEndedPause), and the state's one read answers
// the open pause while one stands and that newest ended pause otherwise (OpenOrLastPauseTx). Two
// pauses end here before a third begins, so a read of the oldest ended pause names the first.
//
// The negative control is either read taking the ended pauses oldest first: each answers the first
// pause where the second is the newest.
func TestTheLastPauseIsTheNewestTheResumeEnded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	operator := PauseActor{Kind: PauseByOperator}
	resume := func(at time.Time) {
		t.Helper()
		if _, err := st.Resume(ctx, ResumeRequest{Project: "LEGION", By: operator, At: at}); err != nil {
			t.Fatalf("resume at %s: %v", at, err)
		}
	}
	openOrLast := func() Pause {
		t.Helper()
		var got Pause
		inTx(t, st, func(tx pgx.Tx) error {
			p, found, err := OpenOrLastPauseTx(ctx, tx, "LEGION")
			if err == nil && !found {
				err = errors.New("no pause found")
			}
			got = p
			return err
		})
		return got
	}

	first, _ := pauseLegion(t, st, pausedAt)
	resume(pausedAt.Add(time.Hour))
	second, _ := pauseLegion(t, st, pausedAt.Add(2*time.Hour))
	resume(pausedAt.Add(3 * time.Hour))
	if last, found, err := st.LastEndedPause(ctx, "LEGION"); err != nil || !found || last.ID != second.ID {
		t.Fatalf("LastEndedPause after two resumes = %d, %t, %v; want the second pause %d (the first is %d)", last.ID, found, err, second.ID, first.ID)
	}
	if got := openOrLast(); got.ID != second.ID || got.EndedAt.IsZero() {
		t.Fatalf("OpenOrLastPauseTx after two resumes = pause %d ended %s; want the second pause %d, ended (the first is %d)",
			got.ID, got.EndedAt, second.ID, first.ID)
	}
	third, _ := pauseLegion(t, st, pausedAt.Add(4*time.Hour))
	if got := openOrLast(); got.ID != third.ID || !got.EndedAt.IsZero() {
		t.Fatalf("OpenOrLastPauseTx while the third pause stands = pause %d ended %s; want the open pause %d", got.ID, got.EndedAt, third.ID)
	}
}

// A pause's own stop of a role is recorded on the role's newest stop row of that pause
// (RecordPauseStoppedTx): a stop the role's takeover ended stays as it ended, the stop the gate
// records after it is a row of its own, and a later stop the pause's suspension makes of the role
// only adds the launch it owes to that newest row, since the role is already stopped.
//
// The negative control is RecordPauseStoppedTx reading the pause's stops of the role oldest
// first: the third record finds the taken-over row, writes a third row and answers that it
// recorded a stop, where the role's newest row already says it stopped.
func TestAPausesStopOfARoleIsRecordedOnItsNewestStopRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	seedPauseClaims(t, st)
	pause, stops := pauseLegion(t, st, pausedAt)
	var implementer PauseStopClaim
	for _, stop := range stops {
		if stop.Claim == "legion-legion-legion-208-implementer" {
			implementer = stop
		}
	}
	if implementer.Claim == "" {
		t.Fatalf("the pause asked no stop of the implementer of LEGION-208: %+v", stops)
	}
	if ended, err := st.EndPauseStop(ctx, pause.ID, implementer.Claim, PauseStopTakenOver, pausedAt.Add(time.Minute)); err != nil || !ended {
		t.Fatalf("end the implementer's stop as taken over = %t, %v; want it ended", ended, err)
	}
	recordStop := func(at time.Time, launchOwed bool) bool {
		t.Helper()
		var recorded bool
		inTx(t, st, func(tx pgx.Tx) error {
			var err error
			recorded, err = RecordPauseStoppedTx(ctx, tx, pause, implementer, at, launchOwed)
			return err
		})
		return recorded
	}
	if !recordStop(pausedAt.Add(2*time.Minute), false) {
		t.Fatalf("the stop after the takeover answered that the role was already stopped; want a stop of its own recorded")
	}
	if recordStop(pausedAt.Add(3*time.Minute), true) {
		t.Fatalf("the second stop answered that it recorded a stop; want the role's newest row, which already ended stopped, to stand")
	}
	rows := pauseCount(t, st, `select count(*) from project_pause_stops where pause_id = $1 and claim = $2`, pause.ID, string(implementer.Claim))
	owed := pauseCount(t, st, `select count(*) from project_pause_stops where pause_id = $1 and claim = $2
		and ended_as = 'stopped' and launch_owed and ended_at = $3`, pause.ID, string(implementer.Claim), pausedAt.Add(2*time.Minute))
	if rows != 2 || owed != 1 {
		t.Fatalf("the pause's stop rows of the implementer = %d, with %d stopped at the second record owing a launch; want 2 rows, the newest owing the launch", rows, owed)
	}
}
