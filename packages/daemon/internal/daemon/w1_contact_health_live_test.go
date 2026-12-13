//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestR1DaemonWaitHTTPLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	mode := w1CoreSelect(t, "daemon-wait-http", "")
	f := w1CoreNewFleet(t, "daemon-wait-http", mode, true)
	s := f.start("lost-register", true)
	f.quietReads()
	before := f.e.snapshot("before-first-http-outage")
	from := f.r.daemon.count()
	f.refuseAll()
	first := time.Now()
	s.gate.resume()
	f.e.event("lost-register-answer", map[string]any{"exchange": s.exchange, "applied_session": s.session})
	f.wait("first-http-outage", first.Add(mode.delay(w1CoreOutage, 2*time.Minute)), s)
	ready := f.r.apiProxy.armClaim(s.token, s.pod, w1CoreReady, w1APIRequest, w1APIRefuse)
	f.serveReporters(true)
	f.r.apiProxy.set(s.pod, w1CoreRegister, w1APIForward)
	attempt := ready.await(t)
	if attempt.Session != s.session || f.r.claim(s.token).Session != s.session || f.r.claim(s.token).State != string(supervise.StateRegistered) {
		t.Fatalf("repeated registration did not leave the original session holding a usable secret: %+v", attempt)
	}
	firstEpisodes := f.awaitEpisodes(from, 1, true)
	f.credit(s, firstEpisodes)
	f.e.snapshot("between-http-outages")
	f.refuseAll()
	second := time.Now()
	ready.resume()
	f.wait("second-http-outage", second.Add(mode.delay(w1CoreOutage, 2*time.Minute)), s)
	f.serveReporters(true)
	episodes := f.awaitEpisodes(from, 2, true)
	f.e.snapshot("after-second-http-outage")
	due := f.credit(s, episodes)
	f.serveAll()
	f.r.awaitReady(s.token)
	s.same(f)
	f.e.snapshot("http-ready")
	if !mode.smoke {
		f.wait("past-adjusted-http-deadline", due.Add(w1CoreMargin), s)
	}
	w1CoreNoCharge(t, f.r, from, w1CoreOnly(before, append(f.reporters, s.token)...))
	w1CoreNoWatch(t, f.r, append(f.reporters, s.token)...)
	f.e.snapshot("http-final")
	f.e.logs()
}

func TestR1DaemonWaitHealthQuietLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	mode := w1CoreSelect(t, "daemon-wait-health-quiet", "")
	for _, scenario := range []struct {
		name, start string
		reporters   bool
	}{
		{"healthy-quiet-never-ready", "ready", true},
		{"lone-never-registering", "register", false},
		{"no-progress-no-outage", "hello", false},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			f := w1CoreNewFleet(t, "daemon-wait-health-quiet", mode, scenario.reporters)
			s := f.start(scenario.start, true)
			if scenario.reporters {
				f.quietReads()
			}
			f.bounded(s, scenario.name)
			f.e.logs()
		})
	}
}

func TestR1DaemonWaitHealthWitnessLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	mode := w1CoreSelect(t, "daemon-wait-health-witness", "")
	t.Run("previously-good-probe-no-reporters", func(t *testing.T) {
		f := w1CoreNewFleet(t, "daemon-wait-health-witness", mode, false)
		s := f.start("register", true)
		from := f.r.daemon.count()
		before := f.e.snapshot("probe-only-before")
		f.refuseAll()
		started := time.Now()
		f.wait("probe-only-path-outage", started.Add(mode.delay(w1CoreOutage, 2*time.Minute)), s)
		f.r.apiProxy.set(w1WitnessPod, "/healthz", w1APIForward)
		episodes := f.awaitEpisodes(from, 1, true)
		if episodes[0].witness != 2 || episodes[0].pods != 0 {
			t.Fatalf("no-reporters interval was not probe-only: %+v", episodes[0])
		}
		f.credit(s, episodes)
		f.serveAll()
		f.r.awaitReady(s.token)
		s.same(f)
		w1CoreNoCharge(t, f.r, from, w1CoreOnly(before, s.token))
		w1CoreNoWatch(t, f.r, s.token)
		f.e.snapshot("probe-only-recovered")
		f.e.logs()
	})
	t.Run("unqualified-probe-lone-start", func(t *testing.T) {
		f := w1CoreNewFleet(t, "daemon-wait-health-witness", mode, false)
		f.r.apiProxy.set(w1WitnessPod, "/healthz", w1APIRefuse)
		s := f.start("register", false)
		f.bounded(s, "unqualified-probe")
		f.e.logs()
	})
	t.Run("one-pod-path-loss-good-probe", func(t *testing.T) {
		f := w1CoreNewFleet(t, "daemon-wait-health-witness", mode, true)
		s := f.start("ready", true)
		f.r.apiProxy.set(s.pod, "*", w1APIRefuse)
		f.quietReads()
		f.bounded(s, "one-pod-isolation")
		f.e.logs()
	})
}

type w1CoreFleet struct {
	r          *rig
	e          *w1CoreEvidence
	mode       w1CoreMode
	reporters  []claim.Token
	processes  map[claim.Token]w1CoreProcess
	supervisor *supervisor
}

type w1CoreStart struct {
	token        claim.Token
	pod, session string
	identity     w1CoreProcess
	gate         *w1APIGate
	hello        *rigHelloAckGate
	exchange     w1APIExchange
	origin, due  time.Time
	from         int
	window       uint64
}

func w1CoreNewFleet(t *testing.T, row string, mode w1CoreMode, reporters bool) *w1CoreFleet {
	t.Helper()
	r, e := w1CoreNew(t, row, true)
	f := &w1CoreFleet{r: r, e: e, mode: mode, processes: map[claim.Token]w1CoreProcess{}}
	r.opts.supervising = func(sup *supervisor, _ func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
		f.supervisor = sup
	}
	if reporters {
		for i := 1; i <= 2; i++ {
			key := fmt.Sprintf("%s-%d", r.cfg.Project, i)
			token := r.token(key, claim.RoleImplementer)
			r.seed(rigSeed{issue: key, phase: phase.Implementing, role: claim.RoleImplementer, task: w1CoreTask})
			f.reporters = append(f.reporters, token)
		}
		r.boot()
		for _, token := range f.reporters {
			r.awaitReady(token)
			w1CoreIdle(r, token)
			f.processes[token] = w1CoreIdentity(t, r, token, true)
			e.process(token, f.processes[token], r.claim(token).Session)
		}
		if r.rt.podUIDFor(f.reporters[0]) == r.rt.podUIDFor(f.reporters[1]) {
			t.Fatal("the reporters share one pod")
		}
	}
	return f
}

func (f *w1CoreFleet) start(kind string, goodProbe bool) *w1CoreStart {
	t, r := f.r.t, f.r
	t.Helper()
	if r.d != nil {
		r.d.stop()
	}
	key := r.cfg.Project + "-3"
	token := r.token(key, claim.RoleImplementer)
	r.seed(rigSeed{issue: key, phase: phase.Implementing, role: claim.RoleImplementer, task: w1CoreTask})
	s := &w1CoreStart{token: token, pod: r.rt.podUIDFor(token), from: r.daemon.count()}
	for _, reporter := range f.reporters {
		if r.rt.podUIDFor(reporter) == s.pod {
			t.Fatal("the pending start shares a reporter pod")
		}
	}
	switch kind {
	case "hello":
		s.hello = r.relay.armHelloAck(token)
		t.Cleanup(s.hello.resume)
	case "register":
		r.apiProxy.set(s.pod, w1CoreRegister, w1APIRefuse)
		s.gate = r.apiProxy.armClaim(token, s.pod, w1CoreRegister, w1APIRequest, w1APIRefuse)
	case "ready":
		r.apiProxy.set(s.pod, w1CoreReady, w1APIRefuse)
		s.gate = r.apiProxy.armClaim(token, s.pod, w1CoreReady, w1APIRequest, w1APIRefuse)
	case "lost-register":
		r.apiProxy.set(s.pod, w1CoreReady, w1APIRefuse)
		s.gate = r.apiProxy.armClaim(token, s.pod, w1CoreRegister, w1APIUpstream, w1APIDropAnswer)
	default:
		t.Fatalf("unknown startup boundary %q", kind)
	}
	r.boot()
	if s.hello != nil {
		w1CoreAwaitAck(t, s.hello, token)
	} else {
		s.exchange = s.gate.await(t)
	}
	s.identity = w1CoreIdentity(t, r, token, s.hello == nil)
	held := r.claim(token)
	s.session = held.Session
	if kind == "ready" && (held.State != string(supervise.StateRegistered) || held.Session != s.exchange.Session) {
		t.Fatalf("register answer was not consumed: %+v exchange=%+v", held, s.exchange)
	}
	if kind == "lost-register" && (s.exchange.UpstreamStatus != http.StatusOK || held.Session == "" || held.Session != s.exchange.Session || held.State != string(supervise.StateRegistered)) {
		t.Fatalf("the lost registration did not apply in the real daemon: %+v exchange=%+v", held, s.exchange)
	}
	if kind != "lost-register" && s.gate != nil {
		s.gate.resume()
	}
	f.e.process(token, s.identity, s.session)
	f.e.event("startup-boundary", map[string]any{"kind": kind, "claim": token, "exchange": s.exchange, "state": held})
	w1CoreEventually(t, "the post-hello logical registration window", time.Minute, func() bool {
		window := f.windows(s, "startup").Registration
		if !window.Current || !window.Armed || !window.PostHello || window.Allowance != w1CoreBootAllowance(r) {
			return false
		}
		s.origin, s.due, s.window = window.Origin, window.Due, window.Sequence
		return true
	})
	if goodProbe {
		r.await("a qualified advertised-URL probe on this daemon boot", 2*time.Minute, func() bool {
			return r.daemon.firstAfter(s.from, func(line loggedRecord) bool {
				return line.Message == "daemon contact witness" && line.Attrs["witness"] == "probe" && line.Attrs["success"] == true
			}) != nil
		})
		served := false
		for _, exchange := range r.apiProxy.records() {
			if exchange.Pod == w1WitnessPod && exchange.Route == "/healthz" && exchange.UpstreamStatus == http.StatusOK &&
				!exchange.RequestedAt.Before(r.booted) {
				served = true
			}
		}
		if !served {
			t.Fatal("the daemon's qualifying probe bypassed its advertised controlled service path")
		}
	}
	for _, token := range f.reporters {
		r.await("current authenticated reporter "+string(token), 2*time.Minute, func() bool {
			return r.daemon.firstAfter(s.from, func(line loggedRecord) bool {
				return line.Message == "daemon contact witness" && line.Attrs["claim"] == string(token) && line.Attrs["reporter"] == true
			}) != nil
		})
		f.processes[token].same(t, r, token)
	}
	f.e.event("registration-window", map[string]any{"claim": token, "origin": s.origin, "ordinary_due": s.due, "allowance": s.due.Sub(s.origin).String()})
	return s
}

func (s *w1CoreStart) same(f *w1CoreFleet) {
	s.identity.same(f.r.t, f.r, s.token)
	held := f.r.claim(s.token)
	if held.Generation != s.identity.pane.spec.Generation || s.session != "" && held.Session != s.session {
		f.r.t.Fatalf("the pending start changed session/generation: %+v", held)
	}
}

func (f *w1CoreFleet) wait(label string, until time.Time, start *w1CoreStart) {
	f.e.event("interval-begin", map[string]any{"label": label, "until": until})
	w1CoreUntil(f.r.t, until, func() {
		start.identity.same(f.r.t, f.r, start.token)
		for token, identity := range f.processes {
			identity.same(f.r.t, f.r, token)
		}
	})
	f.e.snapshot(label)
	f.windows(start, label)
	f.e.event("interval-end", map[string]any{"label": label, "at": time.Now()})
}

func (f *w1CoreFleet) refuseAll() {
	f.r.apiProxy.set("*", "*", w1APIRefuse)
	f.r.apiProxy.set(w1WitnessPod, "/healthz", w1APIRefuse)
	for _, token := range f.reporters {
		f.r.apiProxy.set(f.r.rt.podUIDFor(token), "*", w1APIRefuse)
	}
}

func (f *w1CoreFleet) serveReporters(probe bool) {
	f.r.apiProxy.set("*", "*", w1APIRefuse)
	for _, token := range f.reporters {
		f.r.apiProxy.set(f.r.rt.podUIDFor(token), "*", w1APIForward)
	}
	if probe {
		f.r.apiProxy.set(w1WitnessPod, "/healthz", w1APIForward)
	}
}

func (f *w1CoreFleet) serveAll() {
	f.r.apiProxy.set("*", "*", w1APIForward)
	f.r.apiProxy.set(w1WitnessPod, "/healthz", w1APIForward)
	for _, token := range f.reporters {
		f.r.apiProxy.set(f.r.rt.podUIDFor(token), "*", w1APIForward)
	}
	target := f.r.rt.podUIDFor(f.r.token(f.r.cfg.Project+"-3", claim.RoleImplementer))
	for _, route := range []string{"*", w1CoreRegister, w1CoreReady} {
		f.r.apiProxy.set(target, route, w1APIForward)
	}
}

func (f *w1CoreFleet) quietReads() {
	if len(f.reporters) == 0 {
		return
	}
	t, r := f.r.t, f.r
	before := map[claim.Token]api.OperatorClaim{}
	for _, token := range f.reporters {
		w1CoreIdle(r, token)
		before[token] = r.claim(token)
	}
	since := time.Now()
	w1CoreUntil(t, since.Add(65*time.Second), func() {
		for token, identity := range f.processes {
			identity.same(t, r, token)
		}
	})
	for _, token := range f.reporters {
		var reads []w1APIExchange
		for _, exchange := range r.apiProxy.records() {
			if exchange.Claim == token && exchange.Route == w1CoreOwed && exchange.Lease && !exchange.RequestedAt.Before(since) {
				if exchange.UpstreamStatus != http.StatusOK || exchange.Answer != "written" {
					t.Fatalf("idle scheduled read did not reach the real daemon: %+v", exchange)
				}
				reads = append(reads, exchange)
			}
		}
		if len(reads) < 2 {
			t.Fatalf("%s supplied only %d scheduled idle reads", token, len(reads))
		}
		for i := 1; i < len(reads); i++ {
			delta := reads[i].RequestedAt.Sub(reads[i-1].RequestedAt)
			if delta < 30*time.Second-250*time.Millisecond || delta > 35*time.Second {
				t.Fatalf("idle scheduler cadence %s: %v", delta, reads)
			}
		}
		after, initial := r.claim(token), before[token]
		if after.State != string(supervise.StateIdle) || !reflect.DeepEqual(initial.LastReady, after.LastReady) ||
			!reflect.DeepEqual(initial.LastTurnStart, after.LastTurnStart) || !reflect.DeepEqual(initial.LastTurnEnd, after.LastTurnEnd) || !reflect.DeepEqual(initial.Step, after.Step) {
			t.Fatalf("idle scheduled reads changed ready/activity/tool-step/idle timestamps: before=%+v after=%+v", initial, after)
		}
		f.e.event("idle-reporter-reads", map[string]any{"claim": token, "reads": reads, "before": initial, "after": after})
		f.owedChangesNoActivity(token)
	}
}

func (f *w1CoreFleet) owedChangesNoActivity(token claim.Token) {
	t, r := f.r.t, f.r
	pod := r.rt.podUIDFor(token)
	request := r.apiProxy.armClaim(token, pod, w1CoreOwed, w1APIRequest, w1APIForward)
	t.Cleanup(request.resume)
	exchange := request.await(t)
	for !exchange.Lease {
		next := r.apiProxy.armClaim(token, pod, w1CoreOwed, w1APIRequest, w1APIForward)
		t.Cleanup(next.resume)
		request.resume()
		request, exchange = next, next.await(t)
	}
	before := w1CoreQuietState(t, r, token)
	upstream := r.apiProxy.armClaim(token, pod, w1CoreOwed, w1APIUpstream, w1APIForward)
	t.Cleanup(upstream.resume)
	request.resume()
	applied := upstream.await(t)
	after := w1CoreQuietState(t, r, token)
	upstream.resume()
	if applied.ID != exchange.ID || applied.UpstreamStatus != http.StatusOK || !reflect.DeepEqual(before, after) {
		t.Fatalf("a scheduled authenticated owed read changed activity/ready/step/idle-release timestamps: exchange=%+v before=%+v after=%+v", applied, before, after)
	}
	f.e.event("scheduled-owed-timestamps", map[string]any{"exchange": applied, "before": before, "after": after})
}

type w1CoreQuietStamp struct {
	Activity, Reminder, Ready, TurnStart, TurnEnd, Updated time.Time
	Step                                                   *api.StepView
}

func w1CoreQuietState(t *testing.T, r *rig, token claim.Token) w1CoreQuietStamp {
	t.Helper()
	stored := w1CoreStore(t, r, token)
	var updated time.Time
	if err := r.st.Pool().QueryRow(context.Background(), "select updated_at from claims where token = $1", string(token)).Scan(&updated); err != nil {
		t.Fatal(err)
	}
	return w1CoreQuietStamp{Activity: stored.ActivityAt, Reminder: stored.ActivityNextReminderAt, Ready: stored.LastReady,
		TurnStart: stored.LastTurnStart, TurnEnd: stored.LastTurnEnd, Updated: updated, Step: r.claim(token).Step}
}

type w1CoreEpisode struct {
	sequence      uint64
	start, end    time.Time
	witness, pods int
}

func (f *w1CoreFleet) episodes(from int) []w1CoreEpisode {
	all := w1CoreLogSince(f.r, from, func(line loggedRecord) bool { return line.Message == "daemon contact episode" })
	var episodes []w1CoreEpisode
	indices := map[uint64]int{}
	for _, line := range all {
		sequence := uint64(w1CoreNumber(line.Attrs["episode"]))
		if line.Attrs["action"] == "start" {
			if _, duplicate := indices[sequence]; duplicate {
				f.r.t.Fatalf("duplicate episode start %d", sequence)
			}
			indices[sequence] = len(episodes)
			episodes = append(episodes, w1CoreEpisode{sequence: sequence, start: w1CoreParseTime(f.r.t, line.Attrs["start"]),
				witness: int(w1CoreNumber(line.Attrs["witness"])), pods: int(w1CoreNumber(line.Attrs["reporterPods"]))})
		} else if line.Attrs["action"] == "end" {
			index, found := indices[sequence]
			if !found {
				f.r.t.Fatalf("episode %d ended without its start in the whole log", sequence)
			}
			episodes[index].end = w1CoreParseTime(f.r.t, line.Attrs["end"])
		}
	}
	return episodes
}

func (f *w1CoreFleet) awaitEpisodes(from, count int, closed bool) []w1CoreEpisode {
	var episodes []w1CoreEpisode
	f.r.await(fmt.Sprintf("%d confirmed contact episodes (closed=%v)", count, closed), 2*time.Minute, func() bool {
		episodes = f.episodes(from)
		if len(episodes) != count {
			return false
		}
		if closed {
			for _, episode := range episodes {
				if episode.end.IsZero() {
					return false
				}
			}
		}
		return true
	})
	for _, episode := range episodes {
		if episode.witness == 0 || episode.witness&1 != 0 && episode.pods < 2 {
			f.r.t.Fatalf("unqualified shared episode: %+v", episode)
		}
		f.e.event("confirmed-episode", map[string]any{"sequence": episode.sequence, "start": episode.start, "end": episode.end, "witness": episode.witness, "reporter_pods": episode.pods})
	}
	return episodes
}

func (f *w1CoreFleet) credit(s *w1CoreStart, episodes []w1CoreEpisode) time.Time {
	var expected time.Duration
	for i, episode := range episodes {
		start := episode.start
		if start.Before(s.origin) {
			start = s.origin
		}
		if episode.end.After(start) {
			expected += episode.end.Sub(start)
		}
		if i > 0 && episode.start.Before(episodes[i-1].end) {
			f.r.t.Fatal("shared episodes overlap")
		}
	}
	var observedDue time.Time
	w1CoreEventually(f.r.t, "actual timer credit for every recovered episode", 2*time.Minute, func() bool {
		s.same(f)
		window := f.windows(s, "recovered-credit").Registration
		if !window.Current || !window.Armed || window.Sequence != s.window || window.Origin != s.origin ||
			window.Generation != s.identity.pane.spec.Generation || window.Incarnation != s.identity.pane.locator.Incarnation {
			f.r.t.Fatalf("registration origin/window/process changed during the episodes: %+v", window)
		}
		if window.Credit+time.Millisecond < expected {
			return false
		}
		if window.Credit > expected+time.Millisecond || !window.Due.Equal(s.due.Add(window.Credit)) {
			f.r.t.Fatalf("credit was clipped, duplicated or reset: expected=%s actual=%+v", expected, window)
		}
		observedDue = window.Due
		f.e.event("actual-adjusted-deadline", map[string]any{"claim": s.token, "origin": window.Origin, "ordinary_due": s.due,
			"credit": window.Credit.String(), "due": observedDue, "window": window})
		return true
	})
	return observedDue
}

func (f *w1CoreFleet) windows(s *w1CoreStart, label string) supervise.ContactWindowsSnapshot {
	f.r.t.Helper()
	if f.supervisor == nil {
		f.r.t.Fatal("the real daemon exposed no supervisor for deadline observation")
	}
	machine, found := f.supervisor.Machine(s.token)
	if !found {
		f.r.t.Fatalf("the running supervisor holds no machine for %s", s.token)
	}
	windows := machine.ContactWindows()
	f.e.event("actual-contact-windows", map[string]any{"label": label, "windows": windows})
	return windows
}

func (f *w1CoreFleet) bounded(s *w1CoreStart, label string) {
	t, r := f.r.t, f.r
	before := f.e.snapshot(label + "-before")
	if f.mode.smoke {
		f.wait(label+"-smoke-pending", time.Now().Add(2*time.Minute), s)
		if len(f.episodes(s.from)) != 0 {
			t.Fatal("unconfirmed bounded start opened an episode")
		}
		f.sessionCaptured(s, label+"-smoke-pending")
		if s.hello != nil {
			s.hello.resume()
		}
		f.serveAll()
		r.awaitReady(s.token)
		w1CoreNoCharge(t, r, s.from, w1CoreOnly(before, s.token))
		f.e.snapshot(label + "-smoke-recovered")
		return
	}
	f.e.event("bounded-start-observation", map[string]any{"claim": s.token, "origin": s.origin, "ordinary_due": s.due})
	w1CoreUntil(t, s.due.Add(-time.Minute), func() {
		s.identity.same(t, r, s.token)
		if len(f.episodes(s.from)) != 0 {
			t.Fatal("healthy silence/unqualified one-pod path loss confirmed an episode")
		}
	})
	f.sessionCaptured(s, label+"-before-retirement")
	w1CoreUntil(t, s.due, func() {
		if time.Now().Before(s.due) {
			s.identity.same(t, r, s.token)
		}
		if len(f.episodes(s.from)) != 0 {
			t.Fatal("healthy silence/unqualified one-pod path loss confirmed an episode")
		}
	})
	retired := r.awaitLogFrom("ordinary registration retirement", s.from, r.cfg.ProbeInterval+r.cfg.WorkerStopTimeout+5*time.Second, func(line loggedRecord) bool {
		return line.Attrs["claim"] == string(s.token) && strings.HasSuffix(line.Message, "; retired its process") && line.Attrs["incarnation"] == s.identity.pane.locator.Incarnation
	})
	if retired.at.Before(s.due) {
		t.Fatalf("start retired before its unchanged effective deadline: %+v", retired)
	}
	if w1CoreNumber(retired.Attrs["launchFailure"]) != float64(before[s.token].Budgets.LaunchFailures+1) {
		t.Fatalf("retirement did not charge exactly one launch failure: %+v", retired)
	}
	r.await("the retired original process to stop", r.cfg.ProbeInterval, func() bool { return !s.identity.pane.running() })
	if len(f.episodes(s.from)) != 0 {
		t.Fatal("bounded start received shared-outage credit")
	}
	f.e.event("ordinary-start-retired", map[string]any{"claim": s.token, "due": s.due, "retired_at": retired.at, "message": retired.Message, "attributes": retired.Attrs})
	f.e.snapshot(label + "-charged")
	if len(f.reporters) > 0 {
		w1CoreNoCharge(t, r, s.from, w1CoreOnly(before, f.reporters...))
		for token, identity := range f.processes {
			identity.same(t, r, token)
		}
	}
	if s.hello != nil {
		s.hello.resume()
	}
	if held, found, err := r.st.ReadClaim(context.Background(), s.token); err != nil || !found || held.Budgets.LaunchFailures != before[s.token].Budgets.LaunchFailures+1 {
		t.Fatalf("real durable launch failure did not survive retirement: found=%v claim=%+v err=%v", found, held, err)
	}
}

// The no-progress start never passes hello_ack, so its shim has spawned no OMP session to keep.
func (f *w1CoreFleet) sessionCaptured(s *w1CoreStart, label string) {
	t, r := f.r.t, f.r
	r.persistSessions()
	if s.hello != nil {
		return
	}
	session := s.exchange.Session
	if session == "" {
		session = s.session
	}
	if session == "" {
		t.Fatalf("the original %s launch exposed no session to capture: %+v", s.token, s.exchange)
	}
	body, err := os.ReadFile(filepath.Join(r.evidence, "sessions", "manifest.json"))
	if err != nil {
		t.Fatalf("read the session evidence manifest: %v", err)
	}
	var manifest []rigSessionEvidence
	if err := json.Unmarshal(body, &manifest); err != nil {
		t.Fatalf("decode the session evidence manifest: %v", err)
	}
	for _, entry := range manifest {
		if entry.SessionID != session {
			continue
		}
		for _, link := range entry.Links {
			if link.Claim == s.token && link.Generation == s.identity.pane.spec.Generation {
				if _, err := os.Stat(filepath.Join(r.evidence, entry.Copy)); err != nil {
					t.Fatalf("the manifest names a missing copy: %+v (%v)", entry, err)
				}
				f.e.event("original-session-captured", map[string]any{"label": label, "claim": s.token, "entry": entry, "link": link})
				return
			}
		}
	}
	t.Fatalf("the original %s generation %d transcript %s has no proven launch link in the session manifest", s.token, s.identity.pane.spec.Generation, session)
}
