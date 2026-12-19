//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func TestR1DaemonWaitSpanLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	mode := w1CoreSelect(t, "daemon-wait-span", "")
	t.Run("shared-55m-2m-15m", func(t *testing.T) { w1SpanRun(t, mode, false) })
	t.Run("isolated-ordinary-start-bound", func(t *testing.T) {
		f := w1CoreNewFleet(t, "daemon-wait-span", mode, true)
		s := f.start("ready", true)
		f.r.apiProxy.set(s.pod, "*", w1APIRefuse)
		f.quietReads()
		f.bounded(s, "span-isolated")
		f.e.logs()
	})
}

func TestR1DaemonWaitSpanClientHourControlLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	mode := w1CoreSelect(t, "daemon-wait-span", "client-one-hour")
	w1SpanRun(t, mode, true)
}

func w1SpanRun(t *testing.T, mode w1CoreMode, control bool) {
	f := w1CoreNewFleet(t, "daemon-wait-span", mode, true)
	s := f.start("ready", true)
	before := f.e.snapshot("span-before")
	from := f.r.daemon.count()
	readyBegan := s.exchange.RequestedAt
	f.e.event("span-inputs", map[string]any{"first_ready_attempt": readyBegan, "original_session": s.session,
		"original_generation": s.identity.pane.spec.Generation, "control": control, "original_registration_due": s.due})
	f.refuseAll()
	first := time.Now()
	f.wait("span-first-outage", first.Add(mode.delay(55*time.Minute, 2*time.Minute)), s)
	firstEpisode := f.awaitEpisodes(from, 1, false)
	if firstEpisode[0].end != (time.Time{}) {
		t.Fatal("first shared episode ended before a recovery")
	}
	f.serveReporters(false)
	gapStarted := time.Now()
	f.wait("span-reporter-only-gap", gapStarted.Add(mode.delay(2*time.Minute, 40*time.Second)), s)
	gapEnded := time.Now()
	recovered := f.awaitEpisodes(from, 1, true)
	f.credit(s, recovered)
	for _, token := range f.reporters {
		found := false
		for _, exchange := range f.r.apiProxy.records() {
			if exchange.Claim == token && exchange.Route == w1CoreOwed && exchange.Lease && exchange.UpstreamStatus == 200 &&
				!exchange.RequestedAt.Before(gapStarted) && exchange.RequestedAt.Before(gapEnded) {
				found = true
			}
		}
		if !found {
			t.Fatalf("reporter %s made no real scheduled owed read in the recovery gap", token)
		}
	}
	w1SpanNoReady(t, f, s, gapStarted, gapEnded)
	f.e.event("span-reporter-gap", map[string]any{"start": gapStarted, "end": gapEnded, "successful_third_ready": false})
	f.refuseAll()
	second := time.Now()
	var stoppedAt time.Time
	until := second.Add(mode.delay(15*time.Minute, 2*time.Minute))
	if control && !mode.smoke {
		w1CoreUntil(t, until, func() {
			for token, identity := range f.processes {
				identity.same(t, f.r, token)
			}
			if !s.identity.pane.running() && stoppedAt.IsZero() {
				stoppedAt = time.Now()
				f.e.event("client-hour-original-process-end", map[string]any{"claim": s.token, "at": stoppedAt,
					"ready_elapsed": stoppedAt.Sub(readyBegan).String(), "second_outage_start": second})
			}
		})
		f.e.snapshot("span-control-second-outage-end")
	} else {
		f.wait("span-second-outage", until, s)
	}
	if control && !mode.smoke {
		if stoppedAt.IsZero() || stoppedAt.Before(second) || stoppedAt.Before(readyBegan.Add(w1CoreHour)) || stoppedAt.After(readyBegan.Add(w1CoreHour+time.Minute)) {
			t.Fatalf("client-one-hour mutation did not stop the original start at its own hour inside the second outage: ready=%s second=%s stop=%s", readyBegan, second, stoppedAt)
		}
		w1SpanNoReady(t, f, s, readyBegan, time.Now())
		body, err := os.ReadFile(s.identity.pane.log)
		if err != nil {
			t.Fatal(err)
		}
		expired := false
		for line := range strings.SplitSeq(string(body), "\n") {
			begin := strings.Index(line, `{"event":"daemon_wait"`)
			if begin < 0 {
				continue
			}
			var entry struct {
				Event      string  `json:"event"`
				Phase      string  `json:"phase"`
				Operation  string  `json:"operation"`
				Outcome    string  `json:"outcome"`
				Claim      string  `json:"claimToken"`
				Session    string  `json:"sessionId"`
				Generation uint64  `json:"generation"`
				Elapsed    float64 `json:"elapsedDaemonWaitMs"`
			}
			if json.Unmarshal([]byte(line[begin:]), &entry) != nil {
				continue
			}
			if entry.Event == "daemon_wait" && entry.Phase == "end" && entry.Operation == "claims/ready" &&
				entry.Outcome == "expired" && entry.Claim == string(s.token) && entry.Session == s.session &&
				entry.Generation == s.identity.pane.spec.Generation && entry.Elapsed >= float64((w1CoreHour-time.Second).Milliseconds()) &&
				entry.Elapsed <= float64((w1CoreHour+time.Minute).Milliseconds()) {
				expired = true
				f.e.event("client-hour-expired-ready", entry)
			}
		}
		if !expired {
			t.Fatal("the original worker emitted no correlated hour-expired ready record before its self-stop")
		}
		f.e.event("client-hour-negative-control-observed", map[string]any{"claim": s.token, "session": s.session,
			"generation": s.identity.pane.spec.Generation, "ready_began": readyBegan, "stopped": stoppedAt, "pane_log": s.identity.pane.log})
		f.serveAll()
		f.e.logs()
		return
	}
	f.serveReporters(false)
	episodes := f.awaitEpisodes(from, 2, true)
	for _, episode := range episodes {
		if episode.witness&1 == 0 || episode.pods < 2 {
			t.Fatalf("span interval was not confirmed by independent reporter pods: %+v", episode)
		}
		contact := false
		for _, line := range f.r.daemon.matching(func(line loggedRecord) bool {
			return line.Message == "daemon contact witness" && line.Attrs["witness"] == "worker" && line.Attrs["action"] == "contact"
		}) {
			if (line.Attrs["claim"] == string(f.reporters[0]) || line.Attrs["claim"] == string(f.reporters[1])) &&
				w1CoreParseTime(t, line.Attrs["at"]).Equal(episode.end) {
				contact = true
			}
		}
		if !contact {
			t.Fatalf("episode %d was not ended by actual reporter contact", episode.sequence)
		}
	}
	effectiveDue := f.credit(s, episodes)
	f.serveAll()
	f.r.awaitReady(s.token)
	s.same(f)
	if held := f.r.claim(s.token); held.LastReady == nil || held.LastReady.Before(until) {
		t.Fatalf("third ready did not apply after full recovery: %+v", held)
	}
	f.e.snapshot("span-third-ready")
	if !mode.smoke {
		f.wait("span-past-original-and-adjusted-deadlines", effectiveDue.Add(w1CoreMargin), s)
	}
	w1CoreNoCharge(t, f.r, from, w1CoreOnly(before, append(f.reporters, s.token)...))
	w1CoreNoWatch(t, f.r, append(f.reporters, s.token)...)
	w1SpanNoReady(t, f, s, gapStarted, gapEnded)
	f.e.snapshot("span-final")
	f.e.logs()
}

func w1SpanNoReady(t *testing.T, f *w1CoreFleet, s *w1CoreStart, start, end time.Time) {
	t.Helper()
	attempts := 0
	for _, exchange := range f.r.apiProxy.records() {
		if exchange.Claim != s.token || exchange.Session != s.session || exchange.Route != w1CoreReady || exchange.RequestedAt.Before(start) || !exchange.RequestedAt.Before(end) {
			continue
		}
		attempts++
		f.e.event("pending-ready-attempt", exchange)
		if exchange.UpstreamStatus >= 200 && exchange.UpstreamStatus < 300 {
			t.Fatalf("third ready succeeded inside the excluded interval: %+v", exchange)
		}
	}
	if attempts == 0 {
		t.Fatalf("no original ready attempts were recorded between %s and %s", start, end)
	}
	for _, line := range f.r.daemon.matching(func(line loggedRecord) bool {
		return line.Attrs["claim"] == string(s.token) && line.Message == "daemon contact lease" && line.Attrs["action"] == "ready"
	}) {
		origin := w1CoreParseTime(t, line.Attrs["origin"])
		if !origin.Before(start) && origin.Before(end) && w1CoreNumber(line.Attrs["generation"]) == float64(s.identity.pane.spec.Generation) {
			t.Fatalf("the daemon applied the original ready during the excluded interval: %s %+v", fmt.Sprint(line.Message), line.Attrs)
		}
	}
}
