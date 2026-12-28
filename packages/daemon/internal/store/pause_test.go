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

var pausedAt = time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC)

func seedPauseClaims(t *testing.T, st *Store) {
	t.Helper()
	for _, c := range []supervise.Claim{
		{Token: "legion-legion-legion-208-implementer", Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
			Role: claim.RoleImplementer, Generation: 1, State: supervise.StateIdle},
		{Token: "legion-legion-legion-209-tester", Project: "legion", Tree: "LEGION-208", Issue: "LEGION-209",
			Role: claim.RoleTester, Generation: 2, State: supervise.StateWorking},
		{Token: "legion-legion-legion-208-architect", Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
			Role: claim.RoleArchitect, Generation: 1, State: supervise.StateQueued},
		{Token: "legion-legion-legion-210-reviewer", Project: "legion", Tree: "LEGION-208", Issue: "LEGION-210",
			Role: claim.RoleReviewer, Generation: 1, State: supervise.StateFailed},
		{Token: "legion-legion-legion-210-merger", Project: "legion", Tree: "LEGION-208", Issue: "LEGION-210",
			Role: claim.RoleMerger, Generation: 1, State: supervise.StateQueued},
		{Token: claim.ControllerToken("legion"), Project: "legion", Role: claim.RoleController, State: supervise.StateIdle},
		{Token: "legion-infra-infra-5-implementer", Project: "infra", Tree: "INFRA-5", Issue: "INFRA-5",
			Role: claim.RoleImplementer, Generation: 1, State: supervise.StateIdle},
	} {
		if _, err := st.PutClaim(context.Background(), c); err != nil {
			t.Fatalf("seed claim %s: %v", c.Token, err)
		}
	}
}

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

func pauseLegion(t *testing.T, st *Store, at time.Time) (Pause, []PauseStopClaim) {
	t.Helper()
	return pauseProject(t, st, "LEGION", at)
}

func pauseProject(t *testing.T, st *Store, project string, at time.Time) (Pause, []PauseStopClaim) {
	t.Helper()
	pause, stops, err := st.Pause(context.Background(), PauseRequest{Project: project, By: PauseActor{Kind: PauseByOperator},
		Reason: "the model provider is down", At: at, StopRow: pauseStopRow, Notice: pauseNoticeRow(record.ProjectPausedNotice)})
	if err != nil {
		t.Fatalf("pause %s: %v", project, err)
	}
	return pause, stops
}

func pauseCount(t *testing.T, st *Store, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := st.Pool().QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatalf("count %q: %v", sql, err)
	}
	return n
}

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

func TestAPauseStopsEveryLiveRoleAndRefusesASecond(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	seedPauseClaims(t, st)

	pause, stops := pauseLegion(t, st, pausedAt)
	if pause.ID == 0 || pause.Project != "LEGION" || !pause.Since.Equal(pausedAt) || pause.By.Kind != PauseByOperator || pause.Ended() {
		t.Fatalf("pause = %+v, want an open pause of LEGION by the operator at %s", pause, pausedAt)
	}
	want := []claim.Token{claim.ControllerToken("legion"), "legion-legion-legion-208-implementer", "legion-legion-legion-209-tester"}
	slices.Sort(want)
	if len(stops) != len(want) {
		t.Fatalf("the pause asked to stop %+v, want %v", stops, want)
	}
	for i, stop := range stops {
		if stop.Claim != want[i] {
			t.Fatalf("the pause asked to stop %+v, want %v in token order", stops, want)
		}
	}
	open := openPauseStops(t, st, pause.ID)
	if len(open) != len(want) || open[0].Claim != want[0] || open[1].Claim != want[1] || open[2].Claim != want[2] || !open[0].AskedAt.Equal(pausedAt) {
		t.Fatalf("open stops = %+v, want the three live claims asked at %s", open, pausedAt)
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
	if len(stopRows) != len(want) {
		t.Fatalf("supervise rows = %d, want one pause_stop row per live claim", len(stopRows))
	}
	for i, row := range stopRows {
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			t.Fatalf("decode the stop row of %s: %v", row.Issue, err)
		}
		request := payload.(record.SuperviseRequest)
		key := stops[i].Issue
		if project, _, _ := strings.Cut(key, "-"); project != "LEGION" {
			key = "LEGION"
		}
		if request.Op != "pause_stop" || request.Pause != pause.ID || row.Issue != key || request.Role != stops[i].Role {
			t.Fatalf("stop row %d = %s %+v, want the pause_stop of %s's %s for pause %d", i, row.Issue, request, key, stops[i].Role, pause.ID)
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
	if got := pauseCount(t, st, `select count(*) from project_pause_stops`); got != 3 {
		t.Fatalf("stops = %d after the refusal, want the first pause's three, the controller's among them", got)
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

func TestAnOperatorsPauseStopsTheControllerAndTheControllersOwnPauseDoesNot(t *testing.T) {
	t.Parallel()
	controller := claim.ControllerToken("legion")
	for _, tc := range []struct {
		name      string
		by        PauseActor
		stopsCtrl bool
	}{
		{name: "an operator's pause", by: PauseActor{Kind: PauseByOperator}, stopsCtrl: true},
		{name: "the controller's own pause", by: PauseActor{Kind: PauseByController, Session: "session-1"}, stopsCtrl: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			seedPauseClaims(t, st)
			pause, stops, err := st.Pause(context.Background(), PauseRequest{Project: "LEGION", By: tc.by,
				Reason: "the model provider is down", At: pausedAt, StopRow: pauseStopRow})
			if err != nil {
				t.Fatalf("pause LEGION as %s: %v", tc.by.Kind, err)
			}
			if got := pause.HoldsController(); got != tc.stopsCtrl {
				t.Fatalf("the pause by %s holds the controller = %t, want %t", tc.by.Kind, got, tc.stopsCtrl)
			}
			asked := slices.ContainsFunc(stops, func(stop PauseStopClaim) bool { return stop.Claim == controller })
			open := slices.ContainsFunc(openPauseStops(t, st, pause.ID), func(stop PauseStop) bool { return stop.Claim == controller })
			if asked != tc.stopsCtrl || open != tc.stopsCtrl {
				t.Fatalf("the pause by %s asked the controller to stop = %t with an open stop = %t, want %t", tc.by.Kind, asked, open, tc.stopsCtrl)
			}
			if len(stops) != 2+map[bool]int{true: 1}[tc.stopsCtrl] {
				t.Fatalf("the pause by %s asked %d claims to stop (%+v), want the implementer and the tester, and the controller only for an operator", tc.by.Kind, len(stops), stops)
			}
		})
	}
}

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
	if _, err := st.Pool().Exec(ctx, `update outbox set lease_token = 'lane', lease_until = $2
		where kind = 'supervise' and issue = $1`, tester.Issue, pausedAt.Add(time.Hour)); err != nil {
		t.Fatalf("lease the tester's stop row: %v", err)
	}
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
	if resumed.DeletedStopRows != 2 {
		t.Fatalf("deleted stop rows = %d, want the implementer's and the controller's, which had not run", resumed.DeletedStopRows)
	}
	if got := pauseCount(t, st, `select count(*) from outbox where kind = 'supervise' and payload->>'op' = 'pause_stop' and issue = $1`, tester.Issue); got != 1 {
		t.Fatalf("the tester's running stop row: %d left, want it kept to run to its end", got)
	}
	if got := pauseCount(t, st, `select count(*) from outbox where kind = 'supervise' and issue = $1`, implementer.Issue); got != 0 {
		t.Fatalf("the implementer's unrun stop row: %d left, want it deleted", got)
	}
	if len(resumed.Cancelled) != 3 || resumed.Cancelled[0].End != PauseStopCancelled || !resumed.Cancelled[0].EndedAt.Equal(resumedAt) {
		t.Fatalf("cancelled stops = %+v, want the three open stops cancelled at %s, the controller's among them", resumed.Cancelled, resumedAt)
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
}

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

func TestAPausesOwedLaunchOfAClaimAStopFencesIsNotOwed(t *testing.T) {
	t.Parallel()
	const token = claim.Token("legion-legion-legion-208-architect")
	for _, tc := range []struct {
		name          string
		last, stopped int64
		owed          int
	}{
		{name: "a stop with no later start fences the claim", stopped: 40},
		{name: "a start at the stop's own row", last: 40, stopped: 40},
		{name: "control: a start after the stop", last: 41, stopped: 40, owed: 1},
		{name: "control: no stop", owed: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			st := migratedStore(t)
			seedPauseClaims(t, st)
			pause, _ := pauseLegion(t, st, pausedAt)
			if _, err := st.Pool().Exec(ctx, `update claims set last_start_row = $2, stopped_start_row = $3 where token = $1`,
				string(token), tc.last, tc.stopped); err != nil {
				t.Fatal(err)
			}
			if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				return OwePauseLaunchTx(ctx, tx, pause, PauseStopClaim{Claim: token, Tree: "LEGION-208", Issue: "LEGION-208",
					Role: claim.RoleArchitect, Generation: 1}, pausedAt.Add(time.Minute))
			}); err != nil {
				t.Fatal(err)
			}

			var owed []PauseLaunch
			if err := TransactWith(ctx, st.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				owed, err = pauseLaunchesTx(ctx, tx, pause.ID)
				return err
			}); err != nil {
				t.Fatal(err)
			}

			got := 0
			for _, launch := range owed {
				if launch.Claim == token {
					got++
				}
			}
			if got != tc.owed {
				t.Fatalf("pause %d owes %s %d launches with last start %d and stop %d, want %d", pause.ID, token, got, tc.last, tc.stopped, tc.owed)
			}
		})
	}
}
