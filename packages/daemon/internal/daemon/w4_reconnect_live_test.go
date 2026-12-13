//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/sessiontiming"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	w4EndLasts             = 10 * time.Minute
	w4Cadence              = 30 * time.Second
	w4Messages             = 30
	w4AfterAnswer          = 3 * time.Minute
	w4AfterHeartbeatEnd    = 6 * time.Minute
	w4Arrival              = 2 * time.Minute
	w4Watchdog             = 5 * time.Minute
	w4WatchdogCheck        = 30 * time.Second
	w4StopAfter            = 6 * sessiontiming.Heartbeat
	w4StopGap              = sessiontiming.Heartbeat + 20*time.Second
	w4StoppedWatched       = w4Watchdog + w4WatchdogCheck + time.Minute
	w4Setup                = 6 * time.Minute
	w4RenewalTimeout       = 30 * time.Second
	w4ListenerRestartDelay = 10 * time.Second
)

// A fresh connection avoids racing the listener's idle keep-alive close on the proof's 30-second clock.
var w4FreshConnections = &http.Transport{DisableKeepAlives: true}

func TestASessionComesBackAfterEachEndLive(t *testing.T) {
	// Not parallel: startRig restores the operator's process environment through fixtureenv.Live.
	selected, err := w4SelectRun(os.Getenv("LEGION_E2E_W4_RUN"))
	if err != nil {
		t.Fatal(err)
	}
	t.Run(selected.String(), func(t *testing.T) {
		r := newW4Run(t, selected)
		r.step(selected.String(), r.driveEnd)
		r.step(selected.String()+"-clean-stop", r.cleanStop)
	})
}

type w4Run struct {
	*rig
	name                            w4RunName
	tag                             string
	claimToken                      claim.Token
	launch                          *localPane
	sessionID, transcriptPath       string
	firstRegistration, instructedAt time.Time
	stopBoundary                    time.Time
	watchdogObservedAt              time.Time
	broker                          *w4Broker
	pod                             w4PodEnrollment
	results                         *os.File
	mu                              sync.Mutex
	captures                        map[string]int
	violations                      []w4Violation
}

type w4Window struct {
	start, boundary time.Time
	why             string
}

type w4Outage struct {
	from, to, lastBefore time.Time
	before               []w4Connection
	connz                []w4ConnzRead
}

func newW4Run(t *testing.T, name w4RunName) *w4Run {
	t.Helper()
	r := &w4Run{rig: startRig(t, rigOptions{script: "scripts/e2e/session-reconnect.sh", model: rigModelGateway}), name: name, captures: make(map[string]int)}
	r.tag = "W4-" + strings.ToLower(randomSuffix(t))
	key := r.cfg.Project + "-1"
	r.claimToken = r.token(key, claim.RoleImplementer)
	results, err := os.OpenFile(filepath.Join(r.evidence, "w4-"+name.String()+".results"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	r.results = results
	t.Cleanup(func() { _ = results.Close() })
	t.Cleanup(r.keepTranscript)
	if binary := os.Getenv("LEGION_E2E_W4_BASE_LEGION"); binary != "" {
		if _, err := exec.LookPath(binary); err != nil {
			t.Fatalf("base shim %s: %v", binary, err)
		}
		r.rt.legion = binary
	}
	r.record("artifacts", "plugins", os.Getenv("LEGION_E2E_PLUGIN_ROOT"), "base", os.Getenv("LEGION_E2E_W4_BASE_COMMIT"), "daemon", r.legion, "shim", r.rt.legion)
	r.listener.RestartOnExit(w4ListenerRestartDelay)
	switch name.end {
	case w4HeartbeatStopped:
		r.rt.claimEnvironment = func(token claim.Token) []string {
			if token != r.claimToken {
				return nil
			}
			return []string{fmt.Sprintf("ENVOY_HEARTBEAT_STOP_AFTER_MS=%d", w4StopAfter.Milliseconds())}
		}
	case w4RenewalUnanswered:
		r.broker = newW4Broker(t)
		r.pod = newW4PodEnrollment(t, proofCheckoutRoot(t))
		r.rt.claimEnvironment = func(token claim.Token) []string {
			if token != r.claimToken {
				return nil
			}
			return r.pod.env(r.broker.url)
		}
		r.rt.shimArgs = func(token claim.Token) []string {
			if token != r.claimToken {
				return nil
			}
			return r.pod.args()
		}
	}
	r.record("run", "end", name.end, "state", name.state, "tag", r.tag)
	r.seed(rigSeed{issue: key, phase: phase.Implementing, role: claim.RoleImplementer, task: "Reply with the one word READY and nothing else. Call no tool."})
	r.boot()
	r.awaitReady(r.claimToken)
	r.awaitIdle()
	held := r.claim(r.claimToken)
	r.sessionID, r.transcriptPath = held.Session, held.SessionFile
	if r.sessionID == "" || r.transcriptPath == "" {
		t.Fatalf("%s has no session or transcript: %+v", r.claimToken, held)
	}
	r.await("the session's first registration", w4Setup, func() bool {
		for _, a := range r.front.arrivals(r.sessionID) {
			if a.path == "/v1/interests/subscribe" {
				r.firstRegistration = a.at
				return true
			}
		}
		return false
	})
	pane := r.rt.current(r.claimToken)
	if pane == nil {
		t.Fatal("the claim has no shim launch")
	}
	r.launch = pane
	r.record("session", "claim", string(r.claimToken), "session", r.sessionID, "transcript", r.transcriptPath, "firstRegistration", r.firstRegistration, "shimPid", pane.pid, "shimBinary", pane.cmd.Path, "generation", pane.spec.Generation, "paneLog", pane.log)
	r.probe()
	r.connzRead()
	if name.state == w4Wait {
		r.enterWait()
	}
	return r
}

func (r *w4Run) awaitIdle() {
	r.await("the session to answer and stand idle", w4Setup, func() bool {
		c := r.claim(r.claimToken)
		if c.State == string(supervise.StateFailed) {
			r.t.Fatalf("%s failed; pane logs: %s", r.claimToken, r.rt.paneLogs)
		}
		return c.State == string(supervise.StateIdle) && c.Pending == nil
	})
}

func (r *w4Run) probe() {
	tag := r.tag + "-P0"
	sent := r.publish(-1, tag, tag+": probe before the fault. Reply with the one word OK and nothing else. Call no tool.", time.Now())
	if sent.eventID == "" {
		r.t.Fatalf("probe refused: %d %s", sent.status, sent.answer)
	}
	r.await("the probe in the transcript", w4Setup, func() bool { return len(r.cardsWith(tag)) != 0 })
	r.awaitIdle()
	r.record("probe", "event", sent.eventID, "published", sent.at, "reached", r.cardsWith(tag)[0].at)
}

func (r *w4Run) enterWait() {
	r.instructedAt = time.Now()
	tag := r.tag + "-WAIT"
	sent := r.publish(-1, tag, tag+": start `sleep 7200` as a background job with the bash tool's async true. Then call wait. Each time wait returns without an Envoy message, call wait again. Do nothing else and do not end your turn until an Envoy message reaches you. Then reply with the one word OK and end your turn. Answer later messages with the one word OK and call no tool.", r.instructedAt)
	if sent.eventID == "" {
		r.t.Fatalf("wait instruction refused: %d %s", sent.status, sent.answer)
	}
	r.await("an open wait call", w4Setup, func() bool { open, _ := w4OpenWait(r.entries(), r.instructedAt); return open })
	calls := w4ToolCalls(r.entries(), r.instructedAt)
	if !slices.ContainsFunc(calls, func(c w4ToolCall) bool { return c.name == "bash" }) {
		r.t.Fatal("the session entered wait without starting its background job")
	}
	r.record("wait", "instructed", r.instructedAt, "calls", len(calls))
}

func (r *w4Run) driveEnd() {
	if r.name.state == w4Wait {
		open, waits := w4OpenWait(r.entries(), r.instructedAt)
		r.record("wait-at-end", "open", open, "waitCalls", waits)
		if !open {
			r.fails("wait-at-end", "the session was not in its wait when the fault began")
		}
	}
	var window w4Window
	var outage w4Outage
	switch r.name.end {
	case w4ListenerOutage:
		window, outage = r.listenerOutage()
	case w4NATSOutage:
		window = r.natsOutage()
	case w4HeartbeatStopped:
		window = r.heartbeatStopped()
	case w4HeartbeatHung:
		window = r.heartbeatHung()
	case w4RenewalUnanswered:
		window = r.renewalUnanswered()
	}
	pubs, reads := r.runWindow(window)
	r.noteListenerRestarts()
	entries := r.entries()
	cards := w4Cards(entries)
	for _, p := range pubs {
		var reached []time.Time
		for _, card := range cards {
			if strings.Contains(card.text, p.tag+":") {
				reached = append(reached, card.at)
			}
		}
		r.note("message %02d: published %s (scheduled %s), status %d, event %s; deliveries %v", p.n, clockAt(p.at), clockAt(p.scheduled), p.status, p.eventID, reached)
		r.record("message", "n", p.n, "tag", p.tag, "published", p.at, "status", p.status, "event", p.eventID, "reached", reached, "times", len(reached))
	}
	r.addViolations(w4JudgeDelivery(window.boundary, pubs, cards, reads, string(r.claimToken)))
	current := r.rt.current(r.claimToken)
	if current != r.launch || !r.launch.running() {
		currentPID := 0
		if current != nil {
			currentPID = current.pid
		}
		r.violate("original-launch", "the proof's process ended or was replaced; no same-process verdict: original shim pid %d, current shim pid %d", r.launch.pid, currentPID)
	}
	held := r.claim(r.claimToken)
	if held.Session != r.sessionID || held.SessionFile != r.transcriptPath {
		r.violate("same-session-and-role", "the claim changed session or transcript: %s (%s)", held.Session, held.SessionFile)
	}
	if r.name.state == w4Wait {
		r.addViolations(w4JudgeWait(cards, w4ToolCalls(entries, r.instructedAt), pubs, r.instructedAt))
	}
	if r.name.end == w4ListenerOutage {
		r.judgeOutage(outage)
	}
	if r.name.end == w4RenewalUnanswered {
		r.judgeRenewal()
	}
	if r.name.end == w4HeartbeatStopped {
		r.judgeWatchdog()
	}
	if os.Getenv("LEGION_E2E_W4_BASE_COMMIT") != "" && bytes.Contains(r.paneLog(), []byte("envoy-watchdog:")) {
		r.violate("base-has-no-watchdog", "base plugin emitted watchdog stderr")
	}
	r.verdict()
}

func (r *w4Run) listenerOutage() (w4Window, w4Outage) {
	o := w4Outage{before: r.connzRead().session}
	for _, a := range r.front.arrivals(r.sessionID) {
		if a.path == "/v1/interests/subscribe" {
			o.lastBefore = a.at
		}
	}
	r.front.hold()
	o.from = time.Now()
	r.record("end", "kind", r.name.end, "from", o.from, "lastRegistration", o.lastBefore)
	for k := 1; k <= 10; k++ {
		w4SleepUntil(o.from.Add(time.Duration(k) * time.Minute))
		o.connz = append(o.connz, r.connzRead())
		r.readSessions()
		r.observeWatchdog()
	}
	r.front.answer()
	o.to = time.Now()
	o.connz = append(o.connz, r.connzRead())
	r.record("end", "kind", r.name.end, "to", o.to)
	return w4Window{start: o.to, boundary: o.to.Add(w4AfterAnswer), why: "3 minutes after the listener answered again"}, o
}

func (r *w4Run) natsOutage() w4Window {
	r.nats.stop()
	from := time.Now()
	r.record("end", "kind", r.name.end, "from", from)
	for k := 1; k <= 10; k++ {
		w4SleepUntil(from.Add(time.Duration(k) * time.Minute))
		r.readSessions()
	}
	r.nats.start()
	natsBack := time.Now()
	var listenerBack time.Time
	r.await("the listener to answer after NATS restarts", w4Setup, func() bool {
		read := r.readSessions()
		if read.status == http.StatusOK && read.failure == "" {
			listenerBack = read.at
			return true
		}
		return false
	})
	r.record("end", "kind", r.name.end, "natsBack", natsBack, "listenerBack", listenerBack)
	return w4Window{start: listenerBack, boundary: listenerBack.Add(w4AfterAnswer), why: "3 minutes after NATS and the listener answered again"}
}

func (r *w4Run) heartbeatStopped() w4Window {
	nominal := r.firstRegistration.Add(w4StopAfter)
	if time.Now().After(nominal.Add(-sessiontiming.Heartbeat)) {
		r.fails("setup-before-stop", "setup passed an interval before the injected heartbeat stop")
	}
	var last time.Time
	r.await("the stopped heartbeat's missing registration", w4StopAfter+w4Setup, func() bool {
		for _, a := range r.front.arrivals(r.sessionID) {
			if a.path == "/v1/interests/subscribe" {
				last = a.at
			}
		}
		return !time.Now().Before(nominal.Add(-sessiontiming.Heartbeat)) && time.Since(last) >= w4StopGap
	})
	r.stopBoundary = last.Add(sessiontiming.Heartbeat)
	r.record("end", "kind", r.name.end, "lastRegistration", last, "from", r.stopBoundary, "nominal", nominal)
	return w4Window{start: r.stopBoundary, boundary: r.stopBoundary.Add(w4AfterHeartbeatEnd), why: "6 minutes after the heartbeat stopped"}
}

func (r *w4Run) heartbeatHung() w4Window {
	r.front.hangNext(r.sessionID, w4EndLasts)
	var hung time.Time
	r.await("the hung registration", sessiontiming.Heartbeat+w4Setup, func() bool {
		for _, a := range r.front.arrivals(r.sessionID) {
			if a.hung {
				hung = a.at
				return true
			}
		}
		return false
	})
	r.record("end", "kind", r.name.end, "from", hung)
	return w4Window{start: hung, boundary: hung.Add(w4AfterHeartbeatEnd), why: "6 minutes after the heartbeat connection hung"}
}

func (r *w4Run) renewalUnanswered() w4Window {
	conn, ok := r.conn(r.claimToken)
	if !ok {
		r.t.Fatal("no worker-stream connection for the enrollment")
	}
	enrollment := "enr-" + strings.ToLower(randomSuffix(r.t))
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	err := conn.AgentSecretsEnrollment(ctx, enrollment)
	cancel()
	if err != nil {
		r.t.Fatalf("hand the shim its local enrollment: %v", err)
	}
	var held w4Renewal
	r.await("the unanswered renewal to reach its timeout", w4Setup, func() bool {
		for _, renewal := range r.broker.received() {
			if renewal.held && !renewal.ended.IsZero() {
				held = renewal
				return true
			}
		}
		return false
	})
	r.record("end", "kind", r.name.end, "enrollment", enrollment, "from", held.at, "to", held.ended)
	return w4Window{start: held.ended, boundary: held.ended.Add(w4AfterAnswer), why: "3 minutes after the unanswered renewal timed out"}
}

func (r *w4Run) runWindow(window w4Window) ([]w4Publication, []w4SessionRead) {
	r.record("window", "start", window.start, "boundary", window.boundary, "why", window.why)
	pubs := make([]w4Publication, w4Messages)
	var wg sync.WaitGroup
	wg.Go(func() {
		var each sync.WaitGroup
		for k := range w4Messages {
			w4SleepUntil(window.start.Add(time.Duration(k) * w4Cadence))
			each.Go(func() {
				tag := fmt.Sprintf("%s-%02d", r.tag, k+1)
				pubs[k] = r.publish(k+1, tag, fmt.Sprintf("%s: numbered message %d of %d. Reply with the one word OK and nothing else. Call no tool.", tag, k+1, w4Messages), window.start.Add(time.Duration(k)*w4Cadence))
			})
		}
		each.Wait()
	})
	var reads []w4SessionRead
	for k := 0; k <= 15; k++ {
		w4SleepUntil(window.start.Add(time.Duration(k) * time.Minute))
		reads = append(reads, r.readSessions())
		if r.name.end == w4ListenerOutage {
			r.connzRead()
		}
		r.observeWatchdog()
	}
	wg.Wait()
	last := window.start
	for _, p := range pubs {
		if p.at.After(last) {
			last = p.at
		}
	}
	w4SleepUntil(last.Add(w4Arrival))
	reads = append(reads, r.readSessions())
	return pubs, reads
}

func (r *w4Run) publish(n int, tag, text string, scheduled time.Time) w4Publication {
	p := w4Publication{n: n, tag: tag, scheduled: scheduled, at: time.Now()}
	body, _ := json.Marshal(map[string]any{"topic": "notifications.role." + string(r.claimToken), "message": text})
	req, err := http.NewRequest(http.MethodPost, r.listener.BaseURL()+"/v1/messages/publish", bytes.NewReader(body))
	if err != nil {
		p.answer = err.Error()
		return p
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+r.listener.Token())
	resp, err := (&http.Client{Timeout: time.Minute, Transport: w4FreshConnections}).Do(req)
	p.took = time.Since(p.at)
	if err != nil {
		p.answer = err.Error()
	} else {
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		resp.Body.Close()
		p.status = resp.StatusCode
		var answer struct {
			EventID string `json:"event_id"`
		}
		if readErr == nil && p.status/100 == 2 && json.Unmarshal(raw, &answer) == nil {
			p.eventID = answer.EventID
		}
		if p.eventID == "" {
			p.answer = strings.TrimSpace(string(raw))
		}
	}
	r.record("publish", "n", n, "tag", tag, "scheduled", scheduled, "at", p.at, "status", p.status, "event", p.eventID, "answer", p.answer, "tookMs", p.took.Milliseconds())
	return p
}

func (r *w4Run) readSessions() w4SessionRead {
	read := w4SessionRead{at: time.Now()}
	req, err := http.NewRequest(http.MethodGet, r.listener.BaseURL()+"/v1/sessions?include=unresponsive", nil)
	if err != nil {
		read.failure = err.Error()
		return read
	}
	req.Header.Set("Authorization", "Bearer "+r.listener.Token())
	resp, err := (&http.Client{Timeout: 30 * time.Second, Transport: w4FreshConnections}).Do(req)
	if err != nil {
		read.failure = err.Error()
	} else {
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		resp.Body.Close()
		r.keepRaw("sessions", raw)
		read.status = resp.StatusCode
		if readErr != nil {
			read.failure = readErr.Error()
		} else if resp.StatusCode != http.StatusOK {
			read.failure = fmt.Sprintf("status %d", resp.StatusCode)
		} else {
			row, decodeErr := w4SessionRow(raw, r.sessionID)
			if decodeErr != nil {
				read.failure = decodeErr.Error()
			} else {
				read.state, read.roles, read.topics, read.lastSeen = row.state, row.roles, row.topics, row.lastSeen
			}
		}
	}
	r.note("session list at %s: %s", clockAt(read.at), read.describe())
	r.record("sessions", "at", read.at, "status", read.status, "state", read.state, "lastSeen", read.lastSeen, "roles", read.roles, "topics", read.topics, "failure", read.failure)
	r.registrations()
	r.noteListenerRestarts()
	return read
}

func (r *w4Run) connzRead() w4ConnzRead {
	read := w4ConnzRead{at: time.Now()}
	url := "http://" + net.JoinHostPort(r.nats.host, strconv.Itoa(r.nats.monitorPort)) + "/connz?auth=true&limit=1024"
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Get(url)
	if err != nil {
		r.t.Fatalf("read connz: %v", err)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusOK {
		r.t.Fatalf("read connz: status %d, %v", resp.StatusCode, err)
	}
	r.keepRaw("connz", raw)
	read.session, err = w4SessionConnections(raw, r.sessionID)
	if err != nil {
		r.t.Fatal(err)
	}
	r.record("connz", "at", read.at, "session", read.session)
	return read
}

func (r *w4Run) entries() []w4Entry {
	raw, err := os.ReadFile(r.transcriptPath)
	if err != nil {
		r.t.Fatalf("read transcript: %v", err)
	}
	entries, err := w4Entries(raw)
	if err != nil {
		r.t.Fatalf("decode transcript: %v", err)
	}
	return entries
}

func (r *w4Run) cardsWith(tag string) []w4Card {
	cards := w4Cards(r.entries())
	return slices.DeleteFunc(cards, func(c w4Card) bool { return !strings.Contains(c.text, tag+":") })
}

func (r *w4Run) registrations() []w4Registration {
	var rows []w4Registration
	for _, a := range r.front.arrivals(r.sessionID) {
		r.record("registration-arrival", "at", a.at, "path", a.path, "hung", a.hung, "ended", a.ended, "status", a.status, "outcome", a.outcome)
		if a.path == "/v1/interests/subscribe" {
			rows = append(rows, w4Registration{at: a.at, ended: a.ended, status: a.status})
		}
	}
	return rows
}

func (r *w4Run) judgeOutage(o w4Outage) {
	r.addViolations(w4JudgeConnections(o.before, o.connz))
	calls := w4RegistrationCalls(r.registrations(), o.from, o.to)
	phase := o.lastBefore
	if phase.IsZero() {
		phase = o.from
	}
	r.addViolations(w4JudgeRegistrationCadence(calls, phase, o.to, false))
	var starts []time.Time
	var gaps []time.Duration
	for i, call := range calls {
		starts = append(starts, call[0].at)
		if i > 0 {
			gaps = append(gaps, call[0].at.Sub(calls[i-1][0].at))
		}
	}
	r.record("registrations", "calls", starts, "gaps", gaps, "newRetryObservedAt", r.watchdogObservedAt)
	// The base's armRetry cadence is not a fix-added retry. Only later observed watchdog retries get the new cap.
	if !r.watchdogObservedAt.IsZero() && r.watchdogObservedAt.Before(o.to) {
		newCalls := slices.DeleteFunc(slices.Clone(calls), func(call []w4Registration) bool { return call[0].at.Before(r.watchdogObservedAt) })
		if len(newCalls) == 0 || newCalls[0][0].at.Sub(r.watchdogObservedAt) > time.Minute {
			r.violate("registration-cap", "no fix-added retry reached the listener within 60 seconds after the watchdog was observed")
		}
		r.addViolations(w4JudgeRegistrationCadence(newCalls, phase, o.to, true))
	}
}

func (r *w4Run) judgeRenewal() {
	renewals := r.broker.received()
	for _, row := range renewals {
		r.record("renewal", "at", row.at, "enrollment", row.enrollment, "held", row.held, "ended", row.ended, "answered", row.answered)
	}
	r.addViolations(w4JudgeRenewal(renewals, w4RenewalTimeout))
	r.record("shim-renewal-log", "lines", w4ShimLines(r.paneLog()))
}

func (r *w4Run) paneLog() []byte {
	if r.launch == nil {
		r.t.Fatal("the session has no original launch")
	}
	raw, err := os.ReadFile(r.launch.log)
	if err != nil {
		r.t.Fatalf("read pane log: %v", err)
	}
	return raw
}

func (r *w4Run) observeWatchdog() {
	if r.watchdogObservedAt.IsZero() && bytes.Contains(r.paneLog(), []byte("envoy-watchdog: restarted session="+r.sessionID+" ")) {
		r.watchdogObservedAt = time.Now()
		r.record("watchdog-observation", "observedAt", r.watchdogObservedAt)
	}
}

func (r *w4Run) judgeWatchdog() {
	if os.Getenv("LEGION_E2E_W4_BASE_COMMIT") != "" {
		return
	}
	raw := r.paneLog()
	pid, err := w4SpawnedPid(raw)
	if err != nil {
		r.violate("watchdog-stderr", "%v", err)
		return
	}
	for _, transition := range []string{"restarted", "recovered"} {
		prefix := fmt.Sprintf("envoy-watchdog: %s session=%s pid=%d ", transition, r.sessionID, pid)
		if !bytes.Contains(raw, []byte(prefix)) {
			r.violate("watchdog-stderr", "no %s line for session %s and last spawned pid %d", transition, r.sessionID, pid)
		}
	}
	accepted := false
	for _, a := range r.registrations() {
		if a.at.After(r.stopBoundary) && a.ended.After(r.stopBoundary) && a.status == http.StatusOK {
			accepted = true
			r.record("watchdog-registration", "at", a.at, "ended", a.ended, "status", a.status, "stopBoundary", r.stopBoundary)
			break
		}
	}
	if !accepted {
		r.violate("watchdog-registration", "no answered-200 registration after the stop boundary")
	}
	r.record("watchdog-stderr", "observedAt", time.Now(), "spawnedPid", pid, "lines", strings.Split(string(raw), "\n"))
}

func (r *w4Run) cleanStop() {
	r.violations = nil
	pane := r.rt.current(r.claimToken)
	running := pane.running()
	asked := time.Now()
	r.note("%s", r.legionClaims("suspend", "--claim", string(r.claimToken)))
	select {
	case <-pane.done:
	case <-time.After(time.Minute):
		r.fails("stopped", "shim pid %d still runs", pane.pid)
	}
	stopped := time.Now()
	r.record("stop", "asked", asked, "stopped", stopped, "shimPid", pane.pid, "runningWhenAsked", running)
	if os.Getenv("LEGION_E2E_W4_BASE_COMMIT") == "" {
		r.judgeStoppedWatchdog(pane, running)
	}
	for k := 1; k <= 6; k++ {
		w4SleepUntil(stopped.Add(time.Duration(k) * time.Minute))
		r.readSessions()
	}
	w4SleepUntil(stopped.Add(w4StoppedWatched))
	last := r.readSessions()
	var after []time.Time
	for _, a := range r.front.arrivals(r.sessionID) {
		if a.at.After(stopped) {
			after = append(after, a.at)
		}
	}
	r.record("stopped", "registrationsAfter", after, "lastRead", last.describe())
	if len(after) > 0 {
		r.violate("no-registration-after-stop", "%d registrations after the session stopped", len(after))
	}
	if last.failure != "" {
		r.violate("no-registration-after-stop", "the final session list was unreadable: %s", last.failure)
	} else if last.state == "live" {
		r.violate("no-registration-after-stop", "the stopped session is still live")
	}
	if os.Getenv("LEGION_E2E_W4_BASE_COMMIT") != "" && bytes.Contains(r.paneLog(), []byte("envoy-watchdog:")) {
		r.violate("base-has-no-watchdog", "base plugin emitted watchdog stderr")
	}
	r.verdict()
}

// judgeStoppedWatchdog reads the log of the launch that served the session from the start, not the
// claim's current one: a replacement launch's stop line is another process's transition.
func (r *w4Run) judgeStoppedWatchdog(ended *localPane, runningWhenAsked bool) {
	raw, err := os.ReadFile(r.launch.log)
	if err != nil {
		r.t.Fatalf("read the original launch's pane log: %v", err)
	}
	lines := w4WatchdogLines(raw)
	pid, pidErr := w4SpawnedPid(raw)
	generation := strconv.FormatUint(r.launch.spec.Generation, 10)
	r.record("watchdog-stopped-log", "shimPid", r.launch.pid, "paneLog", r.launch.log, "spawnedPid", pid, "generation", generation, "lines", lines)
	if ended != r.launch || !runningWhenAsked {
		r.violate("watchdog-stopped", "the clean stop did not end the original launch (shim pid %d): it waited on shim pid %d, running when asked: %v", r.launch.pid, ended.pid, runningWhenAsked)
		return
	}
	if pidErr != nil {
		r.violate("watchdog-stopped", "the original launch's log: %v", pidErr)
		return
	}
	at, count := -1, 0
	for i, line := range lines {
		if strings.HasPrefix(line, "envoy-watchdog: stopped session="+r.sessionID+" ") {
			at, count = i, count+1
		}
	}
	if count != 1 {
		r.violate("watchdog-stopped", "%d stopped lines for session %s in the original launch's log, want one", count, r.sessionID)
		return
	}
	line := lines[at]
	stopped, err := w4ReadStoppedWatchdog(line)
	if err != nil {
		r.violate("watchdog-stopped", "%v", err)
		return
	}
	r.record("watchdog-stopped", "session", stopped.session, "pid", stopped.pid, "generation", stopped.generation, "restarts", stopped.restarts, "episodeMs", stopped.episodeMs, "line", line)
	if stopped.pid != pid || stopped.generation != generation {
		r.violate("watchdog-stopped", "the stopped line names pid %d at generation %s; the original launch spawned pid %d at generation %s", stopped.pid, stopped.generation, pid, generation)
	}
	if at != len(lines)-1 {
		r.violate("watchdog-stopped", "%d watchdog lines follow the stopped line", len(lines)-1-at)
	}
}

func (r *w4Run) addViolations(rows []w4Violation) {
	for _, v := range rows {
		r.violate(v.assertion, "%s", v.detail)
	}
}
func (r *w4Run) violate(assertion, format string, args ...any) {
	detail := fmt.Sprintf(format, args...)
	r.violations = append(r.violations, w4Violation{assertion: assertion, detail: detail})
	fmt.Printf("   violation %s: %s\n", assertion, detail)
	r.record("violation", "assertion", assertion, "detail", detail)
}
func (r *w4Run) verdict() {
	if len(r.violations) > 0 {
		first := r.violations[0]
		r.fails(first.assertion, "%s (%d violations)", first.detail, len(r.violations))
	}
}

func (r *w4Run) record(kind string, pairs ...any) {
	fields := map[string]any{"recordedAt": time.Now().UTC(), "kind": kind, "run": r.name.String()}
	for i := 0; i+1 < len(pairs); i += 2 {
		fields[fmt.Sprint(pairs[i])] = pairs[i+1]
	}
	raw, err := json.Marshal(fields)
	if err != nil {
		r.t.Errorf("encode observation %s: %v", kind, err)
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, err := r.results.Write(append(raw, '\n')); err != nil {
		r.t.Errorf("append observation: %v", err)
	}
	if err := r.results.Sync(); err != nil {
		r.t.Errorf("sync observation: %v", err)
	}
}

func (r *w4Run) keepRaw(kind string, raw []byte) {
	r.mu.Lock()
	r.captures[kind]++
	n := r.captures[kind]
	r.mu.Unlock()
	if err := os.WriteFile(filepath.Join(r.evidence, fmt.Sprintf("%s-%d.json", kind, n)), raw, 0o600); err != nil {
		r.t.Errorf("keep %s: %v", kind, err)
	}
}

func (r *w4Run) keepTranscript() {
	if r.transcriptPath == "" {
		return
	}
	raw, err := os.ReadFile(r.transcriptPath)
	if err != nil {
		r.t.Errorf("keep transcript: %v", err)
		return
	}
	name := "transcript-" + r.name.state + ".jsonl"
	if err := os.WriteFile(filepath.Join(r.evidence, name), raw, 0o600); err != nil {
		r.t.Errorf("keep transcript: %v", err)
	}
	if pane := r.rt.current(r.claimToken); pane != nil {
		if raw, err := os.ReadFile(pane.log); err == nil {
			if err := os.WriteFile(filepath.Join(r.evidence, "pane-"+r.name.String()+".log"), raw, 0o600); err != nil {
				r.t.Errorf("keep pane log: %v", err)
			}
		}
	}
}

func (r *w4Run) noteListenerRestarts() {
	for _, x := range r.listener.Restarts() {
		r.record("listener-restart", "exited", x.Exited, "started", x.Started, "healthy", x.Healthy, "state", x.State, "error", fmt.Sprint(x.Err))
	}
	if err := os.WriteFile(filepath.Join(r.evidence, "listener-output.log"), []byte(r.listener.Output()), 0o600); err != nil {
		r.t.Errorf("keep listener output: %v", err)
	}
}

func w4SleepUntil(at time.Time) {
	if d := time.Until(at); d > 0 {
		time.Sleep(d)
	}
}
