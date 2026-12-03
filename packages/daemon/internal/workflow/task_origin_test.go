package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The origin must be explicit and must never be needed to decode the payload.
func TestEveryWorkflowTaskNamesTheOriginItsValueLogCarries(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, origin string
		queue        func(*testing.T) (*pgxpool.Pool, string)
	}{
		{"a phase transition", supervise.OriginPhaseStart, inLevelTester(func(ctx context.Context, tx pgx.Tx, e *Engine) error {
			return startTold(ctx, tx, e, resumeRuleIssue, claim.RoleTester, "Test the head.")
		})},
		{"the held phase's retry", supervise.OriginPhaseStart, inLevelTester(func(ctx context.Context, tx pgx.Tx, e *Engine) error {
			w, err := e.walk(ctx, tx, resumeRuleIssue)
			if err != nil {
				return err
			}
			return e.restart(ctx, tx, resumeRuleIssue, w, claim.RoleTester, func(Standing) string { return "Test it again." }, false)
		})},
		{"the fresh-session retry", supervise.OriginPhaseStart, inLevelTester(func(ctx context.Context, tx pgx.Tx, e *Engine) error {
			w, err := e.walk(ctx, tx, resumeRuleIssue)
			if err != nil {
				return err
			}
			return e.restart(ctx, tx, resumeRuleIssue, w, claim.RoleTester, func(Standing) string { return "Test it again in a new session." }, true)
		})},
		{"an owed entry", supervise.OriginPhaseStart, inLevelTester(func(ctx context.Context, tx pgx.Tx, e *Engine) error {
			return e.SendOwedEntry(ctx, tx, resumeRuleIssue, claim.RoleTester, record.PhaseRow{Issue: entryIssue, Role: claim.RoleTester,
				Entry: seededEntry, EntryTask: seededEntryTask})
		})},
		{"a promoted mid-phase worker", supervise.OriginPhaseStart, inLevelTester(func(ctx context.Context, tx pgx.Tx, e *Engine) error {
			_, err := e.StartPromotedWorker(ctx, tx, resumeRuleIssue, claim.RoleTester, false)
			return err
		})},
		{"a ready worker behind its entry", supervise.OriginPhaseStart, resumeOriginFixture(seededEntry-1, false)},
		{"a ready worker level with its entry", supervise.OriginResume, resumeOriginFixture(seededEntry, false)},
		{"the boot resumes a claim behind its entry", supervise.OriginPhaseStart, resumeOriginFixture(seededEntry-1, true)},
		{"the boot resumes a claim level with its entry", supervise.OriginResume, resumeOriginFixture(seededEntry, true)},
		{"the silence repair behind its entry", supervise.OriginSilence, silenceOriginFixture(silenceEntry - 1)},
		{"the silence repair level with its entry", supervise.OriginSilence, silenceOriginFixture(silenceEntry)},
		{"a CI settlement wake", supervise.OriginWake, func(t *testing.T) (*pgxpool.Pool, string) {
			r := newWakeRig(t)
			r.apply("settled", settlement("head1", "build"))
			return r.pool, entryIssue
		}},
		{"a backstop wake", supervise.OriginWake, func(t *testing.T) (*pgxpool.Pool, string) {
			r := newWakeRig(t)
			id := armBackstop(t, r.pool, claim.RoleImplementer, wakeAt.Add(-time.Minute))
			r.apply("backstop", intake.PodBackstopDue{ID: id, Issue: entryIssue, Role: claim.RoleImplementer})
			return r.pool, entryIssue
		}},
		{"a production check look", supervise.OriginCheckLook, func(t *testing.T) (*pgxpool.Pool, string) {
			return childCheckRig(t).pool, "LEGION-209"
		}},
		{"an answered root's resumed architect", supervise.OriginNotice, func(t *testing.T) (*pgxpool.Pool, string) {
			pool := migratedPool(t)
			root := awaitingRoot(3)
			root.HandedOver = true
			seedIssue(t, pool, root)
			resumeAnsweredRoot(t, pool, root)
			return pool, root.Key
		}},
		{"the retro of a closed root", supervise.OriginPhaseStart, func(t *testing.T) (*pgxpool.Pool, string) {
			r := newRetroRig(t)
			r.root(t, phase.Admitted)
			r.runTo(t, entryIssue, phase.Implementing)
			mark := r.mark(t)
			r.person(t, entryIssue, "done")
			assertOneRetroStart(t, r.pool, entryIssue, 1, mark)
			if _, err := r.pool.Exec(t.Context(), `delete from outbox where id <= $1`, mark); err != nil {
				t.Fatal(err)
			}
			return r.pool, entryIssue
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, key := tc.queue(t)
			assertStartOrigin(t, pool, key, tc.origin)
		})
	}
}

func assertStartOrigin(t *testing.T, pool *pgxpool.Pool, key, want string) {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select origin, payload ? 'origin' from outbox
		where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'`, key)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var count int
	for rows.Next() {
		var origin string
		var inPayload bool
		if err := rows.Scan(&origin, &inPayload); err != nil {
			t.Fatal(err)
		}
		if origin != want || inPayload {
			t.Errorf("%s: outbox.origin = %q, payload has origin = %t; want %q and false", key, origin, inPayload, want)
		}
		count++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("%s: %d start rows, want one", key, count)
	}
}

func inLevelTester(build func(context.Context, pgx.Tx, *Engine) error) func(*testing.T) (*pgxpool.Pool, string) {
	return func(t *testing.T) (*pgxpool.Pool, string) {
		pool := migratedPool(t)
		testerAtEntry(t, pool, seededEntry)
		e := testEngine(config.DesignGateRootIssues, nil)
		applyInTx(t, pool, e, func(ctx context.Context, tx pgx.Tx) error { return build(ctx, tx, e) })
		return pool, entryIssue
	}
}

func resumeOriginFixture(given int64, boot bool) func(*testing.T) (*pgxpool.Pool, string) {
	return func(t *testing.T) (*pgxpool.Pool, string) {
		pool := migratedPool(t)
		token := testerAtEntry(t, pool, given)
		e := testEngine(config.DesignGateRootIssues, nil)
		if boot {
			st := releaseStore(t, pool)
			c, found, err := st.ReadClaim(t.Context(), token)
			if err != nil || !found {
				t.Fatalf("read claim %s: found %t, %v", token, found, err)
			}
			c.State, c.SuspendedBy = supervise.StateSuspended, supervise.SuspendedByDaemon
			if err := st.PutClaim(t.Context(), c); err != nil {
				t.Fatal(err)
			}
			bootTester(t, pool, e)
		} else {
			readyTester(t, pool, e, 2)
		}
		return pool, entryIssue
	}
}

func silenceOriginFixture(given int64) func(*testing.T) (*pgxpool.Pool, string) {
	return func(t *testing.T) (*pgxpool.Pool, string) {
		pool := migratedPool(t)
		rec := aSilentTester()
		rec.given = given
		seedSilence(t, pool, rec)
		if err := applySilence(t, pool, testEngine(config.DesignGateRootIssues, nil), aSilenceOf(claim.RoleTester, 1)); err != nil {
			t.Fatal(err)
		}
		return pool, silenceIssue
	}
}
