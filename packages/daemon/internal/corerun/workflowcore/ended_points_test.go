package workflowcore_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
)

// pointState is one core_point row as the outbox stores it: what a statement that leaves the row
// alone must leave as it is.
type pointState struct {
	present    bool
	payload    string
	attempts   int
	nextAt     time.Time
	lastError  string
	leaseToken string
	leaseUntil *time.Time
	lane       *string
}

func (s pointState) String() string {
	if !s.present {
		return "gone"
	}
	lane := "none"
	if s.lane != nil {
		lane = *s.lane
	}
	return fmt.Sprintf("payload %s, attempts %d, next_at %s, last_error %q, lease_token %q, lease_until %v, lane %s",
		s.payload, s.attempts, s.nextAt.Format(time.RFC3339Nano), s.lastError, s.leaseToken, s.leaseUntil, lane)
}

func (s pointState) equal(o pointState) bool {
	sameTime := func(a, b *time.Time) bool { return (a == nil) == (b == nil) && (a == nil || a.Equal(*b)) }
	sameLane := func(a, b *string) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }
	return s.present == o.present && s.payload == o.payload && s.attempts == o.attempts && s.nextAt.Equal(o.nextAt) &&
		s.lastError == o.lastError && s.leaseToken == o.leaseToken && sameTime(s.leaseUntil, o.leaseUntil) && sameLane(s.lane, o.lane)
}

// pointState is the stored state of the outbox row id.
func (r *rig) pointState(id int64) pointState {
	r.t.Helper()
	s := pointState{present: true}
	err := r.pool.QueryRow(r.t.Context(), `select payload::text, attempts, next_at, last_error, lease_token, lease_until, lane
		from outbox where id = $1`, id).Scan(&s.payload, &s.attempts, &s.nextAt, &s.lastError, &s.leaseToken, &s.leaseUntil, &s.lane)
	if errors.Is(err, pgx.ErrNoRows) {
		return pointState{}
	}
	if err != nil {
		r.t.Fatal(err)
	}
	return s
}

// pointRowOf is the id of the core_point row of the issue that carries point.
func (r *rig) pointRowOf(point string) int64 {
	r.t.Helper()
	var id int64
	if err := r.pool.QueryRow(r.t.Context(), `select id from outbox where kind = 'core_point' and issue = $1 and payload->>'point' = $2`,
		issueKey, point).Scan(&id); err != nil {
		r.t.Fatalf("read the %s point's row: %v", point, err)
	}
	return id
}

// An obligation that ends drops, in the apply that ends it, each of its core_point rows this build
// reads and no lane has leased, as the save of its composed state has always done
// (record.Store.DropEndedCorePoints). It leaves the rest as they stand: a row this build cannot
// read, whether the predicate of readable rows refuses it (an unknown crit name) or only the decode
// outboxread.LockReadable makes does (an id that is not an integer). It also keeps
// a row a lane has leased and a readable row on another issue, even if that
// other row's payload claims the same obligation.
func TestAnEndedObligationDropsOnlyItsReadableUnleasedPoints(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	owed := r.owedByReport(report)
	seedOtherTree(t, r)
	readable := r.pointRowOf("work")
	unknownCrit := r.pointRowOf("alert")
	leased := r.pointRowOf("outage")
	var undecodable, otherIssue int64
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `update outbox set payload = payload || '{"crit":["probeKey"],"probeKey":1}'::jsonb where id = $1`, unknownCrit); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update outbox set lease_token = 'a lane''s lease', lease_until = now() + interval '1 hour' where id = $1`, leased); err != nil {
			return err
		}
		// Match the ended obligation and keep a valid payload, but put the row on
		// another issue. Cleanup must not select it even under the exclusive barrier.
		if err := tx.QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lane)
			select kind, $2, jsonb_set(payload, '{id}', '1000000'), attempts, next_at, last_error, lane from outbox where id = $1 returning id`,
			readable, otherTreeIssue).Scan(&otherIssue); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lane)
			select kind, issue, jsonb_set(payload, '{id}', '1.5'), attempts, next_at, last_error, lane from outbox where id = $1 returning id`,
			readable).Scan(&undecodable)
	})
	kept := map[string]int64{
		"an unknown crit name": unknownCrit, "an id that is not an integer": undecodable,
		"a lane's lease": leased, "the same obligation on another issue": otherIssue,
	}
	before := map[int64]pointState{}
	for _, id := range kept {
		before[id] = r.pointState(id)
		if !before[id].present {
			t.Fatalf("the preserved point fixture did not insert row %d", id)
		}
	}

	r.apply("delivered", workflow.NewDelivered(0, owed))

	if got := r.pointState(readable); got.present {
		t.Errorf("the ended obligation's readable, unleased work point is %s after the apply that ended it, want it gone", got)
	}
	for why, id := range kept {
		if after := r.pointState(id); !after.equal(before[id]) {
			t.Errorf("the point row with %s was %s and is %s after the apply that ended its obligation, want it unchanged", why, before[id], after)
		}
	}
}

// owedByReport applies the planned report and answers the task it owes.
func (r *rig) owedByReport(report workflow.Report) core.EffectID {
	r.t.Helper()
	first := r.apply(report.Key, workflow.NewReport(0, report))
	for _, effect := range workflowEffects(first.Effects) {
		if effect.Kind == workflow.EffectOweTask {
			return effect.ID
		}
	}
	r.t.Fatal("the report did not owe a task: the case's own premise")
	return 0
}

// The drop of an ended obligation's points runs in the transaction that saves the obligation's end
// (SaveAt). A failure later in that save rolls the drop back with it: every point of the
// obligation, the readable unleased work point among them, is still in place as it was. The failure
// is planted as a trigger that refuses the save's last write, the update of the project's composed
// state, which SaveAt makes after the drop.
func TestARolledBackSaveKeepsEveryPointItsDropTook(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	owed := r.owedByReport(report)
	points := map[string]int64{"work": r.pointRowOf("work"), "alert": r.pointRowOf("alert"), "outage": r.pointRowOf("outage")}
	before := map[int64]pointState{}
	for _, id := range points {
		before[id] = r.pointState(id)
	}
	const planted = "planted: the save fails after its drop"
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `create function refuse_composed_save() returns trigger language plpgsql as $$
			begin raise exception '`+planted+`'; end $$;
			create trigger refuse_composed_save before update on core_obligation_tables
				for each row execute function refuse_composed_save()`)
		return err
	})

	_, err := r.runner().Apply(t.Context(), issueKey, "delivered", workflowcore.Event(issueKey, workflow.NewDelivered(0, owed)))
	if err == nil || !strings.Contains(err.Error(), planted) {
		t.Fatalf("the apply that ends the obligation answered %v, want the planted failure of its save", err)
	}
	for point, id := range points {
		if after := r.pointState(id); !after.equal(before[id]) {
			t.Errorf("the %s point was %s and is %s after a save that rolled back, want it unchanged", point, before[id], after)
		}
	}
}
