//go:build multiprocess

package main

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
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
		r := newResourceRig(t, in, e, suite)
		r.start()
		r.warm()
		release := make(chan struct{})
		var once sync.Once
		defer once.Do(func() { close(release) })
		var limit atomic.Int32
		limit.Store(3)
		var count atomic.Int32
		held := make(chan uint32, 4)
		stop := r.relays[0].Steer(func(s pgrelay.StatementStart) pgrelay.Steering {
			if resourceLogSQL(s.SQL) && count.Load() < limit.Load() {
				count.Add(1)
				held <- s.PID
				return pgrelay.Steering{Hold: release}
			}
			return pgrelay.Steering{}
		})
		defer stop()
		until := time.Now().Add(-2 * time.Hour)
		since := until.Add(-time.Minute)
		done := make(chan int, 4)
		for range 3 {
			go func() { done <- resourceHTTPLog(r.ctx, r, 0, since, until, 1) }()
		}
		pids := map[uint32]bool{}
		for range 3 {
			pids[testwait.Receive(t, "grant-log query held at its wire Execute", held)] = true
		}
		upload := r.stands[0].HoldNextUpload()
		defer upload.Release()
		f := auditFixture{Name: "connection-release", Kind: "audit.resource.fixture", Detail: fixtureObject(fixtureMember("rewind", auditRewindValue()))}
		stageAuditFixtures(t, r.ctx, r.admin, f)
		errorsBefore := r.failedRounds(0)
		p := publishAuditFixture(t, r.ctx, r.admin, f.Name)
		reached := testwait.Holds(testwait.Bounded(t, 3*time.Minute, time.Second), 100*time.Millisecond, func() bool {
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
		// The held upload is this assertion's precondition: without it nothing was observed.
		status, why := resourceGate(reached, "no export upload reached its hold, so no work connection was observed held by one", len(pids) == 3 && free && probeStatus == http.StatusOK)
		resourceRecord(e, selected, "work-connection-release", "three-execute-holds-and-one-upload", status, why, "three held grant-log queries plus held upload leave one work connection usable", map[string]any{"held_queries": len(pids), "upload_held": reached, "further_query_finished": free, "status": probeStatus, "open_sources": resourceOpenSources(r.relays[0].Transactions())})
		upload.Release()
		if _, _, waited := r.awaitRow(0, p, errorsBefore); waited != auditPass {
			t.Fatal("resource connection fixture did not complete after upload release")
		}
		if selected["work-pool-no-fallback"] {
			limit.Store(4)
			go func() { done <- resourceHTTPLog(r.ctx, r, 0, since, until, 1) }()
			fourth := testwait.Receive(t, "fourth work acquisition held at Execute", held)
			pids[fourth] = true
			marker := auditFixture{Name: "saturated-work-export", Kind: "audit.resource.fixture", Detail: fixtureObject(fixtureMember("text", fixtureText("work pool only")))}
			stageAuditFixtures(t, r.ctx, r.admin, marker)
			nextErrors := r.failedRounds(0)
			next := publishAuditFixture(t, r.ctx, r.admin, marker.Name)
			start := time.Now()
			before := len(r.relays[0].Statements())
			releaseOK := r.release()
			// Keep all acquisitions held across a normal export round and sampler interval. A request
			// pool fallback necessarily sends a source statement on another backend during this span.
			timer := time.NewTimer(61 * time.Second)
			<-timer.C
			escaped := 0
			for _, s := range r.relays[0].Statements()[before:] {
				q := sourceSQL(s.SQL)
				if strings.HasPrefix(q, "begin isolation level") || strings.Contains(q, "audit_projection_v1") || strings.Contains(q, "from audit_generations ") {
					escaped++
				}
			}
			_, premature := resourceIndexFor(r.brokers[0], r.stands[0], next)
			once.Do(func() { close(release) })
			completed := true
			for range 4 {
				completed = completed && testwait.Receive(t, "held grant-log query completes after work release", done) == http.StatusOK
			}
			_, _, exported := r.awaitRow(0, next, nextErrors)
			// Observed failures decide first; a reader whose stop docker could not confirm leaves
			// the export after release unjudged.
			status, why := auditPass, ""
			switch {
			case len(pids) != 4 || escaped != 0 || premature || !releaseOK || !completed || exported == auditFail:
				status = auditFail
			case exported == auditUnknown:
				status, why = auditUnknown, "the reader's log stream ended and docker could not say whether its container stopped"
			}
			resourceRecord(e, selected, "work-pool-no-fallback", "four-real-work-acquisitions", status, why, "saturated work waits without request-pool export fallback; ordinary CLI release continues", map[string]any{"work_backends": len(pids), "source_statements_while_saturated": escaped, "premature_export": premature, "release_ok": releaseOK, "held_queries_completed": completed, "export_after_release": exported, "held_ms": time.Since(start).Milliseconds()})
		} else {
			once.Do(func() { close(release) })
			for range 3 {
				if status := testwait.Receive(t, "grant-log held query cleanup", done); status != http.StatusOK {
					t.Errorf("grant-log status=%d", status)
				}
			}
		}
	}
	if selected["admitted-burst"] {
		runResourceAdmittedBurst(t, in, e, selected, suite)
	}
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
	resourceRecord(e, selected, "admitted-burst", "two-brokers-four-active-work-backends-each", status, why, "two real exporters race under three admitted grant-log reads each, four actually active work backends, live-source premise and successful releases", map[string]any{"active_backends": burst.Active, "http_statuses": statuses, "release_ok": releaseOK, "export": waited, "samples": len(samples), "sampler_error": mon.Err() != nil, "premise": premise, "queries_per_account_per_broker": 3, "admitted_burst": 20})
}
