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

// auditBurst is a deterministic admitted load, not a new production concurrency limit.
// startAuditBurst installs each relay's hook before it inserts the burst's own 8-MiB fixture row.
// Once the exporter's per-row fill of that row sends its first FETCH through a relay (the row is
// above the run bound, so it leaves its run for that fill), that relay's hook arms: the relay holds
// that FETCH's answer and the answers of the next burstPages grant-log page reads before their
// bodies, so the actual backends block in ClientWrite, and the burst sends burstPages real
// closed-period reads of its own to that relay's broker. A page read that started before that
// FETCH, from a load beside the burst, is never held. At most the bound's pages build at once, so
// the answers held are the bound's pages' (or burstPages', when fewer); a burst read past the bound
// waits for a place and may be refused with the refusal page-bound-refusal accepts. AwaitActive
// waits until, in each broker, its own relay has armed and ActiveWanted of the actual backends are
// active, a run's FETCH counting as export work too: an active count alone is no proof of the
// burst, since the page load beside it and unrelated FETCHes reach that count in a broker whose
// relay never armed. Failure to observe them is a failed proof, never an assumption.
type auditBurst struct {
	t      *testing.T
	ctx    context.Context
	db     *pgx.Conn
	relays []*pgrelay.Relay
	// Started is when startAuditBurst began, before it installed any hook or inserted the fixture
	// row: the start of the window the monitor's observation of the burst is judged from.
	Started      time.Time
	Since, Until time.Time
	Fixture      auditPublished
	release      chan struct{}
	once         sync.Once
	// launchMu orders a hook's launch with Release and a readiness observer's start with StopLoad's
	// cancel, so that no read is launched after Release and no observer starts after StopLoad began.
	launchMu sync.Mutex
	stops    []func()
	// steers is each relay's hook as Steer took it, in the relays' order: the function the relay
	// calls, also when it copied the hook before Release and calls it after.
	steers   []func(pgrelay.StatementStart) pgrelay.Steering
	done     chan pageAnswer
	launched atomic.Int32
	cancel   context.CancelFunc
	workers  sync.WaitGroup
	// observers counts the readiness observers (awaitActive) reading db, which StopLoad waits for
	// before it closes db.
	observers    sync.WaitGroup
	Active       []int
	ActiveWanted int
	// armed[slot] is set once relays[slot]'s hook arms: it holds that relay's first fill FETCH and
	// launches the burst's burstPages reads to that relay's broker.
	armed []atomic.Bool
}

// startAuditBurst starts a burst whose reads start as soon as a relay's hook arms.
func startAuditBurst(t *testing.T, ctx context.Context, admin *pgx.Conn, relays []*pgrelay.Relay, bound int, read func(context.Context, int, time.Time, time.Time) pageAnswer) *auditBurst {
	t.Helper()
	return startAuditBurstAfter(t, ctx, admin, relays, bound, read, nil)
}

// startFrozenAuditBurst starts a burst whose reads go to the real brokers at broker's build. Its
// reads wait until the real backfill has frozen the fixture row's facts and the brokers' own mark
// ticks have closed the burst's period: a strict page of a row with no frozen facts is refused, and
// so is a page of a period no mark has closed.
func startFrozenAuditBurst(t *testing.T, ctx context.Context, admin *pgx.Conn, broker, dsn string, relays []*pgrelay.Relay, bound int, read func(context.Context, int, time.Time, time.Time) pageAnswer) *auditBurst {
	t.Helper()
	return startAuditBurstAfter(t, ctx, admin, relays, bound, read, func(until time.Time) {
		if !bfrRunCommand(t, broker, dsn, []string{"audit-facts", "backfill"}).complete(-1) {
			t.Fatal("UNKNOWN: the real backfill did not complete before the burst's grant-log reads")
		}
		awaitGrantLogPeriodClosed(t, dsn, until)
	})
}

// startAuditBurstAfter installs every relay's hook before it inserts the fixture row, so no
// exporter's fill of that row precedes its relay's hook: a fill made before the hook is never held,
// and once that fill's broker confirms the row, no exporter fills it again for that relay's hook to
// arm on. prepare, when not nil, runs once the fixture row has committed, with the burst's period
// end, and no read starts before it returns.
func startAuditBurstAfter(t *testing.T, ctx context.Context, admin *pgx.Conn, relays []*pgrelay.Relay, bound int, read func(context.Context, int, time.Time, time.Time) pageAnswer, prepare func(until time.Time)) *auditBurst {
	t.Helper()
	b := &auditBurst{Started: time.Now(), t: t, ctx: ctx, relays: relays, Since: time.Now().Add(-3 * time.Hour).Truncate(time.Second), release: make(chan struct{}), done: make(chan pageAnswer, len(relays)*burstPages), Active: make([]int, len(relays)), ActiveWanted: min(bound+1, store.WorkPoolSize), armed: make([]atomic.Bool, len(relays))}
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
	prepared := make(chan struct{})
	for slot, relay := range relays {
		var logs, fills atomic.Int32
		armed := &b.armed[slot]
		steer := func(s pgrelay.StatementStart) pgrelay.Steering {
			// Steer may already have copied this callback when Release removes it. Serialize
			// launches with Release so StopLoad cannot race workers.Wait with a late Add.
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
				b.launched.Add(burstPages)
				for range burstPages {
					b.workers.Add(1)
					go func(slot int) {
						defer b.workers.Done()
						select {
						case <-prepared:
							b.done <- read(ctx, slot, b.Since, b.Until)
						case <-ctx.Done():
						}
					}(slot)
				}
				return pgrelay.Steering{HoldAnswer: b.release}
			}
			return pgrelay.Steering{}
		}
		b.steers = append(b.steers, steer)
		b.stops = append(b.stops, relay.Steer(steer))
	}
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
	// Keep the hooks and fixture publication above in place. Only the page reads wait for
	// prepare; the exporter's fill still arms each hook on its normal round.
	if prepare != nil {
		prepare(b.Until)
	}
	close(prepared)
	return b
}

// observeDeadline is the one deadline of an observation of the burst: three minutes from now, or a
// second before the test binary's deadline when that is sooner. awaitActive waits for readiness by
// it, and observeBurst's wait for the monitor uses what readiness left of it.
func (b *auditBurst) observeDeadline() time.Time {
	return time.Now().Add(testwait.Bounded(b.t, 3*time.Minute, time.Second))
}
func (b *auditBurst) AwaitActive() bool {
	b.t.Helper()
	active, err := b.awaitActive(b.observeDeadline())
	if err != nil {
		b.t.Fatal(err)
	}
	return active
}

// awaitActive is AwaitActive for a goroutine other than the test's, waiting until deadline: a
// failed read of the backends' states ends the wait and is its error, never a failed t. A broker is
// ready only once its own relay has armed and ActiveWanted of its backends are active. The count
// alone does not show the broker's held fill of the fixture row: the page load beside the burst
// keeps the bound's pages building in every broker, so one more FETCH of any kind reaches the
// count in a broker whose relay never armed, and the release then lets another broker confirm the
// fixture row before that broker ever fills it. It reads db as one of the burst's observers: it
// starts only while the burst's context is live, checked under launchMu, where StopLoad cancels
// that context, and otherwise answers the context's error without reading.
func (b *auditBurst) awaitActive(deadline time.Time) (bool, error) {
	b.launchMu.Lock()
	if err := b.ctx.Err(); err != nil {
		b.launchMu.Unlock()
		return false, err
	}
	b.observers.Add(1)
	b.launchMu.Unlock()
	defer b.observers.Done()
	var err error
	active := testwait.Holds(time.Until(deadline), 100*time.Millisecond, func() bool {
		var ready bool
		ready, err = b.activeNow()
		return ready || err != nil
	})
	return active && err == nil, err
}

// activeNow takes one readiness sample: every relay must have armed, and each broker must have
// ActiveWanted active work backends, each counted by the class of its own sampled query
// (backendWorkClass) and only under the PID of one of its relay connections open at the sample
// (openRelayPIDs), as the monitor's observation counts them: a PID another broker's backend took
// after this broker's connection closed counts none. Unrelated pages and run FETCHes can supply
// the count alone.
func (b *auditBurst) activeNow() (bool, error) {
	all := true
	for slot, relay := range b.relays {
		pids := openRelayPIDs(relay.Connections())
		rows, err := b.db.Query(b.ctx, `select left(query,64) from pg_stat_activity where pid=any($1) and state='active'`, pids)
		if err != nil {
			return false, err
		}
		queries, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return false, err
		}
		b.Active[slot] = 0
		for _, q := range queries {
			if backendWorkClass(q) != "other" {
				b.Active[slot]++
			}
		}
		all = all && b.armed[slot].Load() && b.Active[slot] >= b.ActiveWanted
	}
	return all, nil
}

// openRelayPIDs answers the backend PIDs of conns that carry a session, not a cancel request, and
// are still open, in conns' order.
func openRelayPIDs(conns []pgrelay.Connection) []int32 {
	var pids []int32
	for _, c := range conns {
		if c.PID != 0 && !c.Cancel && c.Closed.IsZero() {
			pids = append(pids, int32(c.PID))
		}
	}
	return pids
}

// Armed answers a copy of each relay's armed state, in the relays' order, for the evidence.
func (b *auditBurst) Armed() []bool {
	armed := make([]bool, len(b.armed))
	for slot := range b.armed {
		armed[slot] = b.armed[slot].Load()
	}
	return armed
}

// Release lets the held answers and reads go and removes every relay's hook, under launchMu, so a
// hook the relay copied before Release and calls after it launches nothing (startAuditBurst). It
// closes no connection: a readiness observer may still be reading db, which StopLoad closes.
func (b *auditBurst) Release() {
	b.once.Do(func() {
		b.launchMu.Lock()
		defer b.launchMu.Unlock()
		close(b.release)
		for _, s := range b.stops {
			s()
		}
	})
}
func (b *auditBurst) Answers() []pageAnswer {
	b.t.Helper()
	n := int(b.launched.Load())
	out := make([]pageAnswer, 0, n)
	for range n {
		out = append(out, testwait.Receive(b.t, "admitted grant-log answer", b.done))
	}
	return out
}

// answersReceived is Answers for a goroutine other than the test's: it answers the answers that
// came before the test binary's give-up moment, and an error when one did not.
func (b *auditBurst) answersReceived() ([]pageAnswer, error) {
	n := int(b.launched.Load())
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

// StopLoad lets the held readers go and ends any still running, once the test is done with them:
// it releases, cancels the burst's context under launchMu, so that a readiness observer has either
// started before it or refuses to start, waits for every launched read and every readiness
// observer to return, and only then closes the observers' connection, db.
func (b *auditBurst) StopLoad() {
	b.Release()
	b.launchMu.Lock()
	b.cancel()
	b.launchMu.Unlock()
	b.workers.Wait()
	b.observers.Wait()
	_ = b.db.Close(context.Background())
}

// grantLogPageSQLPrefix is how the one read behind GET /v1/grant-log, store.readGrantLog, begins,
// in the text the server and pg_stat_activity hold: its materialized page, which no other
// statement of the broker opens with.
const grantLogPageSQLPrefix = "with page as materialized ("

// backendWorkClass is the class of export work a backend's sampled query is, from the text
// pg_stat_activity holds, cut to its first 64 characters as both the readiness sample (activeNow)
// and the 100-ms monitor read it: "page" for a grant-log page's read (it begins with
// grantLogPageSQLPrefix), "fill" for a FETCH from a per-row fill's portal, "run" for a FETCH from a
// run's portal, and "other" for anything else. Neither portal's name contains the other's.
func backendWorkClass(query string) string {
	switch {
	case strings.HasPrefix(query, grantLogPageSQLPrefix):
		return "page"
	case !strings.HasPrefix(query, "fetch "):
		return "other"
	case strings.Contains(query, auditFillCursor):
		return "fill"
	case strings.Contains(query, auditRunCursor):
		return "run"
	}
	return "other"
}

// resourceLogSQL reports whether a statement the relay recorded is a grant-log page's read: it
// begins as store.readGrantLog does, selects its page of audit in the period, past the numeric
// cursor, in the two-component GiST distance order and under the page limit, joins SQL NULL facts
// to the one backfill row with the same generation, id and at, and ends in id order. AppendAudit's
// projectFactsQuery still joins live identity rows over its keys and is never a page read.
func resourceLogSQL(sql string) bool {
	q := sourceSQL(sql)
	return strings.HasPrefix(q, grantLogPageSQLPrefix) &&
		strings.Contains(q, " from audit where at >= $1 and at < $2 and id > $3::bigint order by (id >> 32) <-> ($3::bigint >> 32), (id & 4294967295::bigint) <-> 0::bigint limit $4 ) ") &&
		strings.Contains(q, " from page a left join lateral ( select b.facts, b.frozen_at, b.audit_id from audit_facts_backfill b where a.facts is null and (b.source_generation, b.audit_id, b.at) = (a.source_generation, a.id, a.at) offset 0 ) b on true ") &&
		strings.HasSuffix(q, " order by a.id")
}
