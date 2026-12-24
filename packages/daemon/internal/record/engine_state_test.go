package record

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestAnIssueKeepsTheNewestRunEpochModeAndModeEpochDispatchNamed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	records := NewStore()
	st := migratedStore(t)
	a2 := dispatch.EngineState{RunEpoch: 2, Mode: dispatch.ModeA2, ModeEpoch: 3}
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, Issue{Key: "LEGION-208", Tree: "LEGION-208", Repo: "sjawhar/legion", GitHubRepo: "sjawhar/legion", DefaultBranch: "main",
			Generation: 1, Engine: a2}, phase.Planning)
		seedAt(t, tx, Issue{Key: "LEGION-209", Tree: "LEGION-209", Repo: "sjawhar/legion", GitHubRepo: "sjawhar/legion", DefaultBranch: "main",
			Generation: 1}, phase.Planning)
	})
	read := func(key string) dispatch.EngineState {
		t.Helper()
		var state dispatch.EngineState
		inTx(t, st, func(tx pgx.Tx) {
			issue, err := records.Issue(ctx, tx, key)
			must(t, err)
			state = issue.Engine
		})
		return state
	}
	if got := read("LEGION-208"); got != a2 {
		t.Fatalf("a new issue reads %+v, want the state it was recorded with, %+v", got, a2)
	}
	if got, want := read("LEGION-209"), (dispatch.EngineState{RunEpoch: 1, Mode: dispatch.ModeA1, ModeEpoch: 1}); got != want {
		t.Fatalf("an issue recorded with no engine state reads %+v, want %+v", got, want)
	}
	for _, tc := range []struct {
		name    string
		write   dispatch.EngineState
		changed bool
		want    dispatch.EngineState
	}{
		{"an older run epoch", dispatch.EngineState{RunEpoch: 1, Mode: dispatch.ModeA1, ModeEpoch: 9}, false, a2},
		{"an older mode epoch", dispatch.EngineState{RunEpoch: 2, Mode: dispatch.ModeA1, ModeEpoch: 2}, false, a2},
		{"the same state", a2, false, a2},
		{"no state", dispatch.EngineState{}, false, a2},
		{"a newer mode epoch", dispatch.EngineState{RunEpoch: 2, Mode: dispatch.ModeA1, ModeEpoch: 4},
			true, dispatch.EngineState{RunEpoch: 2, Mode: dispatch.ModeA1, ModeEpoch: 4}},
		{"a newer run epoch", dispatch.EngineState{RunEpoch: 3, Mode: dispatch.ModeA2, ModeEpoch: 1},
			true, dispatch.EngineState{RunEpoch: 3, Mode: dispatch.ModeA2, ModeEpoch: 1}},
	} {
		var changed bool
		inTx(t, st, func(tx pgx.Tx) {
			var err error
			changed, err = records.PutIssueEngine(ctx, tx, "LEGION-208", tc.write)
			must(t, err)
		})
		if got := read("LEGION-208"); changed != tc.changed || got != tc.want {
			t.Fatalf("%s: changed %t, reads %+v; want changed %t, %+v", tc.name, changed, got, tc.changed, tc.want)
		}
	}
}

func TestAClaimsWaitIsDeclaredReplacedAndEndedOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	records := NewStore()
	st := migratedStore(t)
	at := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	const token = "legion-legion-208-req-x"
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, Issue{Key: "LEGION-208", Tree: "LEGION-208", Repo: "sjawhar/legion", GitHubRepo: "sjawhar/legion", DefaultBranch: "main",
			Generation: 1}, phase.Planning)
		_, err := tx.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, 'legion', 'LEGION-208', 'LEGION-208', 'implementer', 1, 'ses-1', '', 'ready', 0, 0, 0, 0)`, token)
		must(t, err)
	})
	wait := ClaimWait{RunWait: RunWait{ID: "w1", WaitingOn: "the merge", WakeAt: at.Add(time.Hour), DeclaredAt: at, Session: "ses-1"},
		EndsOn: []string{"pull_request.finalized"}, RunEpoch: 1}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutClaimWait(ctx, tx, token, wait))
		other := wait
		other.Session = "ses-2"
		if err := records.PutClaimWait(ctx, tx, token, other); err == nil {
			t.Fatal("a wait declared by another session than the claim's was stored")
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		open, err := records.OpenClaimWaits(ctx, tx, "LEGION-208")
		must(t, err)
		if len(open) != 1 || open[0].Wait.ID != "w1" || !open[0].Wait.EndsOnEvent("pull_request.finalized") || open[0].Wait.EndsOnEvent("work.obligation_opened") {
			t.Fatalf("the open waits are %+v, want w1 ending on pull_request.finalized", open)
		}
		ended, err := records.EndClaimWait(ctx, tx, token, "w1", "news", "event:7", at.Add(time.Minute))
		must(t, err)
		again, err := records.EndClaimWait(ctx, tx, token, "w1", "news", "event:8", at.Add(2*time.Minute))
		must(t, err)
		if !ended || again {
			t.Fatalf("the first end ended %t and the second %t, want only the first", ended, again)
		}
		held, found, err := records.ClaimWaitOf(ctx, tx, token)
		must(t, err)
		if !found || held.Wait.EndedAt == nil || held.Wait.EndedBy != "event:7" || held.Wait.EndsOnEvent("pull_request.finalized") {
			t.Fatalf("the ended wait reads %+v, want ended by event:7", held)
		}
		open, err = records.OpenClaimWaits(ctx, tx, "LEGION-208")
		must(t, err)
		if len(open) != 0 {
			t.Fatalf("the open waits after the end are %+v, want none", open)
		}
	})
}

func TestARequestedSessionsRoleHolderNamesItsRequestAttemptAndState(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	records := NewStore()
	st := migratedStore(t)
	const requested, planned = "legion-legion-208-req-x", "legion-legion-legion-208-tester"
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, Issue{Key: "LEGION-208", Tree: "LEGION-208", Repo: "sjawhar/legion", GitHubRepo: "sjawhar/legion", DefaultBranch: "main",
			Generation: 1}, phase.Planning)
		_, err := tx.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, request_id, run_epoch, mode_epoch)
			values ($1, 'legion', 'LEGION-208', 'LEGION-208', 'implementer', 2, 'ses-1', '', 'registered', 0, 0, 0, 0,
				'0b9c6a1e-7c8f-4b2a-9d3e-1f2a3b4c5d6e', 1, 2),
			($2, 'legion', 'LEGION-208', 'LEGION-208', 'tester', 1, 'ses-2', '', 'ready', 0, 0, 0, 0, null, null, null)`, requested, planned)
		must(t, err)
		_, err = tx.Exec(ctx, `insert into claim_sessions (project, kind, name, claim) values
			('legion', 'session', 'ses-1', $1), ('legion', 'session', 'ses-2', $2)`, requested, planned)
		must(t, err)
	})
	holders := func() map[string]RoleHolder {
		t.Helper()
		read := map[string]RoleHolder{}
		inTx(t, st, func(tx pgx.Tx) {
			list, err := records.RoleHolders(ctx, tx, "LEGION-208")
			must(t, err)
			for _, holder := range list {
				read[string(holder.Claim)] = holder
			}
		})
		return read
	}
	read := holders()
	if got := read[requested]; got.RequestID != "0b9c6a1e-7c8f-4b2a-9d3e-1f2a3b4c5d6e" || got.Attempt != requested+":2" || got.State != "starting" {
		t.Fatalf("the registered request's holder is %+v, want its request, attempt %s:2 and starting", got, requested)
	}
	if got := read[planned]; got.Session != "ses-2" || got.RequestID != "" || got.Attempt != "" || got.State != "" {
		t.Fatalf("the planned claim's holder is %+v, want no attempt fields", got)
	}
	inTx(t, st, func(tx pgx.Tx) {
		_, err := tx.Exec(ctx, `update claims set state = 'ready' where token = $1`, requested)
		must(t, err)
	})
	if got := holders()[requested]; got.State != "running" {
		t.Fatalf("the ready request's holder is %+v, want running", got)
	}
}

func TestAnA2TreeQueuesNoDesignNews(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		mode string
		rows int
	}{
		{"an A2 tree", dispatch.ModeA2, 0},
		{"control: an A1 tree", dispatch.ModeA1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			records := NewStore()
			st := migratedStore(t)
			inTx(t, st, func(tx pgx.Tx) {
				seedAt(t, tx, Issue{Key: "LEGION-208", Tree: "LEGION-208", Repo: "sjawhar/legion", GitHubRepo: "sjawhar/legion", DefaultBranch: "main",
					Generation: 1, Engine: dispatch.EngineState{RunEpoch: 1, Mode: tc.mode, ModeEpoch: 1}}, phase.Planning)
				must(t, QueueDesignNews(ctx, records, tx, "LEGION-208", time.Now()))
			})
			var rows int
			inTx(t, st, func(tx pgx.Tx) {
				must(t, tx.QueryRow(ctx, `select count(*) from outbox where issue = 'LEGION-208' and kind = $1`,
					string(OutboxKindDesignChanges)).Scan(&rows))
			})
			if rows != tc.rows {
				t.Fatalf("%s queued %d design news rows, want %d", tc.name, rows, tc.rows)
			}
		})
	}
}
