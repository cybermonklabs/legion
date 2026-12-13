//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testenvoy"
)

const (
	w1LeaseReadyRoute    = "/legion/v1/claims/ready"
	w1LeaseOwedRoute     = "/legion/v1/claims/owed"
	w1LeaseRegisterRoute = "/legion/v1/claims/register"
)

type w1LeaseMode struct {
	smoke   bool
	control bool
}

func w1LeaseSelection(t *testing.T, controlRoot bool) w1LeaseMode {
	t.Helper()
	if os.Getenv("LEGION_E2E_R1_LEASE_TEST") != t.Name() {
		t.Skip("select this literal root with LEGION_E2E_R1_LEASE_TEST through its daemon-wait entry")
	}
	mode := os.Getenv("LEGION_E2E_R1_LEASE_MODE")
	var selected w1LeaseMode
	switch mode {
	case "full":
	case "control":
		selected.control = true
	case "smoke":
		selected.smoke = true
	case "control-smoke":
		selected.control, selected.smoke = true, true
	default:
		t.Fatalf("LEGION_E2E_R1_LEASE_MODE=%q; use full, control, smoke or control-smoke", mode)
	}
	if controlRoot && !selected.control {
		t.Fatal("a separate three-hour control root requires control or control-smoke mode")
	}
	t.Logf("R1 lease driver mode=%s; smoke is not real-time verification", mode)
	return selected
}

type w1LeaseIdentity struct {
	pane                 *localPane
	omp                  int
	shimTicks, ompTicks  uint64
	session, sessionFile string
	generation           uint64
}

type w1LeaseRun struct {
	*rig
	mode                        w1LeaseMode
	target                      claim.Token
	reporters                   []claim.Token
	original                    w1LeaseIdentity
	initial                     map[claim.Token]api.BudgetsView
	supervisor                  *supervisor
	witnessHome, witnessProfile string
	file                        *os.File
	encoder                     *json.Encoder
}

func w1LeaseNew(t *testing.T, mode w1LeaseMode, script, task string, fourth bool) *w1LeaseRun {
	t.Helper()
	ageText := os.Getenv("LEGION_E2E_R1_LISTENER_SESSION_AGE")
	ageSource := os.Getenv("LEGION_E2E_R1_LISTENER_SESSION_AGE_SOURCE")
	if strings.TrimSpace(ageSource) == "" {
		t.Fatal("LEGION_E2E_R1_LISTENER_SESSION_AGE_SOURCE must identify the fresh production read made with these listener/grants pins")
	}
	age, err := time.ParseDuration(ageText)
	if err != nil || age <= 0 {
		t.Fatalf("LEGION_E2E_R1_LISTENER_SESSION_AGE=%q must name the current production age read with the listener/grants pins", ageText)
	}
	r := startRig(t, rigOptions{
		script: script, model: rigModelStandin, listenerSessionAge: age,
		daemonAPIProxy: true, sandboxLocators: true,
	})
	if r.cfg.Runtime.Kubernetes != nil {
		r.cfg.Runtime.Kubernetes.IdleRelease.IdleMinutes = 0
	}
	if _, releases := idleRelease(r.cfg); releases {
		t.Fatal("the rig must release no idle claim while the lease is read")
	}
	if r.cfg.StallBackstopFor(claim.RoleImplementer) <= 0 || r.cfg.StallLimits.CallBoundFor(claim.RoleImplementer) != 4*time.Hour {
		t.Fatal("the implementer's ordinary watchdog and four-hour call allowance must remain enabled")
	}
	f, err := os.OpenFile(filepath.Join(r.evidence, "lease-observations.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := f.Close(); err != nil {
			t.Error(err)
		}
	})
	x := &w1LeaseRun{rig: r, mode: mode, file: f, encoder: json.NewEncoder(f), initial: map[claim.Token]api.BudgetsView{}}
	for i := 1; i <= 2; i++ {
		issue := fmt.Sprintf("%s-%d", r.cfg.Project, i)
		x.reporters = append(x.reporters, r.token(issue, claim.RoleImplementer))
		r.seed(rigSeed{issue: issue, phase: phase.Implementing, role: claim.RoleImplementer, task: "Reply ANSWERED. Call no tool."})
	}
	index := 3
	if fourth {
		issue := r.cfg.Project + "-3"
		r.seed(rigSeed{issue: issue, phase: phase.Implementing, role: claim.RoleImplementer, task: "Reply ANSWERED. Call no tool."})
		x.reporters = append(x.reporters, r.token(issue, claim.RoleImplementer))
		index = 4
	}
	issue := fmt.Sprintf("%s-%d", r.cfg.Project, index)
	x.target = r.token(issue, claim.RoleImplementer)
	r.seed(rigSeed{issue: issue, phase: phase.Implementing, role: claim.RoleImplementer, task: task})
	x.rig.opts.supervising = func(current *supervisor, _ func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
		x.supervisor = current
	}
	health := r.listenerHealth()
	actualAge, ageErr := time.ParseDuration(fmt.Sprint(health["session_max_age"]))
	if ageErr != nil || actualAge != age {
		t.Fatalf("listener age: configured %s, actual %v", age, health)
	}
	x.event("configuration", map[string]any{"listener_age": age.String(), "listener_age_source": ageSource, "listener_health": health,
		"listener_revision": testenvoy.PinnedRevision, "grants_revision": testenvoy.PinnedGrantsRevision, "idle_release": false,
		"listener_release": testenvoy.PinnedRelease, "listener_image": testenvoy.PinnedImage, "grants_release": testenvoy.PinnedGrantsRelease,
		"call_allowance":    r.cfg.StallLimits.CallBoundFor(claim.RoleImplementer).String(),
		"watchdog_backstop": r.cfg.StallBackstopFor(claim.RoleImplementer).String(), "smoke": mode.smoke, "control": mode.control})
	return x
}

func (x *w1LeaseRun) event(kind string, data any) {
	x.t.Helper()
	if err := x.encoder.Encode(map[string]any{"at": time.Now().UTC(), "event": kind, "data": data}); err != nil {
		x.t.Fatal(err)
	}
	if err := x.file.Sync(); err != nil {
		x.t.Fatal(err)
	}
}

func (x *w1LeaseRun) snapshot(label string) api.OperatorClaim {
	x.t.Helper()
	raw := x.legionClaims("list", "--json")
	var list api.OperatorClaims
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		x.t.Fatalf("decode claims CLI JSON: %v\n%s", err, raw)
	}
	status, body := x.d.request(http.MethodGet, "/legion/v1/operator/claims", nil, true)
	if status != http.StatusOK || !json.Valid(body) {
		x.t.Fatalf("claims API: HTTP %d %s", status, body)
	}
	x.event("claims", map[string]any{"label": label, "cli": json.RawMessage(raw), "api": json.RawMessage(body), "boot": x.boots})
	var target api.OperatorClaim
	for _, c := range list.Claims {
		stored, found, err := x.st.ReadClaim(context.Background(), c.Token)
		if err != nil || !found {
			x.t.Fatalf("read actual claim %s: found=%v err=%v", c.Token, found, err)
		}
		pane := x.rt.current(c.Token)
		process := map[string]any{"claim": c.Token, "session": c.Session, "session_file": c.SessionFile,
			"generation": c.Generation, "pending_cause": stored.PendingCause, "budgets": c.Budgets,
			"launch_failure_times": stored.LaunchFailureTimes, "boot": x.boots, "label": label}
		if x.supervisor == nil {
			x.t.Fatal("the boot exposed no actual supervisor for contact-window evidence")
		}
		machine, supervised := x.supervisor.Machine(c.Token)
		if !supervised {
			x.t.Fatalf("the actual supervisor has no machine for %s", c.Token)
		}
		process["contact_windows"] = machine.ContactWindows()
		if pane != nil {
			observed, err := x.rt.Probe(context.Background(), pane.locator)
			if err != nil {
				x.t.Fatal(err)
			}
			process["pid"], process["start_ticks"], process["started"], process["running"], process["observation"] = pane.pid, pane.ticks, pane.started, pane.running(), observed
		}
		if c.Token == x.target && x.original.pane != nil {
			process["original_pid"], process["original_start_ticks"], process["original_running"] = x.original.pane.pid, x.original.shimTicks, x.original.pane.running()
			process["original_omp_pid"], process["original_omp_start_ticks"] = x.original.omp, x.original.ompTicks
		}
		x.event("process", process)
		if c.Token == x.target {
			target = c
		}
	}
	if target.Token == "" {
		x.t.Fatalf("claims CLI held no %s", x.target)
	}
	return target
}

func (x *w1LeaseRun) identity(token claim.Token) w1LeaseIdentity {
	x.t.Helper()
	pane := x.rt.current(token)
	if pane == nil || !pane.running() {
		x.t.Fatalf("%s has no live original process", token)
	}
	omp := rigChildRunning(pane.pid, x.omp)
	shimTicks, shimLive, shimErr := startTicks(pane.pid)
	ompTicks, ompLive, ompErr := startTicks(omp)
	if omp == 0 || !shimLive || !ompLive || shimErr != nil || ompErr != nil {
		x.t.Fatalf("%s has no live shim and OMP identity: %v %v", token, shimErr, ompErr)
	}
	c := x.claim(token)
	return w1LeaseIdentity{pane: pane, omp: omp, shimTicks: shimTicks, ompTicks: ompTicks, session: c.Session, sessionFile: c.SessionFile, generation: c.Generation}
}

func (x *w1LeaseRun) same() {
	x.t.Helper()
	if now := x.identity(x.target); now != x.original {
		x.t.Fatalf("original process/session/generation changed: before=%+v after=%+v", x.original, now)
	}
}

func (x *w1LeaseRun) bootReporters() *w1APIGate {
	x.t.Helper()
	pod := x.rt.podUIDFor(x.target)
	gate := x.apiProxy.armClaim(x.target, pod, w1LeaseRegisterRoute, w1APIRequest, w1APIForward)
	x.t.Cleanup(gate.resume)
	x.boot()
	gate.await(x.t)
	pods := map[string]bool{pod: true}
	for _, token := range x.reporters {
		x.awaitReady(token)
		x.watchdogEnvironment(token)
		uid := x.rt.podUIDFor(token)
		if pods[uid] {
			x.t.Fatal("the target and each reporter must have independent pod identities")
		}
		pods[uid] = true
	}
	x.await("both reporters' scheduled authenticated marked reads", paneReady, func() bool {
		for _, token := range x.reporters {
			if !x.authenticatedMarkedContact(token, x.booted) {
				return false
			}
		}
		return true
	})
	for _, token := range append(append([]claim.Token{}, x.reporters...), x.target) {
		x.initial[token] = x.claim(token).Budgets
	}
	x.snapshot("reporters-qualified-target-register-pending")
	return gate
}

func (x *w1LeaseRun) firstReady(register *w1APIGate, drop bool) time.Time {
	x.t.Helper()
	action := w1APIForward
	if drop {
		action = w1APIDropAnswer
	}
	gate := x.apiProxy.armClaim(x.target, x.rt.podUIDFor(x.target), w1LeaseReadyRoute, w1APIUpstream, action)
	x.t.Cleanup(gate.resume)
	register.resume()
	exchange := gate.await(x.t)
	c := x.snapshot("first-ready-applied-answer-gated")
	if exchange.UpstreamStatus != http.StatusNoContent || !supervise.SaidReady(supervise.ClaimState(c.State)) || c.LastReady == nil || c.Session == "" {
		x.t.Fatalf("ready was not applied in actual daemon state: exchange=%+v claim=%+v", exchange, c)
	}
	if c.PluginContract < api.ContactReportingContract() {
		x.t.Fatalf("the real head plugin registered below the contact contract: %d", c.PluginContract)
	}
	x.original = x.identity(x.target)
	x.watchdogEnvironment(x.target)
	x.event("original", map[string]any{"claim": x.target, "pid": x.original.pane.pid, "start_ticks": x.original.shimTicks,
		"omp_pid": x.original.omp, "omp_start_ticks": x.original.ompTicks, "session": x.original.session,
		"generation": x.original.generation, "incarnation": x.original.pane.locator.Incarnation, "first_ready": *c.LastReady})
	if drop {
		x.apiProxy.set(x.rt.podUIDFor(x.target), "*", w1APIRefuse)
	}
	gate.resume()
	if drop {
		x.await("the applied ready answer to be dropped", time.Minute, func() bool {
			for _, record := range x.apiProxy.records() {
				if record.ID == exchange.ID {
					return record.Answer == "dropped-after-upstream"
				}
			}
			return false
		})
	}
	return *c.LastReady
}

func (x *w1LeaseRun) records(token claim.Token, route string, from, until time.Time) []w1APIExchange {
	var selected []w1APIExchange
	for _, record := range x.apiProxy.records() {
		if record.Claim == token && record.Route == route && !record.RequestedAt.Before(from) && !record.RequestedAt.After(until) {
			selected = append(selected, record)
		}
	}
	return selected
}

func (x *w1LeaseRun) reads(token claim.Token, marked bool, from, until time.Time) []w1APIExchange {
	var selected []w1APIExchange
	for _, record := range x.records(token, w1LeaseOwedRoute, from, until) {
		if record.Lease == marked && record.UpstreamStatus == http.StatusOK && !record.UpstreamAt.IsZero() {
			selected = append(selected, record)
		}
	}
	return selected
}

func w1LeaseBadRecord(record loggedRecord) bool {
	for _, key := range []string{"launchFailure", "launchFailures", "deaths", "promptFailures", "promptRetires"} {
		if count, ok := record.Attrs[key].(float64); ok && count > 0 {
			return true
		}
	}
	return record.Message == "supervise: process died" || record.Message == "supervise: launch failed" ||
		record.Message == "supervise: claim failed" || record.Message == "supervise: suspended" ||
		record.Message == supervise.ContactLapseLine || strings.Contains(record.Message, "; retired its process") ||
		record.Message == "supervise: retired after prompt failures" || record.Message == "supervise: the agent died with work outstanding"
}

func (x *w1LeaseRun) noCharge(tokens ...claim.Token) {
	x.t.Helper()
	for _, token := range tokens {
		if c := x.claim(token); c.Budgets != x.initial[token] {
			x.t.Fatalf("%s's budget changed: before=%+v after=%+v", token, x.initial[token], c.Budgets)
		}
		for _, record := range x.daemon.matching(func(record loggedRecord) bool {
			return record.Attrs["claim"] == string(token) && w1LeaseBadRecord(record)
		}) {
			x.t.Fatalf("whole-boot log records an unexpected end or charge for %s: %s %+v", token, record.Message, record.Attrs)
		}
	}
}

func (x *w1LeaseRun) until(end time.Time, label string, check func()) {
	x.t.Helper()
	x.snapshot(label + "-before")
	nextSnapshot := time.Now().Add(30 * time.Second)
	for {
		if check != nil {
			check()
		}
		now := time.Now()
		if !now.Before(end) {
			break
		}
		if !now.Before(nextSnapshot) {
			x.snapshot(label + "-during")
			nextSnapshot = now.Add(30 * time.Second)
		}
		time.Sleep(min(time.Second, time.Until(end)))
	}
	x.snapshot(label + "-after")
}

func (x *w1LeaseRun) liveCheck() {
	x.same()
	x.noCharge(append(append([]claim.Token{}, x.reporters...), x.target)...)
}

func (x *w1LeaseRun) interval(full, smoke time.Duration) time.Duration {
	if x.mode.smoke {
		return smoke
	}
	return full
}

func (x *w1LeaseRun) policy(pod, route string, action w1APIAction) {
	x.snapshot("before-policy-" + string(action))
	x.apiProxy.set(pod, route, action)
	x.event("policy", map[string]any{"pod": pod, "route": route, "action": action})
	x.snapshot("after-policy-" + string(action))
}

func (x *w1LeaseRun) episodeCount(action string) int {
	return len(x.logs(func(record loggedRecord) bool {
		return record.Message == supervise.ContactEpisodeLine && record.Attrs["action"] == action
	}))
}

func (x *w1LeaseRun) awaitEpisode(action string, before int) {
	x.t.Helper()
	x.await("confirmed shared episode "+action, 2*time.Minute, func() bool { return x.episodeCount(action) > before })
	x.event("episode-"+action, x.logs(func(record loggedRecord) bool { return record.Message == supervise.ContactEpisodeLine }))
}

func (x *w1LeaseRun) cadence(token claim.Token, from, until time.Time) {
	x.t.Helper()
	reads := x.reads(token, true, from, until)
	previous := from
	for _, read := range reads {
		if read.RequestedAt.Sub(previous) > 40*time.Second {
			x.t.Fatalf("%s missed its ordinary 30-second marked-read cadence: gap %s", token, read.RequestedAt.Sub(previous))
		}
		previous = read.RequestedAt
		found := false
		for _, renewal := range x.logs(func(record loggedRecord) bool {
			return record.Message == supervise.ContactLeaseLine && record.Attrs["claim"] == string(token) && record.Attrs["action"] == "renew" &&
				!record.at.Before(read.ForwardedAt.Add(-time.Second)) && !record.at.After(read.UpstreamAt.Add(time.Second))
		}) {
			found = found || renewal.Attrs["session"] == read.Session
		}
		if !found {
			x.t.Fatalf("marked owed exchange %d has no actual daemon renewal for %s", read.ID, token)
		}
	}
	if until.Sub(previous) > 40*time.Second {
		x.t.Fatalf("%s's last marked read left a %s gap through %s", token, until.Sub(previous), until)
	}
	if len(reads) < int(until.Sub(from)/(30*time.Second))-1 {
		x.t.Fatalf("%s has only %d marked reads across %s", token, len(reads), until.Sub(from))
	}
	for i := 2; i < len(reads); i++ {
		if reads[i].RequestedAt.Sub(reads[i-2].RequestedAt) < 59*time.Second {
			x.t.Fatalf("%s sent more than two scheduled reads per minute", token)
		}
	}
}

func (x *w1LeaseRun) unrenewed(from time.Time) {
	x.t.Helper()
	for _, request := range x.records(x.target, w1LeaseOwedRoute, from, time.Now()) {
		if request.Lease {
			x.t.Fatal("the boot that has not returned sent a marked owed read")
		}
	}
	for _, record := range x.logs(func(record loggedRecord) bool {
		return record.Message == supervise.ContactLeaseLine && record.Attrs["claim"] == string(x.target) && record.Attrs["action"] == "renew" && !record.at.Before(from)
	}) {
		x.t.Fatalf("the unanswered boot renewed its lease: %+v", record)
	}
}

func (x *w1LeaseRun) lapse(origin time.Time) time.Time {
	x.t.Helper()
	due := origin.Add(time.Hour)
	x.until(due.Add(-time.Second), "before-lease-boundary", func() { x.same(); x.noCharge(x.target) })
	x.await("the original process to stop at its contact lease", x.cfg.ProbeInterval+localStopGrace+5*time.Second, func() bool {
		if x.original.pane.running() {
			return false
		}
		return len(x.logs(func(record loggedRecord) bool {
			return record.Message == supervise.ContactStopLine && record.Attrs["claim"] == string(x.target) &&
				record.Attrs["incarnation"] == x.original.pane.locator.Incarnation && record.Attrs["outcome"] == "stopped"
		})) != 0
	})
	x.snapshot("original-stopped")
	var lapse, stop *loggedRecord
	for _, record := range x.logs(func(record loggedRecord) bool {
		return record.Attrs["claim"] == string(x.target) && record.Attrs["incarnation"] == x.original.pane.locator.Incarnation
	}) {
		record := record
		if record.Message == supervise.ContactLapseLine {
			lapse = &record
		}
		if record.Message == supervise.ContactStopLine && record.Attrs["outcome"] == "stopped" {
			stop = &record
		}
	}
	if lapse == nil || stop == nil {
		x.t.Fatalf("the stopped original has no actual lease lapse/stop: lapse=%+v stop=%+v", lapse, stop)
	}
	at := w1LeaseTime(x.t, lapse.Attrs["at"])
	if at.Before(due) || at.After(due.Add(x.cfg.ProbeInterval)) {
		x.t.Fatalf("lease lapse %s is outside [%s,%s]", at, due, due.Add(x.cfg.ProbeInterval))
	}
	if stoppedAt := w1LeaseTime(x.t, stop.Attrs["at"]); stoppedAt.Before(due) || stoppedAt.After(due.Add(x.cfg.ProbeInterval)) {
		x.t.Fatalf("the actual lease stop %s is outside [%s,%s]", stoppedAt, due, due.Add(x.cfg.ProbeInterval))
	}
	x.await("died's charged relaunch on the original session", paneReady, func() bool {
		c := x.claim(x.target)
		current := x.rt.current(x.target)
		return current != nil && current != x.original.pane && current.spec.Generation > x.original.generation &&
			current.spec.ResumeSessionFile == x.original.sessionFile && c.Budgets.LaunchFailures > x.initial[x.target].LaunchFailures
	})
	stored, found, err := x.st.ReadClaim(context.Background(), x.target)
	if err != nil || !found || stored.PendingCause != supervise.CauseDied {
		x.t.Fatalf("lease lapse did not follow died's pending charge: found=%v cause=%s err=%v", found, stored.PendingCause, err)
	}
	died := x.logs(func(record loggedRecord) bool {
		return record.Message == "supervise: process died" && record.Attrs["claim"] == string(x.target) && record.Attrs["incarnation"] == x.original.pane.locator.Incarnation
	})
	if len(died) == 0 {
		x.t.Fatal("the lease stop bypassed the existing died path")
	}
	x.event("lease-stop-and-charge", map[string]any{"origin": origin, "lapse": lapse.Attrs, "stop": stop.Attrs, "death": died, "pending_cause": stored.PendingCause})
	return at
}

func w1LeaseTime(t *testing.T, value any) time.Time {
	t.Helper()
	text, ok := value.(string)
	if !ok {
		t.Fatalf("logical log time is %T, not text", value)
	}
	at, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		t.Fatalf("parse actual logical time %q: %v", text, err)
	}
	return at
}

func (x *w1LeaseRun) recoverOriginal(from time.Time) {
	x.t.Helper()
	x.policy("*", "*", w1APIForward)
	x.apiProxy.set(x.rt.podUIDFor(x.target), "*", w1APIForward)
	x.apiProxy.set(x.rt.podUIDFor(x.target), w1LeaseReadyRoute, w1APIForward)
	x.awaitReady(x.target)
	x.await("original claim's post-recovery marked contact", paneReady, func() bool {
		if !x.authenticatedMarkedContact(x.target, from) {
			return false
		}
		return x.mode.control || len(x.logs(func(record loggedRecord) bool {
			return record.Message == supervise.ContactLeaseLine && record.Attrs["claim"] == string(x.target) && record.Attrs["action"] == "renew" && !record.at.Before(from)
		})) > 0
	})
	x.liveCheck()
	x.snapshot("recovered-original-renewing")
}

func (x *w1LeaseRun) smokeFinish(from time.Time) {
	x.t.Helper()
	x.recoverOriginal(from)
	x.event("SMOKE-ONLY", "short fault/recovery passed its assertions; no real-time bound was exercised")
}

func (x *w1LeaseRun) finish(label string) {
	x.t.Helper()
	x.snapshot(label)
	x.persistSessions()
	x.event("driver-reached-end", map[string]any{"root": x.root.Name(), "smoke": x.mode.smoke, "control": x.mode.control})
}

func w1LeaseMilliseconds(d time.Duration) string { return strconv.FormatInt(d.Milliseconds(), 10) }

func (x *w1LeaseRun) watchdogEnvironment(token claim.Token) {
	x.t.Helper()
	values := map[string]string{}
	for _, pair := range x.rt.current(token).cmd.Env {
		name, value, _ := strings.Cut(pair, "=")
		if strings.HasPrefix(name, "LEGION_STALL_") || name == "HOME" || name == "OMP_PROFILE" {
			values[name] = value
		}
	}
	if x.witnessHome != "" {
		home, profile := x.witnessHome, x.witnessProfile
		if token == x.target {
			home, profile = x.home, x.profile
		}
		if values["HOME"] != home || values["OMP_PROFILE"] != profile {
			x.t.Fatalf("%s did not launch on its selected witness/target bundle profile: HOME=%s OMP_PROFILE=%s", token, values["HOME"], values["OMP_PROFILE"])
		}
	}
	if bound := values["LEGION_STALL_CALL_BOUND_MS"]; bound != "" && bound != w1LeaseMilliseconds(4*time.Hour) {
		x.t.Fatalf("%s's ordinary four-hour watchdog was changed by %s=%s", token, "LEGION_STALL_CALL_BOUND_MS", bound)
	}
	x.event("ordinary-watchdog", map[string]any{"claim": token, "environment": values, "role_default_call_bound": "4h", "daemon_backstop": x.cfg.StallBackstopFor(claim.RoleImplementer).String()})
}

func (x *w1LeaseRun) authenticatedMarkedContact(token claim.Token, from time.Time) bool {
	if len(x.reads(token, true, from, time.Now())) == 0 {
		return false
	}
	pane := x.rt.current(token)
	return len(x.logs(func(record loggedRecord) bool {
		return record.Message == supervise.ContactWitnessLine && record.Attrs["claim"] == string(token) &&
			record.Attrs["reporter"] == true && record.Attrs["lease"] == true &&
			record.Attrs["podUID"] == pane.locator.Sandbox.PodUID && record.Attrs["generation"] == float64(pane.spec.Generation) &&
			!record.at.Before(from)
	})) > 0
}
