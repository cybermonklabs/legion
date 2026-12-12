//go:build multiprocess

package main

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The page-bound judgments, apart from the brokers and the load that feed them.

// The grant-log page's frozen-facts read (store.readGrantLog), as the relay records it, and
// AppendAudit's live facts read (store.projectFactsQuery), cut to the parts that distinguish it.
const (
	pageReadSQL = `with page as materialized (
		select id, at, kind, actor, enrollment_id, request_id, grant_id, source_generation, facts, detail
		from audit
		where at >= $1 and at < $2 and id > $3::bigint
		order by (id >> 32) <-> ($3::bigint >> 32), (id & 4294967295::bigint) <-> 0::bigint
		limit $4
	)
	select a.id, a.at, a.kind, a.actor,
		coalesce(a.enrollment_id::text, ''), coalesce(a.request_id::text, ''), coalesce(a.grant_id::text, ''),
		a.source_generation::text, coalesce(a.facts, b.facts), b.frozen_at,
		a.facts is null and b.audit_id is null, a.detail
	from page a
	left join lateral (
		select b.facts, b.frozen_at, b.audit_id
		from audit_facts_backfill b
		where a.facts is null
			and (b.source_generation, b.audit_id, b.at) = (a.source_generation, a.id, a.at)
		offset 0
	) b on true
	order by a.id`
	factsReadSQL = "select coalesce(e.kind, ''), coalesce(e.session_id, ''),\n\t\ts.secrets,\n\t\ta.enrollment_id is null or e.id is not null, a.request_id is null or r.id is not null\n\tfrom (select k.enrollment_id::uuid as enrollment_id, k.request_id::uuid as request_id, k.n\n\t\tfrom unnest($1::text[], $2::text[]) with ordinality as k(enrollment_id, request_id, n)) a\n\tleft join enrollments e on e.id = a.enrollment_id\n\tleft join requests r on r.id = a.request_id\n\torder by a.n"
)

// Only the page's own read is a page, so neither the burst nor a page count holds or counts an
// audit write's live facts read.
func TestTheGrantLogPageMatcherTakesNoAuditWriteForAPage(t *testing.T) {
	t.Parallel()
	if !resourceLogSQL(pageReadSQL) {
		t.Error("the grant-log page's read is not taken for a page")
	}
	if resourceLogSQL(factsReadSQL) {
		t.Error("AppendAudit's live facts read is taken for a page")
	}
	if resourceLogSQL("select count(*) from audit a left join enrollments e on e.id = a.enrollment_id") {
		t.Error("a read of the join with no page order and limit is taken for a page")
	}
}

// A broker that builds one page more than the bound shows bound+1 reads in flight at once; reads
// that only touch, one ending as the next begins, overlap none.
func TestPagesInFlightCountsTheReadsAtOnce(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	read := func(conn int, from, to time.Duration) pgrelay.Statement {
		s := pgrelay.Statement{Conn: conn, SQL: pageReadSQL, Start: at.Add(from)}
		if to > 0 {
			s.End = at.Add(to)
		}
		return s
	}
	bound := []pgrelay.Statement{read(1, 0, 3*time.Second), read(2, time.Second, 4*time.Second), read(3, 2*time.Second, 5*time.Second), read(4, 5*time.Second, 6*time.Second)}
	if got := pagesInFlight(bound, at, at.Add(time.Minute)); got != 3 {
		t.Errorf("three overlapping reads and one that begins as another ends = %d in flight, want 3", got)
	}
	more := append(append([]pgrelay.Statement(nil), bound...), read(5, 2500*time.Millisecond, 0), pgrelay.Statement{Conn: 6, SQL: factsReadSQL, Start: at, End: at.Add(time.Minute)})
	if got := pagesInFlight(more, at, at.Add(time.Minute)); got != 4 {
		t.Errorf("a fourth read still in flight beside three = %d in flight, want 4; an audit write's facts read counts none", got)
	}
	if got := pagesInFlight(bound, at.Add(10*time.Second), at.Add(time.Minute)); got != 0 {
		t.Errorf("reads that ended before the span = %d in flight, want 0", got)
	}
}

// Every answered sample must read this rig's bound, at most a second apart, and none ever more.
func TestTheGaugeSpanHoldsTheCaseAtTheBound(t *testing.T) {
	t.Parallel()
	for _, bound := range []int{1, 3} {
		t.Run(strconv.Itoa(bound), func(t *testing.T) {
			t.Parallel()
			value := float64(bound)
			start := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
			end := start.Add(time.Second)
			var full []gaugeSample
			for i := range 11 {
				full = append(full, gaugeSample{Slot: 0, At: start.Add(time.Duration(i) * 100 * time.Millisecond), Value: value, Read: true})
			}
			full = append(full, gaugeSample{Slot: 0, At: start.Add(-time.Second), Value: 0, Read: true}, gaugeSample{Slot: 1, At: start.Add(500 * time.Millisecond), Value: value + 1, Read: true})
			if g := judgeGaugeSpan(full, 0, bound, start, end); g.Samples != 11 || g.Below != 0 || g.Above != 0 || g.Max != value || g.MaxGap > 0.11 {
				t.Errorf("a case full at the bound = %+v, want 11 samples at the bound and no gap", g)
			}
			dip := append(append([]gaugeSample(nil), full...), gaugeSample{Slot: 0, At: start.Add(550 * time.Millisecond), Value: value - 1, Read: true})
			if g := judgeGaugeSpan(dip, 0, bound, start, end); g.Below != 1 {
				t.Errorf("a sample below the bound in the case = %+v, want one below", g)
			}
			over := append(append([]gaugeSample(nil), full...), gaugeSample{Slot: 0, At: end.Add(time.Second), Value: value + 1, Read: true})
			if g := judgeGaugeSpan(over, 0, bound, start, end); g.Max != value+1 || g.Above != 0 {
				t.Errorf("a sample above the bound after the case = %+v, want it in the most ever read and not in the case", g)
			}
			sparse := []gaugeSample{{Slot: 0, At: start, Value: value, Read: true}, {Slot: 0, At: end, Value: value, Read: true}, {Slot: 0, At: start.Add(time.Second / 2), Read: false}}
			if g := judgeGaugeSpan(sparse, 0, bound, start, end.Add(time.Second)); g.MaxGap < 0.99 || g.Unread != 1 {
				t.Errorf("samples a second apart with one unread scrape = %+v, want a gap of a second and one unread", g)
			}
			other := 4 - bound
			g := judgeGaugeSpan(full, 0, other, start, end)
			if g.Below+g.Above != 11 {
				t.Errorf("samples full at %d were accepted as bound %d: %+v", bound, other, g)
			}
		})
	}
}

// Readiness needs a fresh scrape at the concrete rig's bound from every broker.
func TestThePageLoadWaitsForFreshSamplesFromEveryBroker(t *testing.T) {
	t.Parallel()
	for _, bound := range []int{1, 3} {
		t.Run(strconv.Itoa(bound), func(t *testing.T) {
			t.Parallel()
			value := float64(bound)
			probeAt := time.Now().Add(-time.Second)
			l := &pageLoad{
				r: &exportRig{ctx: context.Background()}, bound: bound, slots: []int{0, 1},
				gauge: []gaugeSample{
					{Slot: 0, Sent: probeAt, At: probeAt, Value: value, Read: true},
					{Slot: 1, Sent: probeAt, At: probeAt, Value: value, Read: true},
				},
			}
			// No reader tokens: run sets its real readiness boundary without sending pages.
			l.run(probeAt.Add(-time.Hour), probeAt)
			t.Cleanup(l.cancel)
			if l.awaitFull(0) {
				t.Error("the probe's full samples satisfy paced-load readiness")
			}
			start := l.runStarted
			for _, slot := range l.slots {
				l.gauge = append(l.gauge, gaugeSample{Slot: slot, Sent: probeAt, At: start.Add(time.Millisecond), Value: value, Read: true})
			}
			if l.awaitFull(0) {
				t.Error("pre-run scrapes answered after run started satisfy readiness")
			}
			l.gauge = append(l.gauge, gaugeSample{Slot: 0, Sent: start.Add(time.Millisecond), At: start.Add(2 * time.Millisecond), Value: value, Read: true})
			if l.awaitFull(0) {
				t.Error("one broker's fresh full sample and another's stale sample satisfy readiness")
			}
			l.gauge = append(l.gauge, gaugeSample{Slot: 1, Sent: start.Add(time.Millisecond), At: start.Add(2 * time.Millisecond), Value: value - 1, Read: true})
			if l.awaitFull(0) {
				t.Error("a fresh sample below the bound satisfies readiness")
			}
			l.gauge = append(l.gauge, gaugeSample{Slot: 1, Sent: start.Add(2 * time.Millisecond), At: start.Add(3 * time.Millisecond), Value: value})
			if l.awaitFull(0) {
				t.Error("an unread fresh scrape satisfies readiness")
			}
			l.gauge = append(l.gauge, gaugeSample{Slot: 1, Sent: start.Add(3 * time.Millisecond), At: start.Add(4 * time.Millisecond), Value: value, Read: true})
			if !l.awaitFull(0) {
				t.Error("fresh full samples from every broker do not satisfy readiness")
			}
			l.gauge = append(l.gauge, gaugeSample{Slot: 1, Sent: start.Add(4 * time.Millisecond), At: start.Add(5 * time.Millisecond), Value: value})
			if l.awaitFull(0) {
				t.Error("an unread scrape after a fresh full sample leaves readiness satisfied")
			}
			l.gauge = append(l.gauge, gaugeSample{Slot: 1, Sent: start.Add(5 * time.Millisecond), At: start.Add(6 * time.Millisecond), Value: value, Read: true})
			if !l.awaitFull(0) {
				t.Error("a new full sample after an unread scrape does not restore readiness")
			}
			l.gauge = append(l.gauge, gaugeSample{Slot: 1, Sent: start.Add(6 * time.Millisecond), At: start.Add(7 * time.Millisecond), Value: float64(4 - bound), Read: true})
			if l.awaitFull(0) {
				t.Error("a fresh sample at the other rig's bound satisfies readiness")
			}
		})
	}
}

// A refusal must come no sooner than the wait and equal the account-bucket refusal; any other
// answer is a failure of the pages past the bound.
func TestPagesPastTheBoundWaitAndMeetTheAccountRefusal(t *testing.T) {
	t.Parallel()
	sent := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	ref := pageRefusal{Status: http.StatusTooManyRequests, Code: "RATE_LIMITED", BodySHA256: "ab", RetryAfter: "1"}
	refused := func(slot int, waited time.Duration, retryAfter string) pageAnswer {
		return pageAnswer{Slot: slot, Sent: sent, Answered: sent.Add(waited), Status: http.StatusTooManyRequests, Code: "RATE_LIMITED", BodySHA256: "ab", RetryAfter: retryAfter}
	}
	answers := []pageAnswer{{Slot: 0, Sent: sent, Answered: sent.Add(time.Second), Status: http.StatusOK}, refused(0, pageWait, "1"), refused(0, pageWait+time.Second, "1")}
	if w := judgePageWaits(answers); w.OK != 1 || w.Refused != 2 || w.Early != 0 || w.Other != 0 || w.MinRefusalWait != pageWait.Seconds() {
		t.Errorf("one page built and two refused after the wait = %+v", w)
	}
	early := append(append([]pageAnswer(nil), answers...), refused(0, pageWait/2, "1"), pageAnswer{Slot: 0, Sent: sent, Answered: sent, Status: http.StatusInternalServerError})
	if w := judgePageWaits(early); w.Early != 1 || w.Other != 1 {
		t.Errorf("a refusal before the wait and a 500 = %+v, want one early and one other", w)
	}
	if p := judgePageRefusals(answers, ref); p.Refusals != 2 || p.Mismatched != 0 {
		t.Errorf("two refusals equal to the account-bucket refusal = %+v", p)
	}
	other := append(append([]pageAnswer(nil), answers...), refused(0, pageWait, "2"), refused(0, pageWait, "2"))
	if p := judgePageRefusals(other, ref); p.Mismatched != 2 || len(p.Differing) != 1 || p.Differing[0].RetryAfter != "2" {
		t.Errorf("two refusals with another Retry-After = %+v, want both mismatched and one distinct", p)
	}
	if !waitedAround(answers, sent.Add(time.Second), sent.Add(pageWait)) || waitedAround(answers, sent.Add(-time.Second), sent.Add(pageWait)) {
		t.Error("a page refused after waiting through a span is not told from one sent after the span began")
	}
	refs := map[int]pageRefusal{0: ref, 1: ref}
	burst := []pageAnswer{{Slot: 0, Status: http.StatusOK}, {Slot: 0, Status: http.StatusOK}, refused(0, pageWait, "1"), {Slot: 1, Status: http.StatusOK}, {Slot: 1, Status: http.StatusOK}, {Slot: 1, Status: http.StatusOK}}
	if !burstAnswered(burst, 2, refs) {
		t.Error("a burst whose page past the bound met the account-bucket refusal is not accepted")
	}
	if burstAnswered(append(burst[:2:2], refused(0, pageWait, "2"), burst[3], burst[4], burst[5]), 2, refs) || burstAnswered(burst[:5], 2, refs) {
		t.Error("a burst with another refusal, or a missing answer, is accepted")
	}
}

// Real relay FETCHes drive the burst hooks. Other active run FETCHes already meet the backend
// count, but cannot make a broker ready before its own relay arms.
func TestTheAuditBurstIsReadyOnlyOnceEveryRelayArms(t *testing.T) {
	t.Parallel()
	for _, brokers := range []int{1, 2} {
		t.Run(strconv.Itoa(brokers), func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			dsn := storetest.URL(t)
			db := connectToBroker(t, dsn)
			address, err := url.Parse(dsn)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(ctx, "select pg_advisory_lock(7704, 1)"); err != nil {
				t.Fatal(err)
			}
			relays := make([]*pgrelay.Relay, brokers)
			urls := make([]string, brokers)
			for slot := range brokers {
				relays[slot] = pgrelay.Start(t, address.Host)
				urls[slot], err = relays[slot].URL(dsn)
				if err != nil {
					t.Fatal(err)
				}
			}
			fetch := func(slot int, cursor string) int32 {
				t.Helper()
				conn := connectToBroker(t, urls[slot])
				if _, err := conn.Exec(ctx, "begin; declare "+cursor+" no scroll cursor for select pg_advisory_xact_lock(7704, 1)"); err != nil {
					t.Fatal(err)
				}
				queryCtx, cancel := context.WithCancel(ctx)
				done := make(chan error, 1)
				go func() {
					_, err := conn.Exec(queryCtx, "fetch forward 16 from "+cursor)
					done <- err
				}()
				t.Cleanup(func() {
					cancel()
					testwait.Receive(t, "blocked protocol FETCH stopped", done)
				})
				return int32(conn.PgConn().PID())
			}
			var unrelated []int32
			for slot := range brokers {
				for range 2 {
					unrelated = append(unrelated, fetch(slot, auditRunCursor))
				}
			}
			testwait.Eventually(t, "two unrelated active run FETCHes per relay", func() bool {
				var active int
				if err := db.QueryRow(ctx, "select count(*) from pg_stat_activity where pid=any($1) and state='active' and query like 'fetch %"+auditRunCursor+"%'", unrelated).Scan(&active); err != nil {
					t.Fatal(err)
				}
				return active == len(unrelated)
			})
			launches := make(chan int, brokers*burstPages)
			burst := startAuditBurst(t, ctx, db, relays, 1, func(_ context.Context, slot int, _, _ time.Time) pageAnswer {
				launches <- slot
				return pageAnswer{Slot: slot, Status: http.StatusOK}
			})
			requireArmed := func(fetched int) {
				t.Helper()
				armed := burst.Armed()
				if len(armed) != brokers {
					t.Fatalf("armed relays = %v, want %d slots", armed, brokers)
				}
				for slot, got := range armed {
					if want := slot < fetched; got != want {
						t.Fatalf("after %d relay FETCHes, armed[%d] = %v, want %v; armed %v", fetched, slot, got, want, armed)
					}
				}
			}
			for slot := range brokers {
				requireArmed(slot)
				if ready, err := burst.activeNow(); err != nil || ready {
					t.Fatalf("readiness before relay %d launches = %v, %v; active %v", slot, ready, err, burst.Active)
				}
				fetch(slot, auditFillCursor)
				for range burstPages {
					if got := testwait.Receive(t, "burst read launched by the relay FETCH", launches); got != slot {
						t.Fatalf("relay %d launched a read for slot %d", slot, got)
					}
				}
				if got := int(burst.launched.Load()); got != (slot+1)*burstPages {
					t.Fatalf("the complete relay launch group has %d reads, want %d", got, (slot+1)*burstPages)
				}
				requireArmed(slot + 1)
			}
			if !burst.AwaitActive() {
				t.Fatalf("complete relay launches never became ready; active %v", burst.Active)
			}
			burst.Release()
			answers := burst.Answers()
			counts := make([]int, brokers)
			for _, answer := range answers {
				counts[answer.Slot]++
			}
			if !burstAnswered(answers, brokers, nil) {
				t.Fatalf("complete launched burst answers = %+v", answers)
			}
			for slot, count := range counts {
				if count != burstPages {
					t.Errorf("relay %d answered %d reads, want %d", slot, count, burstPages)
				}
			}
		})
	}
}

// The relay copies its hooks before it calls them outside its lock, so Release's removal of a hook
// does not stop a call the relay copied before it. That call, made after Release and after StopLoad,
// meets a fill's first FETCH and still launches no read and steers nothing: no worker joins the
// burst after StopLoad has waited for them.
func TestABurstHookCalledAfterReleaseLaunchesNoRead(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	dsn := storetest.URL(t)
	address, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	relay := pgrelay.Start(t, address.Host)
	var reads atomic.Int32
	burst := startAuditBurst(t, ctx, connectToBroker(t, dsn), []*pgrelay.Relay{relay}, 1, func(_ context.Context, slot int, _, _ time.Time) pageAnswer {
		reads.Add(1)
		return pageAnswer{Slot: slot, Status: http.StatusOK}
	})
	if len(burst.steers) != 1 {
		t.Fatalf("the burst kept %d relay hooks, want the one it installed", len(burst.steers))
	}
	burst.Release()
	testwait.Returns(t, "StopLoad", burst.StopLoad)
	steering := burst.steers[0](pgrelay.StatementStart{Conn: 1, PID: 1, SQL: sampledFillSQL})
	if launched, read := burst.launched.Load(), reads.Load(); launched != 0 || read != 0 {
		t.Fatalf("a hook called after Release and StopLoad launched %d reads, and %d ran; want none", launched, read)
	}
	if !steering.IsZero() {
		t.Errorf("a hook called after Release and StopLoad steered %+v, want the zero Steering", steering)
	}
	if armed := burst.Armed(); armed[0] {
		t.Errorf("a hook called after Release and StopLoad armed its relay: %v", armed)
	}
}

// StopLoad ends a readiness observer still waiting on a burst whose relay never armed, and closes
// the connection that observer reads only once it has returned: the observer ends on the burst's
// cancelled context, never on a closed connection. An observer that would start after StopLoad
// refuses on that context without reading.
func TestStopLoadClosesTheReadinessConnectionOnlyAfterItsObserverReturns(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	dsn := storetest.URL(t)
	address, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	relay := pgrelay.Start(t, address.Host)
	db := connectToBroker(t, dsn)
	burst := startAuditBurst(t, ctx, db, []*pgrelay.Relay{relay}, 1, func(_ context.Context, slot int, _, _ time.Time) pageAnswer {
		return pageAnswer{Slot: slot, Status: http.StatusOK}
	})
	type observed struct {
		ready bool
		err   error
	}
	ended := make(chan observed, 1)
	go func() {
		ready, err := burst.awaitActive(burst.observeDeadline())
		ended <- observed{ready, err}
	}()
	// The observer's backend has run its readiness sample at least once, so it is in its wait.
	observer := burst.db.PgConn().PID()
	testwait.Eventually(t, "the readiness observer's first sample", func() bool {
		var sampled bool
		if err := db.QueryRow(ctx, "select exists(select from pg_stat_activity where pid=$1 and query like 'select left(query,64) from pg_stat_activity%')", observer).Scan(&sampled); err != nil {
			t.Fatal(err)
		}
		return sampled
	})
	select {
	case got := <-ended:
		t.Fatalf("the readiness observer of a burst whose relay never armed returned %v, %v before StopLoad", got.ready, got.err)
	default:
	}
	testwait.Returns(t, "StopLoad", burst.StopLoad)
	got := testwait.Receive(t, "the readiness observer StopLoad stopped", ended)
	if got.ready || !errors.Is(got.err, context.Canceled) {
		t.Fatalf("the readiness observer StopLoad stopped answered %v, %v; want it ended on the burst's cancelled context, its connection still open", got.ready, got.err)
	}
	if !burst.db.IsClosed() {
		t.Error("StopLoad returned with the readiness connection open")
	}
	if ready, err := burst.awaitActive(burst.observeDeadline()); ready || !errors.Is(err, context.Canceled) {
		t.Errorf("a readiness observer started after StopLoad answered %v, %v; want it refused on the cancelled context", ready, err)
	}
}

// The queries the monitor samples, cut as it cuts them (left(query,64)): a per-row fill's FETCH, a
// run's FETCH, a grant-log page's read and the lag sampler's cursor read.
var (
	sampledFillSQL  = sampledQuery("fetch forward 16 from " + auditFillCursor)
	sampledRunSQL   = sampledQuery("fetch forward 64 from " + auditRunCursor)
	sampledPageSQL  = sampledQuery(pageReadSQL)
	sampledOtherSQL = sampledQuery("select source_generation, phase, xact_id::text, last_id from audit_export_cursor")
)

func sampledQuery(sql string) string { return sql[:min(len(sql), 64)] }

// burstConns are one broker's relay connections that carried sessions, one for each of pids, open
// from a minute before at.
func burstConns(at time.Time, pids ...uint32) []pgrelay.Connection {
	conns := make([]pgrelay.Connection, 0, len(pids))
	for i, pid := range pids {
		conns = append(conns, pgrelay.Connection{Serial: i + 1, PID: pid, Opened: at.Add(-time.Minute)})
	}
	return conns
}

// burstProbe is the monitor's probe seq, sent at sent and answered 20 ms later.
func burstProbe(seq int, sent time.Time) backendProbe {
	return backendProbe{Seq: seq, Sent: sent, Done: sent.Add(20 * time.Millisecond)}
}

// burstSample is what probe p read of backend pid: its state and its sampled query.
func burstSample(p backendProbe, pid uint32, state, query string) backendSample {
	return backendSample{At: p.Sent, Probe: p.Seq, PID: pid, State: state, Query: query}
}

// One probe that shows the bound's three pages and the fill active at once in the broker's own
// backends is the observation, and its evidence names that probe and each backend it counted by
// class. An idle backend, and an active one no relay connection of the broker named, count none.
func TestOneMonitorProbeShowsTheBurstsWorkBackendsAtOnce(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	conns := burstConns(at, 11, 12, 13, 14, 15)
	earlier, p := burstProbe(6, at.Add(900*time.Millisecond)), burstProbe(7, at.Add(time.Second))
	samples := []backendSample{
		burstSample(earlier, 11, "active", sampledPageSQL), burstSample(earlier, 15, "active", sampledRunSQL),
		burstSample(p, 11, "active", sampledPageSQL), burstSample(p, 12, "active", sampledPageSQL), burstSample(p, 13, "active", sampledPageSQL),
		burstSample(p, 14, "active", sampledFillSQL), burstSample(p, 15, "idle", sampledRunSQL), burstSample(p, 16, "active", sampledPageSQL),
	}
	got := exportActive(conns, []backendProbe{earlier, p}, samples, at, store.WorkPoolSize)
	want := []exportWorkBackend{{11, "page"}, {12, "page"}, {13, "page"}, {14, "fill"}}
	if !got.Seen || got.Probe != p.Seq || !got.Sent.Equal(p.Sent) || !got.Done.Equal(p.Done) || !slices.Equal(got.Backends, want) || !got.Since.Equal(at) || got.Want != store.WorkPoolSize {
		t.Errorf("one probe with three pages and the fill active = %+v, want probe %d seen with %v", got, p.Seq, want)
	}
}

// Two probes sent within one tenth of a second, each with one work backend active, are no pair:
// the observation counts the backends of one probe, never of one interval of the clock.
func TestTwoMonitorProbesInOneTenthOfASecondAreNoPair(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	conns := burstConns(at, 11, 12)
	first, second := burstProbe(1, at.Add(1010*time.Millisecond)), burstProbe(2, at.Add(1060*time.Millisecond))
	samples := []backendSample{
		burstSample(first, 11, "active", sampledPageSQL), burstSample(first, 12, "idle", sampledFillSQL),
		burstSample(second, 11, "idle", sampledPageSQL), burstSample(second, 12, "active", sampledFillSQL),
	}
	got := exportActive(conns, []backendProbe{first, second}, samples, at, 2)
	if got.Seen || got.Probe != first.Seq || !slices.Equal(got.Backends, []exportWorkBackend{{11, "page"}}) {
		t.Errorf("two probes 50 ms apart, one work backend active in each = %+v, want no pair and the first probe's one backend", got)
	}
}

// A backend counts by the query its probe sampled, never by what it ran before: one that ran a fill
// and now runs another statement is no work, nor is a PID its relay connection gave up before the
// probe, which another backend may now hold.
func TestABackendCountsByTheQueryItsProbeSampled(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	t.Run("a backend that ran a fill and now runs another statement", func(t *testing.T) {
		t.Parallel()
		conns := burstConns(at, 11, 12)
		earlier, later := burstProbe(1, at.Add(time.Second)), burstProbe(2, at.Add(1100*time.Millisecond))
		samples := []backendSample{
			burstSample(earlier, 11, "active", sampledFillSQL), burstSample(earlier, 12, "idle", sampledPageSQL),
			burstSample(later, 11, "active", sampledOtherSQL), burstSample(later, 12, "active", sampledPageSQL),
		}
		got := exportActive(conns, []backendProbe{earlier, later}, samples, at, 2)
		if got.Seen || got.Probe != earlier.Seq || !slices.Equal(got.Backends, []exportWorkBackend{{11, "fill"}}) {
			t.Errorf("a fill's backend later sampled running another statement beside an active page = %+v, want no pair", got)
		}
	})
	t.Run("a PID its relay connection gave up before the probe", func(t *testing.T) {
		t.Parallel()
		conns := burstConns(at, 11, 13)
		conns[1].Closed = at.Add(500 * time.Millisecond)
		p := burstProbe(1, at.Add(time.Second))
		samples := []backendSample{burstSample(p, 11, "active", sampledPageSQL), burstSample(p, 13, "active", sampledFillSQL)}
		got := exportActive(conns, []backendProbe{p}, samples, at, 2)
		if got.Seen || !slices.Equal(got.Backends, []exportWorkBackend{{11, "page"}}) {
			t.Errorf("an active fill under the PID of a relay connection closed before the probe = %+v, want it not counted", got)
		}
	})
}

// Readiness counts a backend only under the PID of a relay connection open at its sample, as the
// monitor does: a PID a closed connection gave up, which another broker's backend may now hold,
// counts none, nor does the PID a cancel request named.
func TestReadinessCountsOnlyOpenRelayConnections(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	conns := burstConns(at, 11, 12, 13)
	conns[1].Closed = at.Add(-time.Second)
	conns[2].Cancel = true
	if got := openRelayPIDs(conns); !slices.Equal(got, []int32{11}) {
		t.Errorf("an open session connection, a closed one and an open cancel request = PIDs %v, want only the open session's [11]", got)
	}
}

// The observation's window starts at the burst's start: a probe sent at that moment counts, one
// sent a millisecond before it does not.
func TestTheBurstObservationWindowStartsAtItsStart(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	conns := burstConns(since, 11, 12)
	before, atStart := burstProbe(1, since.Add(-time.Millisecond)), burstProbe(2, since)
	samples := []backendSample{
		burstSample(before, 11, "active", sampledPageSQL), burstSample(before, 12, "active", sampledFillSQL),
		burstSample(atStart, 11, "active", sampledPageSQL), burstSample(atStart, 12, "active", sampledFillSQL),
	}
	if got := exportActive(conns, []backendProbe{before}, samples[:2], since, 2); got.Seen || got.Probe != 0 || len(got.Backends) != 0 {
		t.Errorf("a pair in a probe sent a millisecond before the window = %+v, want nothing counted", got)
	}
	if got := exportActive(conns, []backendProbe{before, atStart}, samples, since, 2); !got.Seen || got.Probe != atStart.Seq || !got.Sent.Equal(since) {
		t.Errorf("a pair in a probe sent at the window's start = %+v, want probe %d seen", got, atStart.Seq)
	}
}

// Since includes probes and samples sent at its boundary, excludes earlier ones, and returns
// copies a caller can change without changing the monitor's history.
func TestBackendMonitorSinceIncludesItsBoundaryAndReturnsCopies(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	before, atStart, after := burstProbe(1, since.Add(-time.Millisecond)), burstProbe(2, since), burstProbe(3, since.Add(time.Millisecond))
	monitor := &backendMonitor{
		probes: []backendProbe{before, atStart, after},
		samples: []backendSample{
			burstSample(before, 11, "active", sampledPageSQL),
			burstSample(atStart, 11, "active", sampledPageSQL), burstSample(atStart, 12, "active", sampledFillSQL),
			burstSample(after, 11, "idle", sampledPageSQL),
		},
	}
	probes, samples := monitor.Since(since)
	if !slices.Equal(probes, []backendProbe{atStart, after}) {
		t.Fatalf("probes since the boundary = %+v, want the boundary probe and the one after it", probes)
	}
	if !slices.Equal(samples, monitor.samples[1:]) {
		t.Fatalf("samples since the boundary = %+v, want both boundary samples and the one after them", samples)
	}
	probes[0].Seq, samples[0].PID = 0, 0
	if monitor.probes[1].Seq != atStart.Seq || monitor.samples[1].PID != 11 {
		t.Fatal("changing the returned tails changed the monitor's history")
	}
}

// The evidence names each broker's reader accounts and the pages a second they offered it.
func TestThePageOfferNamesTheAccountsAndTheRate(t *testing.T) {
	t.Parallel()
	from := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	var answers []pageAnswer
	for i := range 10 {
		at := from.Add(time.Duration(i) * pageInterval)
		answers = append(answers, pageAnswer{Account: 0, Sent: at}, pageAnswer{Account: 1, Sent: at})
	}
	answers = append(answers, pageAnswer{Account: 1, Sent: from.Add(-time.Second)})
	o := judgePageOffer(answers, 2, from, from.Add(2*time.Second))
	if o.Accounts != 2 || o.Sent != 20 || o.PerSecond != 10 || o.AccountPerSecond[0] != 5 || o.AccountPerSecond[1] != 5 || o.AdmittedPerSecond != 5 {
		t.Errorf("two accounts at the admitted rate for two seconds = %+v", o)
	}
}

// A metrics port's unlabelled sample is read by its exact name.
func TestAMetricSampleIsReadByItsExactName(t *testing.T) {
	t.Parallel()
	text := "# HELP cipher_grant_log_pages_building pages\n# TYPE cipher_grant_log_pages_building gauge\ncipher_grant_log_pages_building 3\ncipher_grant_log_pages_building_other 9\ncipher_grant_log_pages_refused_total 41\n"
	if v, ok := metricSample(text, pagesBuildingSeries); !ok || v != 3 {
		t.Errorf("building = %v, %v; want 3", v, ok)
	}
	if v, ok := metricSample(text, pagesRefusedSeries); !ok || v != 41 {
		t.Errorf("refused = %v, %v; want 41", v, ok)
	}
	if _, ok := metricSample(text, "cipher_audit_export_lag_seconds"); ok {
		t.Error("an absent series is read")
	}
}

// The lag sampler's hold (holdLagSampler) takes the real lag sample, store.SampleAuditExportLag on
// the store's work pool through the relay, at its setup statement, the first after its BEGIN,
// before it reads anything: while held, its transaction is that BEGIN and the one held statement,
// unanswered, and the sample has not returned. Let go, the same transaction reads on and commits,
// and the sample answers the age of the oldest unexported row, one the test wrote ten minutes in
// the past, read at the database's clock after the hold: no less than that row's age during the
// hold, and no more than its age after the sample.
func TestTheLagSamplerHoldStopsBeforeReadingAndResumes(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	dsn := storetest.URL(t)
	server, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("the test database's URL does not parse")
	}
	relay := pgrelay.Start(t, server.Host)
	through, err := relay.URL(dsn)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(ctx, through)
	if err != nil {
		t.Fatal(err)
	}
	// A cleanup, not a defer: Close waits for every checked-out connection, so it runs after the
	// cleanup below lets a held sample go, also when a Fatal ends the test.
	t.Cleanup(st.Close)
	work, err := st.WorkPool(ctx)
	if err != nil {
		t.Fatal(err)
	}
	db := connectToBroker(t, dsn)
	var generation string
	if err := db.QueryRow(ctx, `insert into audit(at,kind,actor,detail,facts) values(clock_timestamp()-interval '10 minutes','request.created','audit-runtime','{"note":"lag-held"}','{}') returning source_generation::text`).Scan(&generation); err != nil {
		t.Fatal(err)
	}
	age := func() float64 {
		t.Helper()
		var seconds float64
		if err := db.QueryRow(ctx, "select extract(epoch from clock_timestamp()-min(at))::float8 from audit where source_generation=$1", generation).Scan(&seconds); err != nil {
			t.Fatal(err)
		}
		return seconds
	}
	sent := func(tx pgrelay.Transaction) []string {
		var out []string
		for _, s := range tx.Statements {
			out = append(out, string(s.Steered)+": "+sourceSQL(s.SQL))
		}
		return out
	}

	hold := holdLagSampler(relay)
	t.Cleanup(hold.letGo)
	type sample struct {
		lag float64
		err error
	}
	done := make(chan sample, 1)
	go func() {
		lag, err := store.SampleAuditExportLag(ctx, work, nil)
		done <- sample{lag, err}
	}()
	// The hold has taken the sample once it reports it; a sample that ends first went past it.
	if !testwait.Until(t, "the lag sample to reach its hold or to end", func() (bool, bool) {
		taken := len(hold.entered) > 0
		return taken, taken || len(done) > 0
	}) {
		got := <-done
		t.Fatalf("the lag sample ended (lag %v, error %v) without the hold taking it", got.lag, got.err)
	}
	if !hold.await(time.Second) {
		t.Fatal("the hold took the lag sample, and await did not report it")
	}
	// The hook reports the hold before the relay records the statement it holds.
	steered := testwait.Until(t, "the relay to record the held statement", func() ([]pgrelay.Statement, bool) {
		s := relay.Steered()
		return s, len(s) > 0
	})
	if len(steered) != 1 || steered[0].Conn != hold.Conn || steered[0].Steered != pgrelay.ActionHold {
		t.Fatalf("the relay steered %+v; want the one statement held on relay connection %d", steered, hold.Conn)
	}
	sampleTx := func() pgrelay.Transaction {
		for _, tx := range relay.Transactions() {
			for _, s := range tx.Statements {
				if s.Conn == steered[0].Conn && s.Ordinal == steered[0].Ordinal {
					return tx
				}
			}
		}
		return pgrelay.Transaction{}
	}
	open := sampleTx()
	if len(open.Statements) != 2 || open.Statements[1].Ordinal != steered[0].Ordinal || !open.Statements[1].End.IsZero() || !open.End.IsZero() || sourceKindOf(open) != "" {
		t.Fatalf("while held, the lag sample's transaction sent %q; want its BEGIN and the held statement after it, unanswered, and no read", sent(open))
	}
	select {
	case got := <-done:
		t.Fatalf("the held lag sample returned (lag %v, error %v) before its hold was let go", got.lag, got.err)
	default:
	}
	atHold := age()

	letAt := time.Now()
	hold.letGo()
	got := testwait.Receive(t, "the lag sample let go", done)
	after := age()
	if got.err != nil {
		t.Fatalf("the lag sample let go: %v", got.err)
	}
	if got.lag < 600 || got.lag < atHold || got.lag > after {
		t.Errorf("the lag sample let go answered %v s; want the age of the row written ten minutes in the past, read after the hold: from its %v s during the hold to its %v s after the sample", got.lag, atHold, after)
	}
	resumed := sampleTx()
	finished := sourceKindOf(resumed) == "sampler" && !resumed.End.IsZero() && len(resumed.Statements) > 2 &&
		resumed.Statements[1].Ordinal == steered[0].Ordinal && resumed.Statements[1].Code == "" && !resumed.Statements[1].End.Before(letAt)
	for i, s := range resumed.Statements {
		finished = finished && (i < 2 || !s.Start.Before(letAt))
	}
	if !finished {
		t.Errorf("let go, the lag sample's transaction sent %q; want the held statement answered after the release, then the sample's reads, all sent after it, and its end", sent(resumed))
	}
}

// A premise judged at its read judges only the transactions that began before the read, and judges
// each at its end: one that began 16 ms before the read and has not ended keeps the judgment
// waiting, one more than ten seconds past its BEGIN is judged open.
func TestAPremiseIsJudgedAtTheEndOfEachTransactionThatBeganBeforeItsRead(t *testing.T) {
	t.Parallel()
	after := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	read := after.Add(time.Minute)
	ended := pgrelay.Transaction{Conn: 1, Begin: after.Add(time.Second), End: after.Add(2 * time.Second)}
	justBegun := pgrelay.Transaction{Conn: 2, Begin: read.Add(-16 * time.Millisecond)}
	later := pgrelay.Transaction{Conn: 3, Begin: read.Add(time.Millisecond)}
	before := pgrelay.Transaction{Conn: 4, Begin: after.Add(-time.Second)}
	held := pgrelay.Transaction{Conn: 5, Begin: after.Add(3 * time.Second)}
	span := premiseSpan([]pgrelay.Transaction{ended, justBegun, later, before, held}, after, read, func(tx pgrelay.Transaction) bool { return tx.Conn == 5 })
	if len(span) != 2 || span[0].Conn != 1 || span[1].Conn != 2 {
		t.Fatalf("the span from after to the read = %+v, want the ended transaction and the one begun 16 ms before the read", span)
	}
	if premiseSettled(span, nil, nil, nil, read) {
		t.Error("a transaction begun 16 ms before the read and not ended is judged before its end")
	}
	if !premiseSettled(span, nil, nil, nil, read.Add(10*time.Second)) {
		t.Error("a transaction still open more than ten seconds after its BEGIN keeps the judgment waiting")
	}
	justBegun.End = read.Add(time.Second)
	if !premiseSettled([]pgrelay.Transaction{ended, justBegun}, nil, nil, nil, read.Add(time.Second)) {
		t.Error("transactions that have all ended keep the judgment waiting")
	}
}

// A fill's timing splits its span into its statements' Ready minus Start, the gaps between one
// statement's Ready and the next one's Start, and what neither bounds; counts its FETCHes, with the
// bytes each answered, and its MOVEs; takes the cpu.stat reads started for its own BEGIN and its
// own end, by connection and ordinal, with their counters' delta only when both answered; and
// counts its own backend's samples within its span by state and wait event. A run, a fill begun
// before the window, another backend's sample and samples outside the fill's span are left out.
func TestAFillsTimingSplitsItsSpanAndKeepsOnlyItsOwnReadsAndSamples(t *testing.T) {
	t.Parallel()
	after := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	at := func(ms int) time.Time { return after.Add(time.Duration(ms) * time.Millisecond) }
	seconds := func(ms int) float64 { return (time.Duration(ms) * time.Millisecond).Seconds() }
	// statement is one statement of connection conn's backend pid at ordinal, sent start ms after
	// after and answered with bytes of DataRows, its ReadyForQuery ready ms after after (-1: none).
	statement := func(conn int, pid uint32, ordinal int, sql string, start, ready int, bytes int64) pgrelay.Statement {
		s := pgrelay.Statement{Conn: conn, PID: pid, Ordinal: ordinal, SQL: sql, Start: at(start), Bytes: bytes}
		if ready >= 0 {
			s.Ready = at(ready)
		}
		return s
	}
	transaction := func(statements ...pgrelay.Statement) pgrelay.Transaction {
		last := statements[len(statements)-1]
		return pgrelay.Transaction{Conn: last.Conn, PID: last.PID, Begin: statements[0].Start, End: last.Ready, Statements: statements}
	}
	// A fill begins and bounds itself as a run does (runSQLBegin, runSQLIdle).
	const (
		fillDeclare = "declare audit_projection_v1 scroll cursor without hold for with selected as materialized (select 1)"
		fillHeader  = "fetch absolute 1 from audit_projection_v1"
		fillMove    = "move absolute 15 in audit_projection_v1"
		fillSpan    = "FETCH FORWARD 16 FROM audit_projection_v1"
		fillClose   = "close audit_projection_v1"
	)
	first := transaction(
		statement(1, 11, 4, runSQLBegin, 0, 10, 0),
		statement(1, 11, 5, runSQLIdle, 20, 30, 0),
		statement(1, 11, 6, fillDeclare, 40, 240, 0),
		statement(1, 11, 7, fillHeader, 300, 400, 1000),
		statement(1, 11, 8, fillMove, 450, 460, 0),
		statement(1, 11, 9, fillSpan, 500, 2500, 8<<20),
		statement(1, 11, 10, fillClose, 2600, 2610, 0),
		statement(1, 11, 11, "commit", 2700, 2750, 0),
	)
	// The same connection's run after the first fill.
	run := transaction(
		statement(1, 11, 12, runSQLBegin, 3000, 3005, 0),
		statement(1, 11, 13, runSQLIdle, 3010, 3015, 0),
		statement(1, 11, 14, runSQLDeclare, 3020, 3100, 0),
		statement(1, 11, 15, runSQLFetch, 3110, 3500, 40000),
		statement(1, 11, 16, runSQLClose, 3510, 3515, 0),
		statement(1, 11, 17, "commit", 3520, 3600, 0),
	)
	// A fill whose second FETCH saw no ReadyForQuery before its ROLLBACK.
	second := transaction(
		statement(2, 22, 0, runSQLBegin, 1000, 1005, 0),
		statement(2, 22, 1, runSQLIdle, 1010, 1015, 0),
		statement(2, 22, 2, fillDeclare, 1020, 1120, 0),
		statement(2, 22, 3, fillHeader, 1130, 1230, 500),
		statement(2, 22, 4, fillSpan, 1240, -1, 3000),
		statement(2, 22, 5, "rollback", 1500, 1520, 0),
	)
	early := transaction(
		statement(3, 33, 0, runSQLBegin, -1000, -995, 0),
		statement(3, 33, 1, runSQLIdle, -990, -985, 0),
		statement(3, 33, 2, fillDeclare, -980, -900, 0),
		statement(3, 33, 3, "commit", -890, -880, 0),
	)
	if sourceKindOf(first) != "fill" || sourceKindOf(second) != "fill" || sourceKindOf(early) != "fill" || sourceKindOf(run) != "run" {
		t.Fatalf("the transactions are kinds %q, %q, %q and %q; want three fills and a run", sourceKindOf(first), sourceKindOf(second), sourceKindOf(early), sourceKindOf(run))
	}
	stat := func(raw string) map[string]int64 {
		values, err := cpuStat(raw)
		if err != nil {
			t.Fatalf("cpuStat(%q): %v", raw, err)
		}
		return values
	}
	before := stat("usage_usec 1000000\nuser_usec 700000\nsystem_usec 300000\ncore_sched.force_idle_usec 0\nnr_periods 100\nnr_throttled 10\nthrottled_usec 500000\nnr_bursts 0\nburst_usec 0\n")
	later := stat("usage_usec 2250000\nuser_usec 1650000\nsystem_usec 600000\ncore_sched.force_idle_usec 0\nnr_periods 128\nnr_throttled 30\nthrottled_usec 1700000\nnr_bursts 0\nburst_usec 0\n")
	if _, err := cpuStat("usage_usec 1\nnr_throttled many\n"); err == nil {
		t.Error("a cpu.stat line whose value is no count is read")
	}
	read := func(conn int, pid uint32, ordinal int, which string, sent int, values map[string]int64, failed string) cpuStatRead {
		return cpuStatRead{Conn: conn, PID: pid, Ordinal: ordinal, Statement: which, Sent: at(sent), Done: at(sent + 40), Values: values, Error: failed}
	}
	reads := []cpuStatRead{
		read(1, 11, 12, "begin", 3000, later, ""),
		// Another connection's read at the first fill's COMMIT ordinal.
		read(2, 22, 11, "commit", 2700, before, ""),
		read(1, 11, 11, "commit", 2700, later, ""),
		read(2, 22, 5, "rollback", 1500, later, ""),
		read(1, 11, 4, "begin", 0, before, ""),
		read(2, 22, 0, "begin", 1000, nil, "exit 1: cat: can't open '/sys/fs/cgroup/cpu.stat'"),
	}
	text := func(s string) *string { return &s }
	sample := func(ms int, pid uint32, state string, waitType, wait *string) backendSample {
		return backendSample{At: at(ms), PID: pid, State: state, WaitEventType: waitType, WaitEvent: wait}
	}
	samples := []backendSample{
		sample(-100, 11, "idle", text("Client"), text("ClientRead")),
		sample(100, 11, "active", text("IO"), text("DataFileRead")),
		sample(600, 11, "active", text("Client"), text("ClientWrite")),
		sample(600, 99, "active", text("Client"), text("ClientWrite")),
		sample(700, 11, "active", text("Client"), text("ClientWrite")),
		sample(1100, 22, "active", nil, nil),
		sample(2650, 11, "idle in transaction", text("Client"), text("ClientRead")),
		sample(3100, 11, "active", nil, nil),
	}

	got := fillTimings([]pgrelay.Transaction{second, early, first, run}, reads, samples, after)
	if len(got) != 2 || got[0].Conn != 1 || got[1].Conn != 2 {
		t.Fatalf("the fill timings = %+v; want the first fill's, then the second's, and none of the run or of the fill begun before the window", got)
	}
	a, b := got[0], got[1]
	if a.PID != 11 || !a.Begin.Equal(at(0)) || !a.End.Equal(at(2750)) || a.Seconds != seconds(2750) || a.Statements != 8 || a.MoveCount != 1 || a.FetchCount != 2 || !slices.Equal(a.FetchBytes, []int64{1000, 8 << 20}) {
		t.Errorf("the first fill = backend %d from %v to %v, %v s, %d statements, %d MOVEs, %d FETCHes of %v bytes; want backend 11 for 2.75 s, 8 statements, 1 MOVE and FETCHes of 1000 and 8 MiB",
			a.PID, a.Begin, a.End, a.Seconds, a.Statements, a.MoveCount, a.FetchCount, a.FetchBytes)
	}
	if a.BackendSeconds != seconds(2390) || a.BrokerSeconds != seconds(360) || a.UnaccountedSeconds != 0 {
		t.Errorf("the first fill's backend, broker and unaccounted seconds = %v, %v, %v; want 2.39, 0.36 and 0", a.BackendSeconds, a.BrokerSeconds, a.UnaccountedSeconds)
	}
	if a.BeginCPU == nil || a.BeginCPU.Conn != 1 || a.BeginCPU.Ordinal != 4 || a.EndCPU == nil || a.EndCPU.Conn != 1 || a.EndCPU.Ordinal != 11 || a.EndCPU.Statement != "commit" {
		t.Errorf("the first fill's reads = %+v and %+v; want connection 1's at its BEGIN, ordinal 4, and at its COMMIT, ordinal 11", a.BeginCPU, a.EndCPU)
	}
	if want := map[string]int64{"usage_usec": 1250000, "user_usec": 950000, "system_usec": 300000, "nr_periods": 28, "nr_throttled": 20, "throttled_usec": 1200000}; !maps.Equal(a.CPUDelta, want) {
		t.Errorf("the first fill's cpu delta = %v, want %v", a.CPUDelta, want)
	}
	if want := []fillWait{{"active", "Client", "ClientWrite", 2}, {"active", "IO", "DataFileRead", 1}, {"idle in transaction", "Client", "ClientRead", 1}}; !slices.Equal(a.Waits, want) {
		t.Errorf("the first fill's waits = %+v, want %+v: its own backend's samples within its span alone", a.Waits, want)
	}
	if b.PID != 22 || b.Seconds != seconds(520) || b.Statements != 6 || b.MoveCount != 0 || b.FetchCount != 2 || !slices.Equal(b.FetchBytes, []int64{500, 3000}) {
		t.Errorf("the second fill = backend %d, %v s, %d statements, %d MOVEs, %d FETCHes of %v bytes; want backend 22 for 0.52 s, 6 statements, no MOVE and FETCHes of 500 and 3000",
			b.PID, b.Seconds, b.Statements, b.MoveCount, b.FetchCount, b.FetchBytes)
	}
	if b.BackendSeconds != seconds(230) || b.BrokerSeconds != seconds(30) || b.UnaccountedSeconds != seconds(260) {
		t.Errorf("the second fill's backend, broker and unaccounted seconds = %v, %v, %v; want 0.23, 0.03 and the 0.26 from its unready FETCH to its ROLLBACK", b.BackendSeconds, b.BrokerSeconds, b.UnaccountedSeconds)
	}
	if b.BeginCPU == nil || b.BeginCPU.Ordinal != 0 || b.BeginCPU.Error == "" || b.EndCPU == nil || b.EndCPU.Ordinal != 5 || b.EndCPU.Statement != "rollback" || b.CPUDelta != nil {
		t.Errorf("the second fill's reads = %+v and %+v with delta %v; want its failed BEGIN read, its ROLLBACK read and no delta", b.BeginCPU, b.EndCPU, b.CPUDelta)
	}
	if want := []fillWait{{"active", "", "", 1}}; !slices.Equal(b.Waits, want) {
		t.Errorf("the second fill's waits = %+v, want %+v", b.Waits, want)
	}
}
