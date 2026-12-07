package daemon

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	// releaseWithoutWorkStore is the store call the machine names for a release's own transaction
	// (workflowRuntime.releaseWithoutWorkTx) on the lines of an owed write and of its repair.
	releaseWithoutWorkStore = "ReleaseWithoutWorkTx"
	// releasedWakeFailedMsg is the line of a released claim's wake for its standing message mark
	// that failed and is tried again at the probe interval (supervise's wakeOwedRelease).
	releasedWakeFailedMsg = "supervise: the wake a waiting Envoy message owes this released claim failed; it is tried again at the probe interval"
	// releaseRetryProbe is the probe interval of these proofs' daemons: the wait of the machine's
	// own retry of what a release still owes. It is short of the idle release's minutes, so moving
	// the clock by it brings no idle release of the pod in the proofs' way.
	releaseRetryProbe = time.Minute
)

// TestABootedDaemonRepairsAFailedReleaseWithoutWorkThroughItsTransaction proves, over a booted
// daemon on PostgreSQL, that a release of a claim with no work whose transaction the database
// refused is made whole: the claim row released with no process, the stale open resume of its role
// closed and its open step's backstop armed, all through the release's own transaction rather than
// the plain claim write, and by the daemon's own retry at the probe interval, with no task, message,
// runtime report or restart reaching the claim. A listener's report that marks the claim while the
// release is owed still wakes the claim once the release is made, and a wake of the mark the made
// release found that the store fails is tried again with nothing but time.
func TestABootedDaemonRepairsAFailedReleaseWithoutWorkThroughItsTransaction(t *testing.T) {
	t.Parallel()

	t.Run("the-retry-alone-makes-the-release-closes-the-stale-resume-and-arms-the-backstop", func(t *testing.T) {
		r, c, lift := failedRelease(t, 2)

		// Nothing reaches the claim. The probe interval on, the daemon tries the release again,
		// and the database refuses it once more.
		r.clock.advance(releaseRetryProbe)
		testwait.Eventually(t, "the daemon's own retry of the release to be refused again", func() bool {
			return len(storeLines(r, owedWriteFailedLine, c.Token, releaseWithoutWorkStore)) == 2
		})
		if n := r.count(`select count(*) from claims where token = $1 and state <> $2 and locator is not null`,
			string(c.Token), string(supervise.StateSuspended)); n != 1 {
			t.Fatalf("rows of %s still in its pod after the refused retry = %d, want 1", c.Token, n)
		}

		// The database takes writes again, and the next retry, a probe interval on, makes it.
		lift()
		r.clock.advance(releaseRetryProbe)
		testwait.Eventually(t, "the daemon's own retry to make the release through its own transaction", func() bool {
			return len(storeLines(r, owedWriteMadeLine, c.Token, releaseWithoutWorkStore)) == 1
		})

		if n := r.count(`select count(*) from claims where token = $1 and state = $2 and suspended_by = $3 and locator is null`,
			string(c.Token), string(supervise.StateSuspended), string(supervise.SuspendedByReleased)); n != 1 {
			t.Fatalf("rows of %s released with no process after the retry = %d, want 1", c.Token, n)
		}
		op := r.d.claim(c.Token)
		if op.State != string(supervise.StateSuspended) || op.SuspendedBy != string(supervise.SuspendedByReleased) || op.Locator != nil {
			t.Fatalf("operator claim %s = state:%q suspendedBy:%q locator:%+v, want suspended/released/nil",
				c.Token, op.State, op.SuspendedBy, op.Locator)
		}
		if n := openResumesOf(r, c); n != 0 {
			t.Fatalf("open resumes of %s's role after the retry = %d, want 0: the release's transaction closes the stale one", c.Token, n)
		}
		if n := openBackstopsOf(r, c); n != 1 {
			t.Fatalf("open backstops of %s's role after the retry = %d, want 1: the release's transaction arms the open step's", c.Token, n)
		}
		if made := storeLines(r, owedWriteMadeLine, c.Token, "PutClaim"); len(made) != 0 {
			t.Fatalf("%q naming PutClaim for %s logged %d times, want 0: the plain write records no release", owedWriteMadeLine, c.Token, len(made))
		}
		if got := len(r.rt.launchesOf(c.Token)); got != 0 {
			t.Fatalf("%s had %d runtime launches, want 0", c.Token, got)
		}
	})

	t.Run("a-message-marked-while-the-release-is-owed-wakes-the-claim-after-the-repair", func(t *testing.T) {
		r, c, lift := failedRelease(t, 1)
		lift()

		// The listener's report finds the row still idle in its pod, marks it and posts the mark
		// to the claim's machine, whose decision repairs the release first.
		r.applyFact("wake", "wake-while-the-release-is-owed", intake.ListenerWake{
			Kind:   intake.ListenerWakeRole,
			Role:   string(c.Token),
			At:     r.clock.Now().Add(time.Second),
			Report: "wake-while-the-release-is-owed",
		})

		testwait.Eventually(t, "the owed release to be made through its own transaction", func() bool {
			return len(storeLines(r, owedWriteMadeLine, c.Token, releaseWithoutWorkStore)) == 1
		})
		if n := openResumesOf(r, c); n != 0 {
			t.Fatalf("open resumes of %s's role after the repair = %d, want 0: the release's transaction closes the stale one", c.Token, n)
		}
		if made := storeLines(r, owedWriteMadeLine, c.Token, "PutClaim"); len(made) != 0 {
			t.Fatalf("%q naming PutClaim for %s logged %d times, want 0: the plain write records no release", owedWriteMadeLine, c.Token, len(made))
		}
		testwait.Eventually(t, "the claim marked while its release was owed to launch after the repair", func() bool {
			if len(r.rt.launchesOf(c.Token)) == 1 {
				return true
			}
			r.clock.advance(15 * time.Second)
			return false
		})
	})

	t.Run("a-failed-wake-of-the-mark-the-made-release-found-is-tried-again-with-time-alone", func(t *testing.T) {
		r, c, lift := failedRelease(t, 1)
		lift()
		// An open backstop of the role, whose cancel the daemon's check of a released claim's
		// message wake makes in its own transaction (store.MayWakeReleasedMessage), and which the
		// database refuses until the test restores it.
		if _, err := r.pool.Exec(r.ctx, `insert into pod_wake_backstops (project, issue, role, due_at) values ($1, $2, $3, $4)`,
			r.project, c.Issue, string(c.Role), r.clock.Now().Add(2*time.Hour).UTC()); err != nil {
			t.Fatalf("seed the open backstop of %s's role: %v", c.Token, err)
		}
		restore := refuseBackstopCancel(t, r, c)

		// The listener's report finds the row still idle in its pod, so it queues no start: the
		// mark the made release finds is the message's only record. The release lands, and its
		// wake fails at the daemon's check.
		r.applyFact("wake", "wake-whose-check-fails", intake.ListenerWake{
			Kind:   intake.ListenerWakeRole,
			Role:   string(c.Token),
			At:     r.clock.Now().Add(time.Second),
			Report: "wake-whose-check-fails",
		})
		testwait.Eventually(t, "the release to be made and the wake of its mark to fail", func() bool {
			return len(storeLines(r, owedWriteMadeLine, c.Token, releaseWithoutWorkStore)) == 1 &&
				len(r.linesOf(releasedWakeFailedMsg, c.Token)) >= 1
		})
		if got := r.claim(c.Token); !got.Released() || !got.MessageMarked() {
			t.Fatalf("the machine's claim after the failed wake = %s by %s marked %v, want it released with its mark standing",
				got.State, got.SuspendedBy, got.MessageMarked())
		}
		if n := openResumesOf(r, c); n != 0 {
			t.Fatalf("open resumes of %s's role after the release = %d, want 0", c.Token, n)
		}
		if n := openBackstopsOf(r, c); n != 1 {
			t.Fatalf("open backstops of %s's role after the failed wake = %d, want the seeded one", c.Token, n)
		}
		if got := len(r.rt.launchesOf(c.Token)); got != 0 {
			t.Fatalf("%s had %d runtime launches before its wake could be checked, want 0", c.Token, got)
		}

		// The store answers again, and only time moves.
		restore()
		testwait.Eventually(t, "the released claim's owed wake to launch it with time alone", func() bool {
			if len(r.rt.launchesOf(c.Token)) >= 1 {
				return true
			}
			r.clock.advance(15 * time.Second)
			return false
		})
		if got := len(r.rt.launchesOf(c.Token)); got != 1 {
			t.Fatalf("%s had %d runtime launches after its owed wake, want 1", c.Token, got)
		}
		if n := openBackstopsOf(r, c); n != 0 {
			t.Fatalf("open backstops of %s's role after the wake = %d, want 0: the wake's check cancels it", c.Token, n)
		}
	})
}

// failedRelease boots a daemon over one implementer of an issue in implementing, idle in its pod,
// with an open resume of its role that no first turn stamped, as an earlier wake of the role left
// it, and has the database refuse the claim's release refusals times (refuseReleaseWithoutWork):
// the daemon replaces the pod under the claim, decides to release it, and the release's own
// transaction rolls back. Its daemon's probe interval is releaseRetryProbe. It answers the rig,
// the claim as seeded, and the lift of the refusal, once the claim's machine holds it released and
// the row still holds it in its pod with the resume open and no backstop armed.
func failedRelease(t *testing.T, refusals int) (*pauseDaemonRig, supervise.Claim, func()) {
	t.Helper()
	r := newPauseDaemonRig(t, func(cfg *config.Config) { cfg.ProbeInterval = releaseRetryProbe })
	issue := r.issue(1)
	c := r.running(issue, claim.RoleImplementer, supervise.StateIdle)
	r.seed(r.root(issue, phase.Implementing), c)
	if _, err := r.pool.Exec(r.ctx, `insert into pod_resumes (release_id, project, issue, role, claim, kind, at)
		values (0, $1, $2, $3, $4, $5, $6)`, r.project, issue, string(c.Role), string(c.Token), pods.WakeChecks, r.clock.Now().Add(-time.Minute).UTC()); err != nil {
		t.Fatalf("seed the open resume an earlier wake of %s left: %v", c.Token, err)
	}
	lift := refuseReleaseWithoutWork(t, r, c.Token, refusals)
	r.boot()

	r.rt.Emit(runtime.Observation{Locator: *c.Locator, Kind: runtime.Gone, At: r.clock.Now(), Displaced: true, Detail: "update round replaced issue pod"})
	testwait.Eventually(t, "the release the database refused to be owed", func() bool {
		return len(storeLines(r, owedWriteFailedLine, c.Token, releaseWithoutWorkStore)) == 1
	})
	if got := r.claim(c.Token); !got.Released() || got.Locator != nil {
		t.Fatalf("the machine's claim after the refused release = %s by %s with locator %+v, want it released with none",
			got.State, got.SuspendedBy, got.Locator)
	}
	if n := r.count(`select count(*) from claims where token = $1 and state <> $2 and locator is not null`,
		string(c.Token), string(supervise.StateSuspended)); n != 1 {
		t.Fatalf("rows of %s still in its pod after the refused release = %d, want 1: the release's transaction rolled back", c.Token, n)
	}
	if n := openResumesOf(r, c); n != 1 {
		t.Fatalf("open resumes of %s's role after the refused release = %d, want the seeded one", c.Token, n)
	}
	if n := openBackstopsOf(r, c); n != 0 {
		t.Fatalf("open backstops of %s's role after the refused release = %d, want 0", c.Token, n)
	}
	return r, c, lift
}

// refuseReleaseWithoutWork makes the rig's database refuse the first refusals writes of token's
// claim row as released: a trigger on claims raises a serialization failure (SQLSTATE 40001), which
// the claim-write rule owes (supervise.SortClaimWriteFailure), so the release's own transaction
// (workflowRuntime.releaseWithoutWorkTx) rolls back whole and the machine owes it. The trigger
// counts on a sequence, which no rollback takes back, so every later write goes through. It answers
// the lift that drops the trigger, its function and its sequence, which a cleanup runs again for a
// test that ends before it lifts them.
func refuseReleaseWithoutWork(t *testing.T, r *pauseDaemonRig, token claim.Token, refusals int) (lift func()) {
	t.Helper()
	for _, statement := range []string{
		`create sequence refused_releases_without_work`,
		fmt.Sprintf(`create function refuse_release_without_work() returns trigger language plpgsql as $$
		begin
			if new.token = '%s' and new.state = '%s' and new.suspended_by = '%s' then
				if nextval('refused_releases_without_work') <= %d then
					raise exception using errcode = '40001', message = 'the release of a claim with no work did not commit';
				end if;
			end if;
			return new;
		end $$`, strings.ReplaceAll(string(token), "'", "''"), supervise.StateSuspended, supervise.SuspendedByReleased, refusals),
		`create trigger refuse_release_without_work before insert or update on claims
			for each row execute function refuse_release_without_work()`,
	} {
		if _, err := r.pool.Exec(r.ctx, statement); err != nil {
			t.Fatalf("refuse the release of %s: %v", token, err)
		}
	}
	return dropOnLift(t, fmt.Sprintf("the refusal of %s's release", token), r, []string{
		`drop trigger if exists refuse_release_without_work on claims`,
		`drop function if exists refuse_release_without_work()`,
		`drop sequence if exists refused_releases_without_work`,
	})
}

// refuseBackstopCancel makes the rig's database refuse every delete of an open backstop of c's
// role, as the transaction of the daemon's check of a released claim's message wake makes one
// (store.MayWakeReleasedMessage, CancelPodBackstops), so the check fails. It answers the restore
// that drops the trigger and its function, which a cleanup runs again for a test that ends before
// it restores them.
func refuseBackstopCancel(t *testing.T, r *pauseDaemonRig, c supervise.Claim) (restore func()) {
	t.Helper()
	for _, statement := range []string{
		`create function refuse_backstop_cancel() returns trigger language plpgsql as $$
		begin
			raise exception using errcode = '40001', message = 'the cancel of the role''s backstop did not commit';
		end $$`,
		fmt.Sprintf(`create trigger refuse_backstop_cancel before delete on pod_wake_backstops
			for each row when (old.issue = '%s' and old.role = '%s') execute function refuse_backstop_cancel()`,
			strings.ReplaceAll(c.Issue, "'", "''"), c.Role),
	} {
		if _, err := r.pool.Exec(r.ctx, statement); err != nil {
			t.Fatalf("refuse the cancel of %s's backstop: %v", c.Token, err)
		}
	}
	return dropOnLift(t, fmt.Sprintf("the refusal of the cancel of %s's backstop", c.Token), r, []string{
		`drop trigger if exists refuse_backstop_cancel on pod_wake_backstops`,
		`drop function if exists refuse_backstop_cancel()`,
	})
}

// dropOnLift answers a lift that runs drops, statements that each remove a fault a test made on its
// rig's database, and registers a cleanup that runs them again for a test that ends first; what
// names the fault on the failure's line.
func dropOnLift(t *testing.T, what string, r *pauseDaemonRig, drops []string) func() {
	t.Helper()
	drop := func() error {
		for _, statement := range drops {
			if _, err := r.pool.Exec(r.ctx, statement); err != nil {
				return err
			}
		}
		return nil
	}
	t.Cleanup(func() {
		if err := drop(); err != nil {
			t.Errorf("lift %s: %v", what, err)
		}
	})
	return func() {
		t.Helper()
		if err := drop(); err != nil {
			t.Fatalf("lift %s: %v", what, err)
		}
	}
}

// openResumesOf is the number of c's resumes on its issue that no first turn stamped and nothing
// closed.
func openResumesOf(r *pauseDaemonRig, c supervise.Claim) int {
	r.t.Helper()
	return r.count(`select count(*) from pod_resumes where project = $1 and issue = $2 and claim = $3
		and first_turn_at is null and closed_at is null`, r.project, c.Issue, string(c.Token))
}

// openBackstopsOf is the number of c's role's backstops on its issue that have not fired.
func openBackstopsOf(r *pauseDaemonRig, c supervise.Claim) int {
	r.t.Helper()
	return r.count(`select count(*) from pod_wake_backstops where project = $1 and issue = $2 and role = $3 and not fired`,
		r.project, c.Issue, string(c.Role))
}

// storeLines is the lines of msg naming token as their claim and store as their store call, as the
// lines of an owed claim write and of its repair name it.
func storeLines(r *pauseDaemonRig, msg string, token claim.Token, store string) []map[string]any {
	var of []map[string]any
	for _, line := range r.linesOf(msg, token) {
		if line["store"] == store {
			of = append(of, line)
		}
	}
	return of
}
