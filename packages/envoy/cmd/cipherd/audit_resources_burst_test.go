//go:build multiprocess

package main

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// burstPages is how many real closed-period grant-log reads the burst sends each broker, and how
// many page reads' answers it holds there at most.
const burstPages = 3

// auditBurst is a deterministic admitted load, not a new production concurrency limit. Once the
// exporter's per-row fill of the burst's own 8-MiB fixture row sends its first FETCH (the row is
// above the run bound, so it leaves its run for that fill), the relay holds that FETCH's answer
// and the answers of the next burstPages grant-log page reads before their bodies, so the actual
// backends block in ClientWrite, and the burst sends burstPages real closed-period reads of its
// own to each broker. A page read that started before that FETCH, from a load beside the burst, is
// never held. At most the bound's pages build at once, so the answers held are the bound's pages'
// (or burstPages', when fewer); a burst read past the bound waits for a place and may be refused
// with the refusal page-bound-refusal accepts. AwaitActive first requires every relay's whole
// burst to have launched, then reads the actual backend states, a run's FETCH counting as export
// work too, and waits for ActiveWanted of them in each broker: failure is never an assumption.
type auditBurst struct {
	t            *testing.T
	ctx          context.Context
	db           *pgx.Conn
	relays       []*pgrelay.Relay
	Since, Until time.Time
	Fixture      auditPublished
	release      chan struct{}
	once         sync.Once
	launchMu     sync.Mutex
	stops        []func()
	done         chan pageAnswer
	launched     atomic.Int32
	cancel       context.CancelFunc
	workers      sync.WaitGroup
	Active       []int
	ActiveWanted int
}

func startAuditBurst(t *testing.T, ctx context.Context, admin *pgx.Conn, relays []*pgrelay.Relay, bound int, read func(context.Context, int, time.Time, time.Time) pageAnswer) *auditBurst {
	t.Helper()
	b := &auditBurst{t: t, ctx: ctx, relays: relays, Since: time.Now().Add(-3 * time.Hour).Truncate(time.Second), release: make(chan struct{}), done: make(chan pageAnswer, len(relays)*burstPages), Active: make([]int, len(relays)), ActiveWanted: min(bound+1, store.WorkPoolSize)}
	b.Until = b.Since.Add(time.Minute)
	ctx, b.cancel = context.WithCancel(ctx)
	b.ctx = ctx
	conn, e := pgx.ConnectConfig(ctx, admin.Config().Copy())
	if e != nil {
		b.cancel()
		t.Fatal(e)
	}
	b.db = conn
	t.Cleanup(b.StopLoad)
	for slot, relay := range relays {
		var logs, fills atomic.Int32
		var armed atomic.Bool
		b.stops = append(b.stops, relay.Steer(func(s pgrelay.StatementStart) pgrelay.Steering {
			// Steer may already have copied this callback when Release removes it. Serialize
			// launches with Release so setup failure cannot race workers.Wait with a late Add.
			b.launchMu.Lock()
			defer b.launchMu.Unlock()
			select {
			case <-b.release:
				return pgrelay.Steering{}
			default:
			}
			q := sourceSQL(s.SQL)
			if resourceLogSQL(q) && armed.Load() && logs.Add(1) <= burstPages {
				return pgrelay.Steering{HoldAnswer: b.release}
			}
			if strings.HasPrefix(q, "fetch forward 16 from audit_projection_v1") && fills.Add(1) == 1 {
				armed.Store(true)
				// Wait for the normal exporter round. Starting these readers a minute earlier would
				// measure a harness-induced wait instead of the admitted concurrent fill.
				for range burstPages {
					b.workers.Add(1)
					go func(slot int) {
						defer b.workers.Done()
						b.done <- read(ctx, slot, b.Since, b.Until)
					}(slot)
				}
				b.launched.Add(burstPages)
				return pgrelay.Steering{HoldAnswer: b.release}
			}
			return pgrelay.Steering{}
		}))
	}
	// Install every relay's callback before the fixture can reach an exporter.
	var generation uuid.UUID
	var xid string
	if err := admin.QueryRow(ctx, `insert into audit(at,kind,actor,detail) values($1,'audit.resource.fixture','fixture',jsonb_build_object('wide',repeat('w',8*1024*1024))) returning source_generation,id,at,xact_id::text`, b.Since.Add(time.Second)).Scan(&generation, &b.Fixture.Identity.AuditID, &b.Fixture.Identity.At, &xid); err != nil {
		t.Fatal(err)
	}
	x, e := strconv.ParseUint(xid, 10, 64)
	if e != nil {
		t.Fatal(e)
	}
	b.Fixture.Identity.SourceGeneration = [16]byte(generation)
	b.Fixture.Cursor = audit.Cursor{Generation: audit.SourceGeneration(generation), Phase: audit.CursorXact, XactID: x, AuditID: b.Fixture.Identity.AuditID}
	b.Fixture.Kind = "audit.resource.fixture"
	actor := "fixture"
	b.Fixture.Actor = &actor
	return b
}
func (b *auditBurst) AwaitActive() bool {
	b.t.Helper()
	active, err := b.awaitActive()
	if err != nil {
		b.t.Fatal(err)
	}
	return active
}

// awaitActive is AwaitActive for a goroutine other than the test's: a failed read of the
// backends' states ends the wait and is its error, never a failed t.
func (b *auditBurst) awaitActive() (bool, error) {
	var err error
	active := testwait.Holds(testwait.Bounded(b.t, 3*time.Minute, time.Second), 100*time.Millisecond, func() bool {
		var ready bool
		ready, err = b.activeNow()
		return ready || err != nil
	})
	return active && err == nil, err
}

// activeNow takes one readiness sample. Unrelated pages or run FETCHes can supply the backend
// count, so each relay's first fill must also have launched its whole burst before it is ready.
func (b *auditBurst) activeNow() (bool, error) {
	all := int(b.launched.Load()) == len(b.relays)*burstPages
	for slot, relay := range b.relays {
		var pids []int32
		for _, c := range relay.Connections() {
			if c.PID != 0 && !c.Cancel {
				pids = append(pids, int32(c.PID))
			}
		}
		if err := b.db.QueryRow(b.ctx, `select count(*) from pg_stat_activity where pid=any($1) and state='active' and (query like $2 or query like 'fetch %audit_projection_v1%' or query like 'fetch %audit_projection_run_v1%')`, pids, grantLogPageSQLPrefix+"%").Scan(&b.Active[slot]); err != nil {
			return false, err
		}
		all = all && b.Active[slot] >= b.ActiveWanted
	}
	return all, nil
}
func (b *auditBurst) Release() {
	b.once.Do(func() {
		b.launchMu.Lock()
		defer b.launchMu.Unlock()
		close(b.release)
		for _, s := range b.stops {
			s()
		}
		_ = b.db.Close(context.Background())
	})
}
func (b *auditBurst) Answers() []pageAnswer {
	b.t.Helper()
	out, err := b.answersReceived()
	if err != nil {
		b.t.Fatal(err)
	}
	return out
}

// answersReceived is Answers for a goroutine other than the test's: it requires every broker's
// whole burst, then receives every answer before the test binary's give-up moment.
func (b *auditBurst) answersReceived() ([]pageAnswer, error) {
	n := len(b.relays) * burstPages
	if int(b.launched.Load()) != n {
		return nil, errors.New("not every broker launched its whole admitted grant-log burst")
	}
	out := make([]pageAnswer, 0, n)
	for range n {
		answer, ok := testwait.Received(b.t, b.done)
		if !ok {
			return out, errors.New("gave up waiting for an admitted grant-log answer")
		}
		out = append(out, answer)
	}
	return out, nil
}

// StopLoad lets the held readers go and ends any still running, once the test is done with them.
func (b *auditBurst) StopLoad() { b.Release(); b.cancel(); b.workers.Wait() }

// grantLogPageSQLPrefix is how the one read behind GET /v1/grant-log, store.readGrantLog, begins,
// in the text the server and pg_stat_activity hold. Its facts join (grantLogFactsJoins) is not the
// page's alone: AppendAudit's own facts read, projectFactsQuery, carries the same join for every
// audit row a request writes, so a matcher of that join takes a request's audit write for a page.
const grantLogPageSQLPrefix = "select a.id, a.at, a.kind, a.actor,"

// resourceLogSQL reports whether a statement the relay recorded is a grant-log page's read: it
// begins as store.readGrantLog does, reads the audit table as a with the facts join beside it, and
// ends in that read's id order and page limit. projectFactsQuery, the same join over the keys of the
// rows AppendAudit is about to write, begins with the join's columns, reads no audit table as a
// and ends in its keys' order with no limit.
func resourceLogSQL(sql string) bool {
	q := sourceSQL(sql)
	return strings.HasPrefix(q, grantLogPageSQLPrefix) &&
		strings.Contains(q, " from audit a left join enrollments e on e.id = a.enrollment_id ") &&
		strings.HasSuffix(q, " order by a.id limit $4")
}
