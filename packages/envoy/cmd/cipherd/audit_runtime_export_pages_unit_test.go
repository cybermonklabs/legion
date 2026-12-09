//go:build multiprocess

package main

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The page-bound judgments, apart from the brokers and the load that feed them.

// The two reads that carry the grant log's facts join, as the relay records them: the grant-log
// page's (store.readGrantLog) and AppendAudit's facts read of the rows it is about to write
// (store.projectFactsQuery). Each is cut to the parts that tell one from the other.
const (
	pageReadSQL  = "select a.id, a.at, a.kind, a.actor,\n\t\tcoalesce(a.enrollment_id::text, ''), coalesce(a.request_id::text, ''), coalesce(a.grant_id::text, ''),\n\t\tcoalesce(e.kind, ''), s.secrets, a.detail\n\tfrom audit a\n\tleft join enrollments e on e.id = a.enrollment_id\n\tleft join requests r on r.id = a.request_id\n\twhere a.at >= $1 and a.at < $2 and a.id > $3\n\torder by a.id\n\tlimit $4"
	factsReadSQL = "select coalesce(e.kind, ''), coalesce(e.session_id, ''),\n\t\ts.secrets,\n\t\ta.enrollment_id is null or e.id is not null, a.request_id is null or r.id is not null\n\tfrom (select k.enrollment_id::uuid as enrollment_id, k.request_id::uuid as request_id, k.n\n\t\tfrom unnest($1::text[], $2::text[]) with ordinality as k(enrollment_id, request_id, n)) a\n\tleft join enrollments e on e.id = a.enrollment_id\n\tleft join requests r on r.id = a.request_id\n\torder by a.n"
)

// A request's audit write reads the same facts join as a page: only the page's own read is a page,
// so neither the burst nor a page count holds or counts an audit write's facts read.
func TestTheGrantLogPageMatcherTakesNoAuditWriteForAPage(t *testing.T) {
	t.Parallel()
	if !resourceLogSQL(pageReadSQL) {
		t.Error("the grant-log page's read is not taken for a page")
	}
	if resourceLogSQL(factsReadSQL) {
		t.Error("AppendAudit's facts read, which carries the same join, is taken for a page")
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
					unrelated = append(unrelated, fetch(slot, "audit_projection_run_v1"))
				}
			}
			testwait.Eventually(t, "two unrelated active run FETCHes per relay", func() bool {
				var active int
				if err := db.QueryRow(ctx, "select count(*) from pg_stat_activity where pid=any($1) and state='active' and query like 'fetch %audit_projection_run_v1%'", unrelated).Scan(&active); err != nil {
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
				fetch(slot, "audit_projection_v1")
				for range burstPages {
					if got := testwait.Receive(t, "burst read launched by the relay FETCH", launches); got != slot {
						t.Fatalf("relay %d launched a read for slot %d", slot, got)
					}
				}
				testwait.Eventually(t, "the complete relay launch group", func() bool {
					return int(burst.launched.Load()) == (slot+1)*burstPages
				})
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
