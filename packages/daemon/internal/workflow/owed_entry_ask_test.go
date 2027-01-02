package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func askOwedEntry(t *testing.T, pool *pgxpool.Pool, engine *Engine) bool {
	t.Helper()
	var sent bool
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		sent, err = engine.PhaseWorkerOwedEntry(ctx, tx, silenceIssue, 1, claim.RoleTester, silenceToken(t, claim.RoleTester))
		return err
	}); err != nil {
		t.Fatalf("ask for the owed entry of the tester of %s: %v", silenceIssue, err)
	}
	return sent
}

func TestAWorkerBehindItsEntryThatAsksIsQueuedThatEntrysStart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		state     supervise.ClaimState
		entryTask string
	}{
		{"ready, with the entry's task stored", supervise.StateReady, silenceEntryTask},
		{"idle, with the entry's task stored", supervise.StateIdle, silenceEntryTask},
		{"idle, with no task stored for the entry", supervise.StateIdle, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			rec := aSilentTester()
			rec.state, rec.entryTask, rec.given = tc.state, tc.entryTask, silenceEntry-1
			seedSilence(t, pool, rec)
			engine := testEngine(config.DesignGateRootIssues, nil)
			want := tc.entryTask
			if want == "" {
				want = phaseResumeTask(t, pool, engine, silenceIssue)
			}

			if !askOwedEntry(t, pool, engine) {
				t.Fatal("the ask of a worker behind its entry queued nothing, want that entry's start")
			}
			starts := superviseRowsOf(t, pool, silenceIssue, "start")
			if len(starts) != 1 || starts[0].Role != claim.RoleTester || starts[0].Task != want || starts[0].Entry != silenceEntry {
				t.Fatalf("the ask queued %+v, want one tester start of entry %d with the task %q", starts, silenceEntry, want)
			}
			if askOwedEntry(t, pool, engine) {
				t.Fatal("a second ask queued the entry's start again, want nothing while the first is queued")
			}
			if again := superviseRowsOf(t, pool, silenceIssue, "start"); len(again) != 1 {
				t.Fatalf("after the second ask the starts are %+v, want the one the first ask queued", again)
			}
			if got := phaseWorkerTaskOf(t, pool, engine, silenceToken(t, claim.RoleTester)); got != "" {
				t.Fatalf("PhaseWorkerTask answered %q, want nothing beside the queued start", got)
			}
		})
	}
}

func TestAWorkerThatOwesNoEntryOrIsNotBetweenTurnsAsksAndIsQueuedNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*silenceRecord)
		starts int
	}{
		{"level with its entry", func(r *silenceRecord) { r.given = silenceEntry }, 0},
		{"in a turn", func(r *silenceRecord) { r.state = supervise.StateWorking }, 0},
		{"holding a task it still works", func(r *silenceRecord) { r.holdsTask = true }, 0},
		{"with a start queued", func(r *silenceRecord) { r.queuedStart = true }, 1},
		{"its completion of the entry accepted", func(r *silenceRecord) { r.completedAt = silenceClock().Add(-time.Hour) }, 0},
		{"its tree lingering", func(r *silenceRecord) { r.lingers = true }, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			rec := aSilentTester()
			rec.given = silenceEntry - 1
			tc.change(&rec)
			seedSilence(t, pool, rec)
			if askOwedEntry(t, pool, testEngine(config.DesignGateRootIssues, nil)) {
				t.Fatalf("a worker %s asked and was queued its entry's start, want nothing", tc.name)
			}
			if starts := superviseRowsOf(t, pool, silenceIssue, "start"); len(starts) != tc.starts {
				t.Fatalf("a worker %s asked and the starts are %+v, want %d", tc.name, starts, tc.starts)
			}
		})
	}
}

func seedRootArchitect(t *testing.T, pool *pgxpool.Pool, given int64, slotted bool) claim.Token {
	t.Helper()
	seedIssue(t, pool, architectEntryRoot())
	if slotted {
		seedSlot(t, pool, record.Slot{Issue: entryIssue, Index: 0})
	}
	return seedRootArchitectClaim(t, pool, given)
}

func seedRootArchitectClaim(t *testing.T, pool *pgxpool.Pool, given int64) claim.Token {
	t.Helper()
	seedArchitectEntryRow(t, pool)
	token := seedPhaseWorker(t, pool, entryIssue, claim.RoleArchitect, "")
	seedGivenEntry(t, pool, token, given)
	return token
}

func askArchitectOwedEntry(t *testing.T, pool *pgxpool.Pool, engine *Engine, token claim.Token) bool {
	t.Helper()
	var sent bool
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		sent, err = engine.ArchitectOwedEntry(ctx, tx, entryIssue, token)
		return err
	}); err != nil {
		t.Fatalf("ask for the owed entry of the architect of %s: %v", entryIssue, err)
	}
	return sent
}

func sendArchitectStartNow(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		root, err := engine.store.Issue(t.Context(), tx, entryIssue)
		if err != nil {
			return err
		}
		rows, err := engine.store.Phases(t.Context(), tx, entryIssue)
		if err != nil {
			return err
		}
		return engine.SendArchitectStart(t.Context(), tx, *root, record.ArchitectRow(rows))
	})
}

func architectStarts(t *testing.T, pool *pgxpool.Pool) []record.SuperviseRequest {
	t.Helper()
	var starts []record.SuperviseRequest
	for _, start := range superviseRowsOf(t, pool, entryIssue, "start") {
		if start.Role == claim.RoleArchitect {
			starts = append(starts, start)
		}
	}
	return starts
}

func TestARootArchitectBehindItsEntryThatAsksIsQueuedThatEntrysStart(t *testing.T) {
	t.Parallel()
	engine := testEngine(config.DesignGateRootIssues, nil)
	resent := migratedPool(t)
	seedRootArchitect(t, resent, seededEntry-1, true)
	sendArchitectStartNow(t, resent, engine)
	want := architectStartOf(t, resent, entryIssue)

	pool := migratedPool(t)
	token := seedRootArchitect(t, pool, seededEntry-1, true)
	if !askArchitectOwedEntry(t, pool, engine, token) {
		t.Fatal("the ask of a root architect behind its entry queued nothing, want that entry's start")
	}
	got := architectStartOf(t, pool, entryIssue)
	if got.Entry != seededEntry || got.Task == "" || got.Task != want.Task || got.Generation != want.Generation || got.Awaiting != nil {
		t.Fatalf("the ask queued %+v, want the start SendArchitectStart writes for entry %d: %+v", got, seededEntry, want)
	}
	if askArchitectOwedEntry(t, pool, engine, token) {
		t.Fatal("a second ask queued the entry's start again, want nothing while the first is queued")
	}
	if starts := architectStarts(t, pool); len(starts) != 1 {
		t.Fatalf("after the second ask the architect's starts are %+v, want the one the first ask queued", starts)
	}
}

func TestARootArchitectThatOwesNoEntryOrHoldsNoSlotAsksAndIsQueuedNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		given   int64
		slotted bool
		queued  bool
		asker   claim.Role
		starts  int
	}{
		{name: "level with its entry", given: seededEntry, slotted: true, asker: claim.RoleArchitect},
		{name: "its root holding no slot", given: seededEntry - 1, asker: claim.RoleArchitect},
		{name: "with its start queued", given: seededEntry - 1, slotted: true, queued: true, asker: claim.RoleArchitect, starts: 1},
		{name: "asked by another role's claim", given: seededEntry - 1, slotted: true, asker: claim.RoleTester},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			seedRootArchitect(t, pool, tc.given, tc.slotted)
			engine := testEngine(config.DesignGateRootIssues, nil)
			if tc.queued {
				sendArchitectStartNow(t, pool, engine)
			}
			if askArchitectOwedEntry(t, pool, engine, wakeToken(t, tc.asker)) {
				t.Fatalf("a root architect %s asked and was queued its entry's start, want nothing", tc.name)
			}
			if starts := architectStarts(t, pool); len(starts) != tc.starts {
				t.Fatalf("a root architect %s asked and its starts are %+v, want %d", tc.name, starts, tc.starts)
			}
		})
	}
}

func TestARootArchitectHoldingNoSlotIsQueuedItsEntrysStartWhereItsTreeRunsSlotlessOrGaveItsSlotBack(t *testing.T) {
	t.Parallel()
	accepting := architectEntryRoot()
	accepting.Phase = phase.Accepting
	for _, tc := range []struct {
		name            string
		root            record.Issue
		handedOver      bool
		releasedForWait bool
		starts          int
	}{
		{name: "in a phase that keeps no slot", root: accepting, handedOver: true, starts: 1},
		{name: "its slot given back for a wait", root: architectEntryRoot(), releasedForWait: true, starts: 1},
		{name: "in a phase that keeps a slot, holding none and given back for no wait", root: architectEntryRoot()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			seedAt(t, pool, tc.root, tc.root.Phase)
			token := seedRootArchitectClaim(t, pool, seededEntry-1)
			seedTreeLifecycle(t, pool, entryIssue)
			if tc.handedOver {
				seedRecord(t, pool, func(tx pgx.Tx) error {
					return record.NewStore().PutHandedOverRoot(t.Context(), tx, record.HandedOverRoot{Issue: entryIssue, Generation: tc.root.TreeRun()})
				})
			}
			if tc.releasedForWait {
				execSQL(t, pool, `update issues set released_for_wait_at = $1 where key = $2`, seededRaisedAt, entryIssue)
			}
			sent := askArchitectOwedEntry(t, pool, testEngine(config.DesignGateRootIssues, nil), token)
			starts := architectStarts(t, pool)
			if sent != (tc.starts == 1) || len(starts) != tc.starts {
				t.Fatalf("a root architect behind its entry %s asked: sent %t, starts %+v; want %d start", tc.name, sent, starts, tc.starts)
			}
			if tc.starts == 1 && (starts[0].Entry != seededEntry || starts[0].Task == "") {
				t.Fatalf("a root architect behind its entry %s was queued %+v, want the start of entry %d", tc.name, starts[0], seededEntry)
			}
		})
	}
}

func seedRootArchitectOfNoEntry(t *testing.T, pool *pgxpool.Pool) claim.Token {
	t.Helper()
	seedIssue(t, pool, architectEntryRoot())
	seedSlot(t, pool, record.Slot{Issue: entryIssue, Index: 0})
	seedPhase(t, pool, record.PhaseRow{Issue: entryIssue, Role: claim.RoleArchitect, Claim: wakeToken(t, claim.RoleArchitect)})
	return seedPhaseWorker(t, pool, entryIssue, claim.RoleArchitect, "")
}

func TestALiveRootArchitectWhoseRowNamesNoEntryAsksAndIsRaisedItsFirstEntryAndQueuedItsStartOnce(t *testing.T) {
	t.Parallel()
	engine := testEngine(config.DesignGateRootIssues, nil)
	admitted := migratedPool(t)
	seedRootArchitectOfNoEntry(t, admitted)
	seedRecord(t, admitted, func(tx pgx.Tx) error {
		root, err := engine.store.Issue(t.Context(), tx, entryIssue)
		if err != nil {
			return err
		}
		return engine.StartArchitect(t.Context(), tx, *root)
	})
	want := architectStartOf(t, admitted, entryIssue)

	pool := migratedPool(t)
	token := seedRootArchitectOfNoEntry(t, pool)
	if row := entryRow(t, pool, claim.RoleArchitect); row.Entry != 0 {
		t.Fatalf("the architect's row names entry %d, want 0: the case's own premise", row.Entry)
	}
	if !askArchitectOwedEntry(t, pool, engine, token) {
		t.Fatal("the ask of a live root architect whose row names no entry queued nothing, want its first entry raised and started")
	}
	got := architectStartOf(t, pool, entryIssue)
	if got.Entry == 0 || got.Entry != want.Entry || got.Task == "" || got.Task != want.Task || got.Generation != want.Generation {
		t.Fatalf("the ask queued %+v, want the start StartArchitect writes: %+v", got, want)
	}
	raised := entryRow(t, pool, claim.RoleArchitect)
	if raised.Entry != got.Entry || raised.EntryTask != got.Task {
		t.Fatalf("the architect's row stands on entry %d with the task %q, want the queued start's entry %d and task", raised.Entry, raised.EntryTask, got.Entry)
	}
	if askArchitectOwedEntry(t, pool, engine, token) {
		t.Fatal("a second ask queued a start again, want nothing while the first is queued")
	}
	if starts := architectStarts(t, pool); len(starts) != 1 {
		t.Fatalf("after the second ask the architect's starts are %+v, want the one the first ask queued", starts)
	}
	if again := entryRow(t, pool, claim.RoleArchitect); again.Entry != raised.Entry || !again.EntryRaisedAt.Equal(raised.EntryRaisedAt) {
		t.Fatalf("after the second ask the architect's row stands on entry %d raised at %s, want entry %d raised at %s",
			again.Entry, again.EntryRaisedAt, raised.Entry, raised.EntryRaisedAt)
	}
}

func TestTheLiftOfAStopQueuesTheStepAnArchitectWasNotGivenAndRaisesNone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		seed   func(t *testing.T, pool *pgxpool.Pool) claim.Token
		queued bool
		sent   bool
		starts int
	}{
		{name: "behind its step", sent: true, starts: 1,
			seed: func(t *testing.T, pool *pgxpool.Pool) claim.Token {
				return seedRootArchitect(t, pool, seededEntry-1, true)
			}},
		{name: "behind its step, whose start is queued", queued: true, starts: 1,
			seed: func(t *testing.T, pool *pgxpool.Pool) claim.Token {
				return seedRootArchitect(t, pool, seededEntry-1, true)
			}},
		{name: "that was given its step",
			seed: func(t *testing.T, pool *pgxpool.Pool) claim.Token {
				return seedRootArchitect(t, pool, seededEntry, true)
			}},
		{name: "with no recorded step", seed: seedRootArchitectOfNoEntry},
		{name: "behind its step, beside a start that names no step", sent: true, starts: 2,
			seed: func(t *testing.T, pool *pgxpool.Pool) claim.Token {
				seedRecord(t, pool, func(tx pgx.Tx) error {
					row, err := record.NewOutboxRow(entryIssue, record.SuperviseRequest{Op: "start", Tree: entryIssue, Role: claim.RoleArchitect,
						Generation: architectEntryRoot().GenerationOf("start", claim.RoleArchitect), WaitID: "person/wait-1", Task: "Your wait ended."}, seededRaisedAt)
					if err != nil {
						return err
					}
					return record.NewStore().Enqueue(t.Context(), tx, row)
				})
				return seedRootArchitect(t, pool, seededEntry-1, true)
			}},
		{name: "behind its step, holding a task that names no step", sent: true, starts: 1,
			seed: func(t *testing.T, pool *pgxpool.Pool) claim.Token {
				token := seedRootArchitect(t, pool, seededEntry-1, true)
				execSQL(t, pool, `insert into pending_task_deliveries (claim_token, delivery_id, task, phase, generation, queued_at)
					values ($1, 'd-1', 'Your wait ended.', $2, 1, now())`, string(token), string(architectEntryRoot().Phase))
				return token
			}},
		{name: "behind its step, launched never", sent: true, starts: 1,
			seed: func(t *testing.T, pool *pgxpool.Pool) claim.Token {
				token := seedRootArchitect(t, pool, seededEntry-1, true)
				execSQL(t, pool, `update claims set state = 'queued', generation = 0 where token = $1`, string(token))
				return token
			}},
		{name: "behind its step, of a root that a stop from Dispatch holds",
			seed: func(t *testing.T, pool *pgxpool.Pool) claim.Token {
				token := seedRootArchitect(t, pool, seededEntry-1, true)
				execSQL(t, pool, `update issues set stopped_by = key where key = $1`, entryIssue)
				return token
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := testEngine(config.DesignGateRootIssues, nil)
			token := tc.seed(t, pool)
			if tc.queued {
				sendArchitectStartNow(t, pool, engine)
			}
			var sent bool
			if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				sent, err = engine.ArchitectStoppedEntry(ctx, tx, entryIssue, token)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if starts := architectStarts(t, pool); sent != tc.sent || len(starts) != tc.starts {
				t.Fatalf("the lift of the stop of an architect %s sent a start: %t, and its starts are %+v; want %t and %d", tc.name, sent, starts, tc.sent, tc.starts)
			}
		})
	}
}
