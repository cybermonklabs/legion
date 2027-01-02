package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func (s *Store) AskPauseStops(ctx context.Context, pause int64, claims []PauseStopClaim, at time.Time,
	stopRow func(Pause, PauseStopClaim) (PauseRow, error)) ([]PauseStopClaim, error) {
	var asked []PauseStopClaim
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		held, err := LockPauseTx(ctx, tx, pause)
		if err != nil {
			return err
		}
		asked, err = askPauseStopsTx(ctx, tx, held, claims, at, stopRow)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("ask pause %d's stops: %w", pause, err)
	}
	return asked, nil
}

func (s *Store) AskLivePauseStops(ctx context.Context, pause int64, at time.Time,
	stopRow func(Pause, PauseStopClaim) (PauseRow, error)) ([]PauseStopClaim, error) {
	var asked []PauseStopClaim
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		held, err := LockPauseTx(ctx, tx, pause)
		if err != nil {
			return err
		}
		token, err := claim.ProjectToken(held.Project)
		if err != nil {
			return err
		}
		live, err := liveClaimsOf(ctx, tx, token, held.HoldsController())
		if err != nil {
			return err
		}
		asked, err = askPauseStopsTx(ctx, tx, held, live, at, stopRow)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("ask pause %d's stops of the live claims: %w", pause, err)
	}
	return asked, nil
}

func askPauseStopsTx(ctx context.Context, tx pgx.Tx, held Pause, claims []PauseStopClaim, at time.Time,
	stopRow func(Pause, PauseStopClaim) (PauseRow, error)) ([]PauseStopClaim, error) {
	if held.Ended() {
		return nil, nil
	}
	var asked []PauseStopClaim
	for _, stop := range claims {
		var stopped bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from project_pause_stops where pause_id = $1 and claim = $2)`,
			held.ID, string(stop.Claim)).Scan(&stopped); err != nil {
			return nil, fmt.Errorf("read pause %d's stop of %s: %w", held.ID, stop.Claim, err)
		}
		if stopped {
			continue
		}
		opened, err := OpenPauseStopTx(ctx, tx, held, stop, at)
		if err != nil {
			return nil, err
		}
		if !opened {
			continue
		}
		if err := queuePauseStopRow(ctx, tx, held, stop, stopRow, at); err != nil {
			return nil, err
		}
		asked = append(asked, stop)
	}
	return asked, nil
}

func stopsAsked(stops []PauseStopClaim) []claim.Token {
	tokens := make([]claim.Token, len(stops))
	for i, stop := range stops {
		tokens[i] = stop.Claim
	}
	return tokens
}

func TestThePausesCatchUpAsksOnlyTheStopsItHasNotAsked(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	seedPauseClaims(t, st)
	pause, _ := pauseLegion(t, st, pausedAt)
	implementer := PauseStopClaim{Claim: "legion-legion-legion-208-implementer", Tree: "LEGION-208", Issue: "LEGION-208",
		Role: claim.RoleImplementer, Generation: 1}
	missed := PauseStopClaim{Claim: "legion-legion-legion-211-reviewer", Tree: "LEGION-208", Issue: "LEGION-211",
		Role: claim.RoleReviewer, Generation: 1}

	asked, err := st.AskPauseStops(ctx, pause.ID, []PauseStopClaim{implementer, missed}, pausedAt.Add(time.Second), pauseStopRow)
	if err != nil || !slices.Equal(stopsAsked(asked), []claim.Token{missed.Claim}) {
		t.Fatalf("the catch-up asked %v, %v; want %s alone: the pause's transaction asked the implementer", stopsAsked(asked), err, missed.Claim)
	}
	if got := pauseCount(t, st, `select count(*) from outbox where kind = 'supervise' and payload->>'op' = 'pause_stop'
		and issue = 'LEGION-211' and (payload->>'pause')::bigint = $1`, pause.ID); got != 1 {
		t.Fatalf("pause_stop rows of LEGION-211 = %d, want the one the catch-up queued", got)
	}

	if ended, err := st.EndPauseStop(ctx, pause.ID, implementer.Claim, PauseStopStopped, pausedAt.Add(time.Minute)); err != nil || !ended {
		t.Fatalf("end the implementer's stop stopped = %t, %v", ended, err)
	}
	late := supervise.Claim{Token: "legion-legion-legion-212-tester", Project: "legion", Tree: "LEGION-208", Issue: "LEGION-212",
		Role: claim.RoleTester, Generation: 3, State: supervise.StateLaunching}
	if _, err := st.PutClaim(ctx, late); err != nil {
		t.Fatal(err)
	}
	asked, err = st.AskLivePauseStops(ctx, pause.ID, pausedAt.Add(2*time.Minute), pauseStopRow)
	if err != nil || !slices.Equal(stopsAsked(asked), []claim.Token{late.Token}) {
		t.Fatalf("the boot's pass asked %v, %v; want %s alone: the implementer's stop ended and the tester's is open", stopsAsked(asked), err, late.Token)
	}
	if asked[0].Generation != late.Generation || asked[0].Tree != late.Tree {
		t.Fatalf("the boot's pass asked %+v, want the stored claim's tree and generation", asked[0])
	}

	if _, err := st.Resume(ctx, ResumeRequest{Project: "LEGION", By: PauseActor{Kind: PauseByOperator}, At: pausedAt.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if asked, err := st.AskLivePauseStops(ctx, pause.ID, pausedAt.Add(2*time.Hour), pauseStopRow); err != nil || len(asked) != 0 {
		t.Fatalf("the pass over an ended pause asked %v, %v; want nothing", stopsAsked(asked), err)
	}
}

func TestAPauseAsksTheStopOfALiveClaimOfAnotherProjectsIssueUnderItsProjectsKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	seedPauseClaims(t, st)
	foreign := supervise.Claim{Token: "legion-legion-infra-5-implementer", Project: "legion", Tree: "INFRA-5", Issue: "INFRA-5",
		Role: claim.RoleImplementer, Generation: 1, State: supervise.StateIdle}
	if _, err := st.PutClaim(ctx, foreign); err != nil {
		t.Fatal(err)
	}

	pause, asked, err := st.Pause(ctx, PauseRequest{Project: "LEGION", By: PauseActor{Kind: PauseByOperator},
		Reason: "the model provider is down", At: pausedAt, StopRow: pauseStopRow})
	if err != nil {
		t.Fatalf("pause with a live claim of another project's issue: %v", err)
	}
	if want := []claim.Token{claim.ControllerToken("legion"), foreign.Token, "legion-legion-legion-208-implementer", "legion-legion-legion-209-tester"}; !slices.Equal(stopsAsked(asked), want) {
		t.Fatalf("the pause asked %v, want %v: the claim of INFRA-5 is the daemon's to stop", stopsAsked(asked), want)
	}
	var project string
	if err := st.Pool().QueryRow(ctx, `select project from project_pause_stops where pause_id = $1 and claim = $2 and ended_at is null`,
		pause.ID, string(foreign.Token)).Scan(&project); err != nil || project != "LEGION" {
		t.Fatalf("the open stop of %s names project %q, %v; want the pause's own, LEGION", foreign.Token, project, err)
	}
	if got := pauseCount(t, st, `select count(*) from outbox where issue = 'INFRA-5'`); got != 0 {
		t.Fatalf("outbox rows keyed by INFRA-5 = %d, want none: no daemon's outbox runs them", got)
	}
	row := record.OutboxRow{Kind: record.OutboxKindSupervise}
	if err := st.Pool().QueryRow(ctx, `select id, issue, payload from outbox where `+pauseStopRows+` and issue = 'LEGION' and payload->>'role' <> 'controller'`).
		Scan(&row.ID, &row.Issue, &row.Payload); err != nil {
		t.Fatalf("read the pause_stop row keyed by LEGION: %v", err)
	}
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		t.Fatalf("decode the stop row of %s: %v", foreign.Token, err)
	}
	if request := payload.(record.SuperviseRequest); request.Issue != foreign.Issue || request.Role != foreign.Role || request.Pause != pause.ID {
		t.Fatalf("the stop row keyed by LEGION = %+v, want pause %d's stop of INFRA-5's implementer", request, pause.ID)
	}

	if asked, err := st.AskLivePauseStops(ctx, pause.ID, pausedAt.Add(2*time.Minute), pauseStopRow); err != nil || len(asked) != 0 {
		t.Fatalf("the boot's pass asked %v, %v; want nothing: every live role's stop is asked", stopsAsked(asked), err)
	}
	resumed, err := st.Resume(ctx, ResumeRequest{Project: "LEGION", By: PauseActor{Kind: PauseByOperator}, At: pausedAt.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if resumed.DeletedStopRows != 4 || pauseCount(t, st, `select count(*) from outbox where `+pauseStopRows) != 0 {
		t.Fatalf("the resume deleted %d stop rows, want the four that had not run, two keyed by LEGION (INFRA-5's and the controller's) among them", resumed.DeletedStopRows)
	}

	astray := func(p Pause, stop PauseStopClaim) (PauseRow, error) {
		row, err := pauseStopRow(p, stop)
		if stop.Issue == foreign.Issue {
			row.Issue = "INFRA"
		}
		return row, err
	}
	if _, _, err := st.Pause(ctx, PauseRequest{Project: "LEGION", By: PauseActor{Kind: PauseByOperator},
		Reason: "again", At: pausedAt.Add(2 * time.Hour), StopRow: astray}); err == nil || !strings.Contains(err.Error(), `keyed by "INFRA"`) {
		t.Fatalf("a pause whose stop row of INFRA-5 is keyed by INFRA = %v, want it refused", err)
	}
	if got := pauseCount(t, st, `select count(*) from project_pauses where ended_at is null`); got != 0 {
		t.Fatalf("open pauses after the refused pause = %d, want none", got)
	}
}
