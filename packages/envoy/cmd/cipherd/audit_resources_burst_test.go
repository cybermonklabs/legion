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
	"github.com/sjawhar/envoy/internal/testwait"
)

// auditBurst is a deterministic admitted load, not a new production concurrency limit. Three
// real closed-period grant-log reads occupy each broker's work connections. The relay stops
// reading their answers before their bodies so the actual backends block in ClientWrite. A
// bounded, real exporter FETCH uses the fourth connection. AwaitFourActive reads the actual
// backend states; failure to observe all eight active is a failed proof, never an assumption.
type auditBurst struct {
	t            *testing.T
	ctx          context.Context
	db           *pgx.Conn
	relays       []*pgrelay.Relay
	Since, Until time.Time
	Fixture      auditPublished
	release      chan struct{}
	once         sync.Once
	stops        []func()
	done         chan int
	launched     atomic.Int32
	maintain     atomic.Bool
	cancel       context.CancelFunc
	workers      sync.WaitGroup
	bad          atomic.Int32
	Active       []int
}

func startAuditBurst(t *testing.T, ctx context.Context, admin *pgx.Conn, relays []*pgrelay.Relay, read func(context.Context, int, time.Time, time.Time) int) *auditBurst {
	t.Helper()
	b := &auditBurst{t: t, ctx: ctx, relays: relays, Since: time.Now().Add(-3 * time.Hour).Truncate(time.Second), release: make(chan struct{}), done: make(chan int, len(relays)*3), Active: make([]int, len(relays))}
	b.Until = b.Since.Add(time.Minute)
	ctx, b.cancel = context.WithCancel(ctx)
	b.ctx = ctx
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
	conn, e := pgx.ConnectConfig(ctx, admin.Config().Copy())
	if e != nil {
		t.Fatal(e)
	}
	b.db = conn
	for slot, relay := range relays {
		var logs, fills atomic.Int32
		b.stops = append(b.stops, relay.Steer(func(s pgrelay.StatementStart) pgrelay.Steering {
			q := sourceSQL(s.SQL)
			if resourceLogSQL(q) && logs.Add(1) <= 3 {
				return pgrelay.Steering{HoldAnswer: b.release}
			}
			if strings.HasPrefix(q, "fetch forward 16 from audit_projection_v1") && fills.Add(1) == 1 {
				// Wait for the normal exporter round. Starting these readers a minute earlier would
				// measure a harness-induced wait instead of the admitted concurrent fill.
				b.launched.Add(3)
				for range 3 {
					b.workers.Add(1)
					go func(slot int) {
						defer b.workers.Done()
						b.done <- read(ctx, slot, b.Since, b.Until)
						if !b.maintain.Load() {
							return
						}
						ticker := time.NewTicker(600 * time.Millisecond)
						defer ticker.Stop()
						for {
							select {
							case <-ctx.Done():
								return
							case <-ticker.C:
							}
							status := read(ctx, slot, b.Since, b.Until)
							if status != 200 && ctx.Err() == nil {
								b.bad.Add(1)
							}
						}
					}(slot)
				}
				return pgrelay.Steering{HoldAnswer: b.release}
			}
			return pgrelay.Steering{}
		}))
	}
	t.Cleanup(b.StopLoad)
	return b
}
func (b *auditBurst) AwaitFourActive() bool {
	b.t.Helper()
	active, err := b.awaitFourActive()
	if err != nil {
		b.t.Fatal(err)
	}
	return active
}

// awaitFourActive is AwaitFourActive for a goroutine other than the test's: a failed read of the
// backends' states ends the wait and is its error, never a failed t.
func (b *auditBurst) awaitFourActive() (bool, error) {
	var err error
	active := testwait.Holds(testwait.Bounded(b.t, 3*time.Minute, time.Second), 100*time.Millisecond, func() bool {
		all := true
		for slot, relay := range b.relays {
			var pids []int32
			for _, c := range relay.Connections() {
				if c.PID != 0 && !c.Cancel {
					pids = append(pids, int32(c.PID))
				}
			}
			if e := b.db.QueryRow(b.ctx, `select count(*) from pg_stat_activity where pid=any($1) and state='active' and (query like '%left join enrollments e on e.id = a.enrollment_id%' or query like 'fetch %audit_projection_v1%')`, pids).Scan(&b.Active[slot]); e != nil {
				err = e
				return true
			}
			all = all && b.Active[slot] == 4
		}
		return all
	})
	return active && err == nil, err
}
func (b *auditBurst) Release() {
	b.once.Do(func() {
		close(b.release)
		for _, s := range b.stops {
			s()
		}
		_ = b.db.Close(context.Background())
	})
}
func (b *auditBurst) Statuses() []int {
	b.t.Helper()
	n := int(b.launched.Load())
	out := make([]int, 0, n)
	for range n {
		out = append(out, testwait.Receive(b.t, "admitted grant-log answer", b.done))
	}
	return out
}

// statusesReceived is Statuses for a goroutine other than the test's: it answers the answers that
// came before the test binary's give-up moment, and an error when one did not.
func (b *auditBurst) statusesReceived() ([]int, error) {
	n := int(b.launched.Load())
	out := make([]int, 0, n)
	for range n {
		status, ok := testwait.Received(b.t, b.done)
		if !ok {
			return out, errors.New("gave up waiting for an admitted grant-log answer")
		}
		out = append(out, status)
	}
	return out, nil
}

// Maintain keeps three real readers per broker running after the initial four-active
// observation. Each worker starts at most one request per 600ms, within the account's admitted
// five-per-second rate and burst20. StopLoad ends those readers after the measured drain.
func (b *auditBurst) Maintain() { b.maintain.Store(true) }
func (b *auditBurst) StopLoad() { b.Release(); b.cancel(); b.workers.Wait() }
func resourceLogSQL(sql string) bool {
	return strings.Contains(sourceSQL(sql), "left join enrollments e on e.id = a.enrollment_id")
}
