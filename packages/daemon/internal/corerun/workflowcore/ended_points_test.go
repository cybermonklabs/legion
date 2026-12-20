package workflowcore_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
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
// outboxread.LockReadable makes does (an id that is not an integer), since such a row may be one a
// newer build wrote and only that build knows what it means; and a row a lane has leased, which
// that lane's run finishes once it finds the obligation ended.
func TestAnEndedObligationDropsOnlyItsReadableUnleasedPoints(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	first := r.apply(report.Key, workflow.NewReport(0, report))
	var owed core.EffectID
	for _, effect := range workflowEffects(first.Effects) {
		if effect.Kind == workflow.EffectOweTask {
			owed = effect.ID
		}
	}
	if owed == 0 {
		t.Fatal("the report did not owe a task: the case's own premise")
	}
	readable := r.pointRowOf("work")
	unknownCrit := r.pointRowOf("alert")
	leased := r.pointRowOf("outage")
	var undecodable int64
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `update outbox set payload = payload || '{"crit":["probeKey"],"probeKey":1}'::jsonb where id = $1`, unknownCrit); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update outbox set lease_token = 'a lane''s lease', lease_until = now() + interval '1 hour' where id = $1`, leased); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lane)
			select kind, issue, jsonb_set(payload, '{id}', '1.5'), attempts, next_at, last_error, lane from outbox where id = $1 returning id`,
			readable).Scan(&undecodable)
	})
	kept := map[string]int64{"an unknown crit name": unknownCrit, "an id that is not an integer": undecodable, "a lane's lease": leased}
	before := map[int64]pointState{}
	for _, id := range kept {
		before[id] = r.pointState(id)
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
