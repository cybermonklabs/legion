package admit

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func statusWrites(t *testing.T, pool *pgxpool.Pool, issue string) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(context.Background(),
		`select count(*) from outbox where issue = $1 and kind = 'dispatch_status'`, issue).Scan(&count); err != nil {
		t.Fatalf("count the Dispatch status writes of %s: %v", issue, err)
	}
	return count
}

func seedWorkerWithLostTask(t *testing.T, pool *pgxpool.Pool, key string, stands phase.Phase) claim.Token {
	t.Helper()
	seedStarted(t, pool, key, stands, nil)
	role := recordtest.LineRole(stands)
	token := putWorkerClaim(t, pool, key, key, role, 1, supervise.StateQueued)
	seedStandingEntry(t, pool, record.PhaseRow{Issue: key, Role: role, Claim: token}, seededEntry, seededEntryTask(key), fixedNow)
	putWorkerTask(t, pool, token, 1, stands, true)
	return token
}

func TestAWaitOnAnotherIssueStopsNothing(t *testing.T) {
	t.Parallel()
	t.Run("the work of a waiting issue is untouched", func(t *testing.T) {
		const (
			waiter  = "LEGION-10"
			blocker = "LEGION-90"
		)
		pool := migratedPool(t)
		admission := quiet(t, 2)
		seedStarted(t, pool, waiter, phase.Implementing, nil)
		seedMirror(t, pool, waiter, "in_progress", blocker)
		seedMirror(t, pool, blocker, "in_progress")
		token := putWorkerClaim(t, pool, waiter, waiter, claim.RoleImplementer, 1, supervise.StateWorking)
		putWorkerTask(t, pool, token, 1, phase.Implementing, true)
		before := claimStates(t, pool)

		tick(t, pool, admission, "the-wait-begins")

		if !holdsSlot(t, pool, waiter) {
			t.Fatalf("%s holds no row while it waits on %s, want the one it held: a wait keeps the row", waiter, blocker)
		}
		if got := claimStates(t, pool); got[string(token)] != before[string(token)] {
			t.Errorf("the implementer's claim = %s, want the %s it was in: the wait says nothing about the worker",
				got[string(token)], before[string(token)])
		}
		if suspends := superviseOps(t, pool, waiter, "end_session"); suspends != 0 {
			t.Errorf("the supervise rows of %s ask for %d suspensions, want none: no claim is suspended for a wait", waiter, suspends)
		}
		if got := issue(t, pool, waiter).Phase; got != phase.Implementing {
			t.Errorf("%s stands in %s, want implementing: the wait moves nothing of the work", waiter, got)
		}
		if got := statusWrites(t, pool, waiter); got != 0 {
			t.Errorf("the Dispatch status writes of %s = %d, want none: nothing of the issue moved, so Dispatch is told nothing", waiter, got)
		}
	})

	t.Run("a worker with no task is started again on the row its waiting issue keeps", func(t *testing.T) {
		const (
			waiter  = "LEGION-20"
			blocker = "LEGION-91"
		)
		pool := migratedPool(t)
		admission := quiet(t, 2)
		seedWorkerWithLostTask(t, pool, waiter, phase.Implementing)
		seedMirror(t, pool, waiter, "in_progress", blocker)

		tick(t, pool, admission, "the-wait-stands")

		if !holdsSlot(t, pool, waiter) {
			t.Fatalf("%s holds no row while it waits on %s, want the one it held: a wait keeps the row", waiter, blocker)
		}
		got := startsOf(t, pool, waiter)
		role := recordtest.LineRole(phase.Implementing)
		if len(got) != 1 || got[0].role != role || !got[0].needsSlot {
			t.Fatalf("the starts of %s while it waits = %+v, want the %s's one row, held for the issue's own slot: the repair of a slot whose worker has no task walks the rows, and the waiting issue keeps its row",
				waiter, got, role)
		}
		if want := seededEntryTask(waiter); got[0].task != want {
			t.Fatalf("the start of %s carries %q, want the work of the entry its run stands on, %q", waiter, got[0].task, want)
		}
		if entries := taskedStartEntries(t, pool, waiter); len(entries) != 1 || entries[0] != seededEntry {
			t.Fatalf("the start of %s is of the entries %v, want the one its run stands on, %d: the repair raises none", waiter, entries, seededEntry)
		}
	})

	t.Run("a merger with no task in merging is started again whatever holds its issue", func(t *testing.T) {
		const (
			waiter  = "LEGION-20"
			blocker = "LEGION-91"
		)
		pool := migratedPool(t)
		admission := quiet(t, 2)
		seedWorkerWithLostTask(t, pool, waiter, phase.Merging)
		seedMirror(t, pool, waiter, "in_progress", blocker)

		tick(t, pool, admission, "the-wait-begins")

		if holdsSlot(t, pool, waiter) {
			t.Fatalf("%s holds a row in merging, want none: merging keeps no row", waiter)
		}
		got := startsOf(t, pool, waiter)
		if len(got) != 1 || got[0].role != claim.RoleMerger || got[0].needsSlot || !got[0].claimable {
			t.Fatalf("the starts of %s = %+v, want the merger's one row, held for no slot and claimable at once: merging runs on no slot, so the wait holds nothing of it",
				waiter, got)
		}
		if want := seededEntryTask(waiter); got[0].task != want {
			t.Fatalf("the start of %s carries %q, want the work of the entry its run stands on, %q", waiter, got[0].task, want)
		}
	})

	t.Run("the phase that ends while the wait stands starts the next on the row the issue keeps", func(t *testing.T) {
		const (
			waiter  = "LEGION-30"
			blocker = "LEGION-92"
		)
		pool := migratedPool(t)
		admission := quiet(t, 2)
		engine := admission.engine
		seedStarted(t, pool, waiter, phase.Implementing, nil)
		seedMirror(t, pool, waiter, "in_progress", blocker)
		inTx(t, pool, func(tx pgx.Tx) {
			ctx, records := context.Background(), record.NewStore()
			if err := records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: waiter,
				Repo: "acme/widgets", Number: 42, Branch: "legion/" + waiter, HeadSHA: "head", CheckedHead: "head",
				Failing: []string{}}); err != nil {
				t.Fatalf("seed the pull request of %s: %v", waiter, err)
			}
		})
		seedStandingEntry(t, pool, record.PhaseRow{Issue: waiter, Role: claim.RoleImplementer, Claim: "implementer"}, seededEntry, seededEntryTask(waiter), fixedNow)

		tick(t, pool, admission, "the-wait-begins")
		if !holdsSlot(t, pool, waiter) {
			t.Fatalf("%s holds no row while it waits on %s, want the one it held: a wait keeps the row", waiter, blocker)
		}

		if _, err := applyRankedFact(t, context.Background(), pool, "api", "implemented", intake.HandoffComplete{
			Generation: 1, Issue: waiter, Role: claim.RoleImplementer, Claim: roleToken(t, waiter, claim.RoleImplementer), Summary: "implemented",
			Commit: "head", HandoffRecord: "implement", HandoffVersion: 1}, engine, admission); err != nil {
			t.Fatalf("complete the implementer's phase of %s: %v", waiter, err)
		}

		if got := issue(t, pool, waiter).Phase; got != phase.Testing {
			t.Fatalf("%s stands in %s once its implementer handed off, want testing: the wait stops no transition", waiter, got)
		}
		owed := startsOf(t, pool, waiter)
		if len(owed) != 1 || owed[0].role != claim.RoleTester || !owed[0].needsSlot || !owed[0].claimable {
			t.Fatalf("the starts of %s = %+v, want the tester's one row, held for the issue's own slot and claimable at once: the issue keeps its row through the wait, so the wait holds back no start",
				waiter, owed)
		}
		if !holdsSlot(t, pool, waiter) {
			t.Fatalf("%s holds no row once its phase moved while it waits, want the one it kept", waiter)
		}
	})

	t.Run("a root whose design gate has never opened keeps its row", func(t *testing.T) {
		const (
			root    = "LEGION-40"
			blocker = "LEGION-93"
		)
		pool := migratedPool(t)
		admission := quiet(t, 2)
		seedStarted(t, pool, root, phase.Admitted, nil)
		seedMirror(t, pool, root, "in_progress", blocker)

		tick(t, pool, admission, "the-pass")

		if !holdsSlot(t, pool, root) {
			t.Fatalf("%s holds no row, want the one its architect is writing the design in: the whole of that tree's work is its own, so its link holds it at nothing", root)
		}
		stored := issue(t, pool, root)
		inTx(t, pool, func(tx pgx.Tx) {
			ctx, records := context.Background(), record.NewStore()
			issues, err := records.LiveIssues(ctx, tx, testProject)
			if err != nil {
				t.Fatalf("list the project's issues: %v", err)
			}
			facts, err := record.ReadLineFacts(ctx, tx, records, testProject, issues, admission.engine.GatedSteps())
			if err != nil {
				t.Fatalf("read the line facts: %v", err)
			}
			if !record.CanWaitOnPerson(stored, facts.Gates[stored.Tree], true) {
				t.Fatalf("the root whose gate has never opened may wait on no person, want it able to: the row it kept is what says the daemon started it")
			}
			waits, err := record.WaitsForSlot(ctx, tx, records, stored, admission.engine.GatedSteps())
			if err != nil {
				t.Fatalf("read whether %s waits for its slot: %v", root, err)
			}
			if waits {
				t.Fatalf("%s is read as a root waiting for its slot, want it read as one whose architect runs: a person's decision on it reaches that architect rather than being kept for a start that is never queued", root)
			}
		})
		if suspends := superviseOps(t, pool, root, "end_session"); suspends != 0 {
			t.Errorf("the supervise rows of %s ask for %d suspensions, want none", root, suspends)
		}
	})

	t.Run("a person's park of an issue an earlier release gave back for a wait takes the mark of that release with it", func(t *testing.T) {
		const (
			waiter  = "LEGION-50"
			blocker = "LEGION-94"
		)
		pool := migratedPool(t)
		admission := quiet(t, 2)
		seedStarted(t, pool, waiter, phase.Implementing, nil)
		seedMirror(t, pool, waiter, "in_progress", blocker)
		released := fixedNow.Add(-time.Hour)
		releaseForWait(t, pool, waiter, released)

		tick(t, pool, admission, "the-wait-stands")

		if got := issue(t, pool, waiter); got.ReleasedForWaitAt == nil || !got.ReleasedForWaitAt.Equal(released) || holdsSlot(t, pool, waiter) {
			t.Fatalf("%s = %+v holding a row %t, want it holding none and marked released at %s while it waits on %s: the premise of this case",
				waiter, got, holdsSlot(t, pool, waiter), released, blocker)
		}

		dispatchEvent(t, pool, admission, "the-waiting-issue-is-parked", waiter, "backlog", blocker)

		if got := issue(t, pool, waiter); got.ReleasedForWaitAt != nil {
			t.Fatalf("%s is parked and still marked released for a wait at %v, want no mark: it needs no row at all, so no record of it may say it stands in the line for one",
				waiter, got.ReleasedForWaitAt)
		}
		assertRowHolders(t, pool)
		if got := issue(t, pool, waiter).Phase; got != phase.Implementing {
			t.Errorf("%s stands in %s, want implementing: a park takes the mark, and moves nothing of the work", waiter, got)
		}
	})
}

func TestAWorkerOfASlotHolderThatWaitsOnAnotherIssueIsNeverNamedSilent(t *testing.T) {
	t.Parallel()
	const (
		waiter  = "LEGION-60"
		control = "LEGION-61"
		blocker = "LEGION-96"
	)
	pool := migratedPool(t)
	admission := quiet(t, 2)
	admission.UseWorkerSilence(silenceBound, backgroundBound)
	registerController(t, pool)
	seedStarted(t, pool, waiter, phase.Implementing, nil)
	seedMirror(t, pool, waiter, "in_progress", blocker)
	seedStarted(t, pool, control, phase.Implementing, nil)
	seedMirror(t, pool, control, "in_progress")
	seedMirror(t, pool, blocker, "in_progress")
	waiting := putWorkerClaim(t, pool, waiter, waiter, claim.RoleImplementer, 1, supervise.StateReady)
	working := putWorkerClaim(t, pool, control, control, claim.RoleImplementer, 1, supervise.StateReady)
	quietPastADay := fixedNow.Add(-25 * time.Hour)
	quietPastTheBound := fixedNow.Add(-2 * time.Hour)
	steppedAt(t, pool, waiting, quietPastADay)
	steppedAt(t, pool, working, quietPastTheBound)

	tick(t, pool, admission, "the-tick")

	if !holdsSlot(t, pool, waiter) {
		t.Fatalf("%s holds no row while it waits on %s, want the one it held: the premise of this case", waiter, blocker)
	}
	silent := tickNotice(t, pool).Silent
	if len(silent) != 1 || silent[0].Issue != control || silent[0].Role != claim.RoleImplementer {
		t.Fatalf("the tick names %#v as silent, want %s's implementer alone: %s's implementer has been quiet %s, past the %s bound and past a day, and its issue waits on %s",
			silent, control, waiter, fixedNow.Sub(quietPastADay), silenceBound, blocker)
	}
	if !silent[0].LastStep.Equal(quietPastTheBound) {
		t.Errorf("the tick says %s's implementer last stepped at %s, want the %s its claim records", control, silent[0].LastStep, quietPastTheBound)
	}
}
