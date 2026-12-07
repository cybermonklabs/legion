//go:build multiprocess

package main

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/auditexport"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/testwait"
)

func resourceHTTPLog(ctx context.Context, r *resourceRig, slot int, since, until time.Time, limit int) int {
	q := url.Values{"since": {since.UTC().Format(time.RFC3339)}, "until": {until.UTC().Format(time.RFC3339)}, "limit": {strconv.Itoa(limit)}}
	return grantLogStatus(ctx, r.brokers[slot].Addr, r.uiToken, q)
}

// grantLogStatus reads one grant-log page of the broker at addr with q as token's bearer, on a
// transport of its own, and answers its status, or 0 when no whole answer arrived. The body is
// drained, never kept.
func grantLogStatus(ctx context.Context, addr, token string, q url.Values) int {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/v1/grant-log?"+q.Encode(), nil)
	if err != nil {
		return 0
	}
	req.Header.Set("Authorization", "Bearer "+token)
	transport := &http.Transport{}
	defer transport.CloseIdleConnections()
	resp, err := (&http.Client{Transport: transport}).Do(req)
	if err != nil {
		return 0
	}
	defer resp.Body.Close()
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		return 0
	}
	return resp.StatusCode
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

// runResourceWorkConnections holds broker 0's work connections with real grant-log queries held
// at their wire Execute, without database locks, across one export round for each property:
// three beside the round's held upload, then all four. The broker ends a request at its request
// deadline, which would free a held query's connection, so each batch starts resourceRoundLead
// before the round's tick and is let go within resourceHoldBudget.
func runResourceWorkConnections(t *testing.T, in auditInputs, e *auditEvidence, selected map[string]bool, suite *resourceSuite) {
	r := newResourceRig(t, in, e, suite)
	r.start()
	r.warm()
	var mu sync.Mutex
	pending, gate := 0, make(chan struct{})
	held := make(chan uint32, 4)
	stop := r.relays[0].Steer(func(s pgrelay.StatementStart) pgrelay.Steering {
		if !resourceLogSQL(s.SQL) {
			return pgrelay.Steering{}
		}
		mu.Lock()
		defer mu.Unlock()
		if pending == 0 {
			return pgrelay.Steering{}
		}
		pending--
		held <- s.PID
		return pgrelay.Steering{Hold: gate}
	})
	defer stop()
	until := time.Now().Add(-2 * time.Hour)
	since := until.Add(-time.Minute)
	// hold sends n grant-log queries and returns once the relay holds each at its wire Execute,
	// with their backends, the channel their statuses arrive on, and what lets them go.
	hold := func(n int) (map[uint32]bool, chan int, func()) {
		let := make(chan struct{})
		mu.Lock()
		pending, gate = n, let
		mu.Unlock()
		done := make(chan int, n)
		for range n {
			go func() { done <- resourceHTTPLog(r.ctx, r, 0, since, until, 1) }()
		}
		pids := map[uint32]bool{}
		for range n {
			pids[testwait.Receive(t, "grant-log query held at its wire Execute", held)] = true
		}
		var once sync.Once
		return pids, done, func() { once.Do(func() { close(let) }) }
	}
	// answered lets n held queries go and answers whether each then answered 200.
	answered := func(done chan int, n int, let func()) bool {
		let()
		ok := true
		for range n {
			ok = testwait.Receive(t, "held grant-log query completes after work release", done) == http.StatusOK && ok
		}
		return ok
	}

	f := auditFixture{Name: "connection-release", Kind: "audit.resource.fixture", Detail: fixtureObject(fixtureMember("rewind", auditRewindValue()))}
	stageAuditFixtures(t, r.ctx, r.admin, f)
	awaitResourceRound(t, r.relays[0])
	start := time.Now()
	pids, done, let := hold(3)
	defer let()
	upload := r.stands[0].HoldNextUpload()
	defer upload.Release()
	errorsBefore := r.failedRounds(0)
	p := publishAuditFixture(t, r.ctx, r.admin, f.Name)
	// The round at the tick exports the row on the fourth work connection and holds its upload.
	// The wait ends early enough for the probe to finish within the hold budget.
	reached := testwait.Holds(max(0, time.Until(start.Add(resourceHoldBudget-5*time.Second))), 100*time.Millisecond, func() bool {
		select {
		case <-upload.Entered():
			return true
		default:
			return false
		}
	})
	probe := make(chan int, 1)
	go func() { probe <- resourceHTTPLog(r.ctx, r, 0, since, until, 1) }()
	probeStatus := 0
	free := testwait.Holds(5*time.Second, 100*time.Millisecond, func() bool {
		select {
		case probeStatus = <-probe:
			return true
		default:
			return false
		}
	})
	heldFor := time.Since(start)
	completed := answered(done, 3, let)
	if selected["work-connection-release"] {
		// The held upload is this assertion's precondition: without it nothing was observed.
		status, why := resourceGate(reached, "no export upload reached its hold while the three queries were held, so no work connection was observed held by one", len(pids) == 3 && free && probeStatus == http.StatusOK && completed)
		resourceRecord(e, selected, "work-connection-release", "three-execute-holds-and-one-upload", status, why, "three held grant-log queries plus held upload leave one work connection usable", map[string]any{"held_queries": len(pids), "upload_held": reached, "further_query_finished": free, "status": probeStatus, "held_queries_completed": completed, "held_ms": heldFor.Milliseconds(), "open_sources": resourceOpenSources(r.relays[0].Transactions())})
	}
	upload.Release()
	if _, _, waited := r.awaitRow(0, p, errorsBefore); waited != auditPass {
		t.Fatalf("resource connection fixture did not complete after upload release; failed round classes %v", auditFailedRoundClasses(r.brokers[0].Log(), errorsBefore))
	}
	if !selected["work-pool-no-fallback"] {
		return
	}

	marker := auditFixture{Name: "saturated-work-export", Kind: "audit.resource.fixture", Detail: fixtureObject(fixtureMember("text", fixtureText("work pool only")))}
	stageAuditFixtures(t, r.ctx, r.admin, marker)
	tick := awaitResourceRound(t, r.relays[0])
	start = time.Now()
	pids, done, let = hold(4)
	defer let()
	nextErrors := r.failedRounds(0)
	next := publishAuditFixture(t, r.ctx, r.admin, marker.Name)
	before := len(r.relays[0].Statements())
	releaseOK := r.release()
	// Keep all four acquisitions held across the round's tick for resourceSaturatedSpan, within
	// the hold budget. A request-pool fallback necessarily sends a source statement on another
	// backend during this span.
	end := tick.Add(resourceSaturatedSpan)
	if budget := start.Add(resourceHoldBudget); budget.Before(end) {
		end = budget
	}
	timer := time.NewTimer(time.Until(end))
	<-timer.C
	escaped := 0
	for _, s := range r.relays[0].Statements()[before:] {
		q := sourceSQL(s.SQL)
		// Every export source transaction is READ ONLY; the ordinary release's own read-write
		// BEGIN on the request pool is no fallback. A per-row fill's or a run's statement is export
		// projection work.
		if strings.HasPrefix(q, "begin isolation level") && strings.Contains(q, " read only") || auditProjectionSQL(q) || strings.Contains(q, "from audit_generations ") {
			escaped++
		}
	}
	_, premature := resourceIndexFor(r.brokers[0], r.stands[0], next)
	heldFor = time.Since(start)
	letAt := time.Now()
	completed = answered(done, 4, let)
	// A round that waited on the saturated pool lists the generations as soon as a connection is
	// let go. With the tick inside the held span, a listing that soon is that round's.
	waited := false
	for _, began := range resourceRoundStarts(r.relays[0]) {
		waited = waited || !began.Before(letAt) && began.Sub(letAt) < resourceRoundWaited
	}
	covered := tick.Before(end)
	_, _, exported := r.awaitRow(0, next, nextErrors)
	// Observed failures decide first; a round not observed waiting on the saturated pool, or a
	// reader whose stop the daemon could not confirm, leaves the property unjudged.
	status, why := auditPass, ""
	switch {
	case len(pids) != 4 || escaped != 0 || premature || !releaseOK || !completed || exported == auditFail:
		status = auditFail
	case !covered || !waited:
		status, why = auditUnknown, "no export round was observed waiting on the saturated work pool"
	case exported == auditUnknown:
		status, why = auditUnknown, "the reader's log stream ended and docker could not say whether its container stopped"
	}
	resourceRecord(e, selected, "work-pool-no-fallback", "four-real-work-acquisitions", status, why, "saturated work waits without request-pool export fallback; ordinary CLI release continues", map[string]any{"work_backends": len(pids), "source_statements_while_saturated": escaped, "premature_export": premature, "release_ok": releaseOK, "held_queries_completed": completed, "export_after_release": exported, "failed_round_classes": auditFailedRoundClasses(r.brokers[0].Log(), nextErrors), "round_tick_held": covered, "round_waited": waited, "held_ms": heldFor.Milliseconds()})
}

func runResourceAdmittedBurst(t *testing.T, in auditInputs, e *auditEvidence, selected map[string]bool, suite *resourceSuite) {
	r := newResourceRig(t, in, e, suite)
	r.start()
	r.warm()
	r.start()
	mon := startBackendMonitor(t, r.ctx, r.dsn, r.relays...)
	errorsBefore := r.failedRounds(0)
	burst := startAuditBurst(t, r.ctx, r.admin, r.relays, func(ctx context.Context, slot int, since, until time.Time) int {
		return resourceHTTPLog(ctx, r, slot, since, until, 1)
	})
	observed := burst.AwaitFourActive()
	releaseOK := r.release()
	burst.Release()
	statuses := burst.Statuses()
	all := len(statuses) == 6
	for _, status := range statuses {
		all = all && status == http.StatusOK
	}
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
	resourceRecord(e, selected, "admitted-burst", "two-brokers-four-active-work-backends-each", status, why, "two real exporters race under three admitted grant-log reads each, four actually active work backends, live-source premise and successful releases", map[string]any{"active_backends": burst.Active, "http_statuses": statuses, "release_ok": releaseOK, "export": waited, "failed_round_classes": auditFailedRoundClasses(r.brokers[0].Log(), errorsBefore), "samples": len(samples), "sampler_error": mon.Err() != nil, "premise": premise, "queries_per_account_per_broker": 3, "admitted_burst": 20})
}
