package admit

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// TestNoAdmissionPassSendsTheOwedEntryOfAnArchitectAStopFenced covers the upgrade's carried stop of a root's
// architect (claims.stopped_start_row): the conversion leaves the claim queued and removes the start the stop
// outlived, so the architect is behind its phases row's entry. A start the pass writes for that entry sits above the
// stop's row, and the outbox's delivery of it would lift the stop: the resend is no authority to do that.
func TestNoAdmissionPassSendsTheOwedEntryOfAnArchitectAStopFenced(t *testing.T) {
	t.Parallel()
	for _, by := range []struct {
		name  string
		apply func(t *testing.T, pool *pgxpool.Pool, admission *Admission)
	}{
		{name: "the boot's pass", apply: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			t.Helper()
			if _, err := applyRankedFact(t, context.Background(), pool, "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1},
				engineStub{}, admission); err != nil {
				t.Fatalf("apply the boot: %v", err)
			}
		}},
		{name: "the entry sweep", apply: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			t.Helper()
			applySweep(t, pool, admission, "stop-fence-sweep")
		}},
		{name: "a controller tick's pass", apply: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			t.Helper()
			tick(t, pool, admission, "stop-fence-tick")
		}},
	} {
		for _, tc := range []struct {
			name    string
			stop    bool
			handed  bool
			sends   bool
			owesNow bool
		}{
			{name: "a stop fenced the architect", stop: true},
			{name: "a start was handed over after the stop", stop: true, handed: true, sends: true, owesNow: true},
			{name: "control: no stop", sends: true, owesNow: true},
		} {
			t.Run(by.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				pool := migratedPool(t)
				admission := quiet(t, 1)
				const root = "LEGION-860"
				fixture := architectSweepRoot(root)
				fixture.state = supervise.StateQueued
				seedArchitectSweepRoot(t, pool, fixture)
				project, err := claim.ProjectToken(testProject)
				if err != nil {
					t.Fatal(err)
				}
				token, err := claim.NewToken(project, root, claim.RoleArchitect)
				if err != nil {
					t.Fatal(err)
				}
				var stop int64
				if tc.stop {
					if err := pool.QueryRow(context.Background(), `update claims set stopped_start_row = nextval(pg_get_serial_sequence('outbox', 'id'))
						where token = $1 returning stopped_start_row`, string(token)).Scan(&stop); err != nil {
						t.Fatalf("record a stop of %s above every outbox row: %v", token, err)
					}
				}
				if tc.handed {
					if _, err := pool.Exec(context.Background(), `update claims set last_start_row = stopped_start_row + 1 where token = $1`,
						string(token)); err != nil {
						t.Fatalf("hand %s a start after its stop: %v", token, err)
					}
				}
				owes, err := admissionOwesEntryWork(t, pool, admission)
				if err != nil {
					t.Fatalf("read whether the sweep owes entry work: %v", err)
				}
				if owes != tc.owesNow {
					t.Errorf("the entry sweep's gate owes work = %t with the architect's stop at row %d, want %t", owes, stop, tc.owesNow)
				}

				by.apply(t, pool, admission)

				var sent []convergeStart
				for _, start := range architectSweepStarts(t, pool, root) {
					if start.entry == seededEntry {
						sent = append(sent, start)
					}
				}
				if tc.sends && len(sent) != 1 {
					t.Fatalf("%s wrote the starts %+v of entry %d for %s's architect, want one: no stop fences it", by.name, sent, seededEntry, root)
				}
				if !tc.sends && len(sent) != 0 {
					t.Fatalf("%s wrote the starts %+v of entry %d for %s's architect, which the stop at row %d fences; want none: "+
						"a row above the stop's row lifts the stop when the outbox delivers it", by.name, sent, seededEntry, root, stop)
				}
				var stopped int64
				if err := pool.QueryRow(context.Background(), `select stopped_start_row from claims where token = $1`, string(token)).Scan(&stopped); err != nil {
					t.Fatalf("read the stop row of %s: %v", token, err)
				}
				if stopped != stop {
					t.Fatalf("the stop row of %s is %d after %s, want %d", token, stopped, by.name, stop)
				}
			})
		}
	}
}

func admissionOwesEntryWork(t *testing.T, pool *pgxpool.Pool, admission *Admission) (bool, error) {
	t.Helper()
	tx, err := pool.Begin(context.Background())
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	return admission.OwesEntryWork(context.Background(), tx)
}
