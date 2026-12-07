//go:build multiprocess

package main

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/auditexport"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/testwait"
)

func resourceHTTPLog(ctx context.Context, r *resourceRig, slot int, since, until time.Time, limit int) int {
	return resourceHTTPPage(ctx, r, slot, since, until, limit).Status
}

// resourceHTTPPage reads one grant-log page of reader slot as the review account (grantLogPage).
func resourceHTTPPage(ctx context.Context, r *resourceRig, slot int, since, until time.Time, limit int) pageAnswer {
	q := url.Values{"since": {since.UTC().Format(time.RFC3339)}, "until": {until.UTC().Format(time.RFC3339)}, "limit": {strconv.Itoa(limit)}}
	a := grantLogPage(ctx, r.brokers[slot].Addr, r.uiToken, q)
	a.Slot = slot
	return a
}
func runResourceConnections(t *testing.T, in auditInputs, e *auditEvidence, selected map[string]bool, suite *resourceSuite) {
	if selected["work-connection-release"] || selected["work-pool-no-fallback"] {
		runResourceWorkConnections(t, in, e, selected, suite)
	}
	if selected["admitted-burst"] {
		runResourceAdmittedBurst(t, in, e, selected, suite)
	}
}

// resourceRoundLead is how long before an export round's tick a batch of work-connection holds
// starts: time to send and hold its grant-log queries and publish the row the round must find.
const resourceRoundLead = 10 * time.Second

// resourceSaturatedSpan is how long past an export round's tick the four saturating holds stay.
// The round, and the lag sample that ticks with it, ask the work pool for a connection at the
// tick, so a request-pool fallback sends its source statement on another backend within the span.
const resourceSaturatedSpan = 15 * time.Second

// resourceHoldBudget is the longest a grant-log query is held: well inside the broker's request
// deadline, which would otherwise end the held query and free its work connection while the proof
// still counts it held.
const resourceHoldBudget = wire.RequestDeadline - 10*time.Second

// resourceRoundWaited is how soon after the saturating holds are let go a round that waited on
// the work pool lists the source generations; the next tick is most of an export interval off.
const resourceRoundWaited = 5 * time.Second

// resourceRoundStarts answers when each export round the relay saw began, earliest first: a
// round opens with its listing of the source generations (store.ListAuditExportGenerations).
func resourceRoundStarts(relay *pgrelay.Relay) []time.Time {
	var starts []time.Time
	for _, s := range relay.Statements() {
		if strings.HasPrefix(sourceSQL(s.SQL), "select id from audit_generations order by ") {
			starts = append(starts, s.Start)
		}
	}
	slices.SortFunc(starts, time.Time.Compare)
	return starts
}

// awaitResourceRound waits until resourceRoundLead before the next tick of the exporter behind
// relay that is at least that far off, and answers that tick. The exporter drains once as it
// starts and then on a ticker of auditexport.ExportInterval (auditexport.Exporter.Run), so its
// ticks follow the first round the relay saw while no round runs past a tick.
func awaitResourceRound(t *testing.T, relay *pgrelay.Relay) time.Time {
	t.Helper()
	starts := resourceRoundStarts(relay)
	if len(starts) == 0 {
		t.Fatal("the relay saw no export round begin")
	}
	tick := starts[0]
	for time.Until(tick) < resourceRoundLead {
		tick = tick.Add(auditexport.ExportInterval)
	}
	timer := time.NewTimer(time.Until(tick.Add(-resourceRoundLead)))
	<-timer.C
	return tick
}

// resourceRoundOrDiscovery reports whether a statement is an export round's listing of the source
// generations or a discovery's read of a generation's state: the first work a round that waited
// on the work pool sends once a connection is let go, whether it was waiting at its listing or,
// its listing done before the pool filled, at its discovery.
func resourceRoundOrDiscovery(sql string) bool {
	q := sourceSQL(sql)
	return strings.HasPrefix(q, "select id from audit_generations order by ") || strings.Contains(q, "from audit_generations g join audit_export_cursor")
}

// runResourceWorkConnections holds broker 0's work connections at their wire Execute, without
// database locks, across one export round for each property, the holders sized from the bound.
// work-connection-release: the round's held upload beside the bound's page reads, and a real lag
// sample, the further work acquisition, must acquire the connection the upload released and
// complete; it needs every work connection but one held, the bound's pages alone since the lag
// sampler is its probe. work-pool-no-fallback: the bound's page reads and the real lag sampler held
// at its Execute hold every work connection across the round's tick, and the round waits without a
// request-pool fallback. An arm whose holders the harness cannot reach is UNKNOWN, naming the
// bound, the holders needed and the holders reached. The broker ends a request at its request
// deadline, which would free a held page read's connection, so each hold is let go within
// resourceHoldBudget.
func runResourceWorkConnections(t *testing.T, in auditInputs, e *auditEvidence, selected map[string]bool, suite *resourceSuite) {
	r := newResourceRig(t, in, e, suite)
	r.start()
	r.warm()
	until := time.Now().Add(-2 * time.Hour)
	since := until.Add(-time.Minute)
	read := func() int { return resourceHTTPLog(r.ctx, r, 0, since, until, 1) }
	// answered reports whether every status is 200 and there are n of them.
	answered := func(statuses []int, n int) bool {
		ok := len(statuses) == n
		for _, status := range statuses {
			ok = ok && status == http.StatusOK
		}
		return ok
	}

	f := auditFixture{Name: "connection-release", Kind: "audit.resource.fixture", Detail: fixtureObject(fixtureMember("rewind", auditRewindValue()))}
	stageAuditFixtures(t, r.ctx, r.admin, f)
	tick := awaitResourceRound(t, r.relays[0])
	upload := r.stands[0].HoldNextUpload()
	defer upload.Release()
	errorsBefore := r.failedRounds(0)
	p := publishAuditFixture(t, r.ctx, r.admin, f.Name)
	// The round at the tick exports the row and holds its upload.
	reached := testwait.Holds(max(0, time.Until(tick.Add(2*resourceRoundLead))), 100*time.Millisecond, func() bool {
		select {
		case <-upload.Entered():
			return true
		default:
			return false
		}
	})
	releaseNeeded := store.WorkPoolSize - 1
	if selected["work-connection-release"] {
		const expected = "every work connection but one held at Execute beside the round's held upload leaves the connection the upload released to a real lag sample, which completes"
		observed := map[string]any{"bound": pageBound, "holders_needed": releaseNeeded, "holders_reached": pageBound, "upload_held": reached}
		switch {
		case pageBound < releaseNeeded:
			resourceRecord(e, selected, "work-connection-release", "bound-pages-and-one-upload", auditUnknown, "the bound's pages are fewer than the holders the arm needs, and the lag sampler is its probe", expected, observed)
		case !reached:
			// The held upload is this assertion's precondition: without it nothing was observed.
			resourceRecord(e, selected, "work-connection-release", "bound-pages-and-one-upload", auditUnknown, "no export upload reached its hold, so no work connection was observed held by one", expected, observed)
		default:
			start := time.Now()
			held := holdPages(r.relays[0], pageBound)
			held.send(read)
			heldAll := held.await(20 * time.Second)
			heldAt := time.Now()
			// The lag sample due next is the further acquisition; it is due within one sample
			// interval, inside the hold budget.
			var sample pgrelay.Transaction
			free := testwait.Holds(max(0, time.Until(start.Add(resourceHoldBudget-time.Second))), 100*time.Millisecond, func() bool {
				var ok bool
				sample, ok = lagSampleBetween(r.relays[0], heldAt, time.Now())
				return ok
			})
			heldFor := time.Since(start)
			statuses := held.letGo(30 * time.Second)
			completed := answered(statuses, pageBound)
			observed["held_queries"], observed["further_lag_sample_finished"], observed["held_statuses"], observed["held_queries_completed"], observed["held_ms"], observed["open_sources"] = held.reached, free, statuses, completed, heldFor.Milliseconds(), resourceOpenSources(r.relays[0].Transactions())
			if free {
				observed["lag_sample_seconds"] = sample.End.Sub(sample.Begin).Seconds()
			}
			status, why := resourceGate(heldAll, "the bound's page reads never all reached their hold", free && completed)
			resourceRecord(e, selected, "work-connection-release", "bound-pages-and-one-upload", status, why, expected, observed)
		}
	}
	upload.Release()
	if _, _, waited := r.awaitRow(0, p, errorsBefore); waited != auditPass {
		t.Fatalf("resource connection fixture did not complete after upload release; failed round classes %v", auditFailedRoundClasses(r.brokers[0].Log(), errorsBefore))
	}
	if !selected["work-pool-no-fallback"] {
		return
	}

	const saturatedExpected = "saturated work waits without request-pool export fallback; ordinary CLI release continues"
	saturated := map[string]any{"bound": pageBound, "holders_needed": store.WorkPoolSize, "holders_reached": pageBound + 1}
	if pageBound+1 < store.WorkPoolSize {
		resourceRecord(e, selected, "work-pool-no-fallback", "bound-pages-and-lag-sample", auditUnknown, "the bound's pages and the lag sampler are fewer than the work pool's connections", saturatedExpected, saturated)
		return
	}
	marker := auditFixture{Name: "saturated-work-export", Kind: "audit.resource.fixture", Detail: fixtureObject(fixtureMember("text", fixtureText("work pool only")))}
	stageAuditFixtures(t, r.ctx, r.admin, marker)
	tick = awaitResourceRound(t, r.relays[0])
	start := time.Now()
	// The lag sample that ticks with the round takes the work connection the bound's pages leave,
	// or takes it as soon as the round's listing gives it back; either way every work connection is
	// held from then on, the sample's own context outlasting the saturated span.
	sampler := holdLagSampler(r.relays[0])
	defer sampler.stop()
	held := holdPages(r.relays[0], pageBound)
	held.send(read)
	heldAll := held.await(20 * time.Second)
	nextErrors := r.failedRounds(0)
	next := publishAuditFixture(t, r.ctx, r.admin, marker.Name)
	releaseOK := r.release()
	// Keep every acquisition held across the round's tick for resourceSaturatedSpan, within the
	// hold budget. A request-pool fallback necessarily sends a source statement on another
	// backend during this span.
	end := tick.Add(resourceSaturatedSpan)
	if budget := start.Add(resourceHoldBudget); budget.Before(end) {
		end = budget
	}
	sampled := sampler.await(max(0, time.Until(end)))
	timer := time.NewTimer(time.Until(end))
	<-timer.C
	escaped := 0
	for _, s := range r.relays[0].Statements() {
		if !sampled || !s.Start.After(sampler.At) || held.Conns[s.Conn] || s.Conn == sampler.Conn {
			continue
		}
		q := sourceSQL(s.SQL)
		// Every export source transaction is READ ONLY; the ordinary release's own read-write
		// BEGIN on the request pool is no fallback. A per-row fill's or a run's statement is export
		// projection work.
		if strings.HasPrefix(q, "begin isolation level") && strings.Contains(q, " read only") || auditProjectionSQL(q) || strings.Contains(q, "from audit_generations ") {
			escaped++
		}
	}
	_, premature := resourceIndexFor(r.brokers[0], r.stands[0], next)
	heldFor := time.Since(start)
	letAt := time.Now()
	statuses := held.letGo(30 * time.Second)
	completed := answered(statuses, pageBound)
	// A round that waited on the saturated pool sends its listing, or its discovery when its
	// listing came before the pool filled, as soon as a connection is let go. With the tick inside
	// the held span, such a statement that soon is that round's.
	waited := false
	for _, s := range r.relays[0].Statements() {
		waited = waited || resourceRoundOrDiscovery(s.SQL) && !s.Start.Before(letAt) && s.Start.Sub(letAt) < resourceRoundWaited
	}
	// The pool filled at the tick: the sample that ticks with the round took its hold then.
	covered := tick.Before(end) && sampled && sampler.At.Sub(tick) < 2*time.Second
	_, _, exported := r.awaitRow(0, next, nextErrors)
	// Observed failures decide first; holders not in place, a round not observed waiting on the
	// saturated pool, or a reader whose stop the daemon could not confirm, leave the property
	// unjudged.
	status, why := auditPass, ""
	switch {
	case !heldAll || !sampled || !sampler.intact(letAt):
		status, why = auditUnknown, "a holder was not in place for the whole saturated span"
	case escaped != 0 || premature || !releaseOK || !completed || exported == auditFail:
		status = auditFail
	case !covered || !waited:
		status, why = auditUnknown, "no export round was observed waiting on the saturated work pool"
	case exported == auditUnknown:
		status, why = auditUnknown, "the reader's log stream ended and docker could not say whether its container stopped"
	}
	saturated["held_pages"], saturated["lag_sample_held"], saturated["source_statements_while_saturated"], saturated["premature_export"], saturated["release_ok"], saturated["held_queries_completed"], saturated["export_after_release"], saturated["failed_round_classes"], saturated["round_tick_held"], saturated["round_waited"], saturated["held_ms"] = held.reached, sampled, escaped, premature, releaseOK, completed, exported, auditFailedRoundClasses(r.brokers[0].Log(), nextErrors), covered, waited, heldFor.Milliseconds()
	resourceRecord(e, selected, "work-pool-no-fallback", "bound-pages-and-lag-sample", status, why, saturatedExpected, saturated)
}

func runResourceAdmittedBurst(t *testing.T, in auditInputs, e *auditEvidence, selected map[string]bool, suite *resourceSuite) {
	r := newResourceRig(t, in, e, suite)
	r.start()
	r.warm()
	r.start()
	mon := startBackendMonitor(t, r.ctx, r.dsn, r.relays...)
	// Each broker's real account-bucket refusal, the one refusal a burst page past the bound may
	// answer (page-bound-refusal's), captured before the burst and its bucket left to fill again.
	refs := map[int]pageRefusal{}
	for slot, b := range r.brokers {
		if ref, _, ok := accountRefusal(r.ctx, b.Addr); ok {
			refs[slot] = ref
		}
	}
	refill := time.NewTimer(accountRefill())
	<-refill.C
	errorsBefore := r.failedRounds(0)
	burst := startAuditBurst(t, r.ctx, r.admin, r.relays, func(ctx context.Context, slot int, since, until time.Time) pageAnswer {
		return resourceHTTPPage(ctx, r, slot, since, until, 1)
	})
	observed := burst.AwaitActive()
	releaseOK := r.release()
	burst.Release()
	answers := burst.Answers()
	all := burstAnswered(answers, len(r.relays), refs)
	statuses := burstStatuses(answers)
	_, _, waited := r.awaitRow(0, burst.Fixture, errorsBefore)
	mon.Stop()
	// The brokers still serve, so a source transaction may be running now: the suite's rule judges
	// only an observed end, or a transaction already past its premise.
	samples, probes, at := mon.Samples(), mon.Probes(), time.Now()
	premise := make([]resourcePremise, 0, len(r.relays))
	duration, unobserved, xid := 0, 0, 0
	for _, relay := range r.relays {
		// Mid-run: these relays are the suite's, so its final check judges a running one again.
		j := judgeResourcePremise(relay.Transactions(), relay.Connections(), samples, probes, at, false)
		premise = append(premise, j)
		duration, unobserved, xid = duration+len(j.Duration), unobserved+len(j.Unobserved), xid+len(j.XID)
	}
	within, noXID := resourcePremiseVerdicts(duration, unobserved, xid, len(samples), mon.Err())
	status, why := auditPass, ""
	switch {
	case !observed || !all || !releaseOK || waited == auditFail || within == auditFail || noXID == auditFail:
		status = auditFail
	case waited == auditUnknown || within == auditUnknown || noXID == auditUnknown:
		status, why = auditUnknown, "the reader's stop, the 100-ms sampler, or the end of a transaction without a confirmed end was not observed"
	}
	resourceRecord(e, selected, "admitted-burst", "two-brokers-four-active-work-backends-each", status, why, "two real exporters race under three admitted grant-log reads each, the bound's pages and the fill actually active (four work backends at a bound of 3), each page answered 200 or, past the bound, its broker's account-bucket refusal, live-source premise and successful releases", map[string]any{"active_backends": burst.Active, "active_wanted": burstActive, "http_statuses": statuses, "release_ok": releaseOK, "export": waited, "failed_round_classes": auditFailedRoundClasses(r.brokers[0].Log(), errorsBefore), "samples": len(samples), "sampler_error": mon.Err() != nil, "premise": premise, "queries_per_account_per_broker": burstPages, "admitted_burst": 20})
}
