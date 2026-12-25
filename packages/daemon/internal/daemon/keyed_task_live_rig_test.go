//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	keyedTaskProvider     = "keyedtask"
	keyedTaskSibling      = "keyedsibling"
	keyedTaskCoolSpan     = 25 * time.Second
	keyedTaskPublishBound = 8 * time.Second
	keyedTaskRetryWindow  = 75 * time.Second
	keyedTaskDrainWindow  = time.Minute
)

type keyedTaskPane struct {
	liveAgentProof
	token     claim.Token
	issueKey  string
	session   string
	rpcLog    string
	coolDir   string
	evidence  string
	model     *paneStandin
	front     *keyedTaskFront
	publish   *keyedTaskPublish
	sign      func(*http.Request)
	overrides overrides
	decide    atomic.Pointer[func(claim.Token, supervise.Event)]
}

func newKeyedTaskPane(t *testing.T) *keyedTaskPane {
	t.Helper()
	return newKeyedTaskPaneOf(t, false)
}

func newKeyedTaskPaneOf(t *testing.T, implementer bool) *keyedTaskPane {
	t.Helper()
	return newKeyedTaskPaneWith(t, implementer, func(_, legion string) string { return legion })
}

func newKeyedTaskPaneWith(t *testing.T, implementer bool, shim func(work, legion string) string) *keyedTaskPane {
	t.Helper()
	fixtureenv.Live(t)
	natsURL, omp := os.Getenv(liveNATSURLEnv), os.Getenv(liveOmpPathEnv)
	if natsURL == "" || omp == "" {
		t.Skipf("the live proof requires %s and %s", liveNATSURLEnv, liveOmpPathEnv)
	}
	root, work := proofCheckoutRoot(t), t.TempDir()
	evidence := work
	if path := os.Getenv(liveDaemonLogEnv); path != "" {
		evidence = filepath.Dir(path)
	}
	board := startScratchDispatchOn(t, scratchDispatchOptions{
		root: root, natsURL: natsURL, log: evidenceFile(t, filepath.Join(evidence, "dispatch.log")),
	})
	p := &keyedTaskPane{
		liveAgentProof: liveAgentProof{liveProof: newLiveProofWith(t, natsURL, false, true), omp: omp},
		rpcLog:         filepath.Join(evidence, "pane-rpc.jsonl"),
		coolDir:        filepath.Join(work, "cool"),
		evidence:       evidence,
	}
	p.cfg.DispatchURL = board.base
	p.cfg.ProbeInterval = time.Hour
	writeProofFile(t, p.cfg.DispatchTokenFile, board.token+"\n")
	var sibling claim.Token
	p.token, sibling, p.issueKey = seedMidTurnClaim(t, &p.liveProof, board.base, implementer)

	const profile = "keyed-task"
	home := filepath.Join(work, "home")
	p.legion = buildProofLegion(t, root, work)
	installProofPlugins(t, root, work, home, profile, omp)
	p.model = newPaneStandin(t, keyedTaskProvider)
	model := standinModel(keyedTaskProvider)
	profileDir := filepath.Join(home, ".omp", "profiles", profile, "agent")
	for _, dir := range []string{profileDir, p.coolDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	models, enabled := standinProviderEntry(keyedTaskProvider, p.model.url, true), "  - "+model+"\n"
	overlays := map[claim.Token]string{p.token: filepath.Join(work, "model.yml")}
	writeRoleOverlay(t, overlays[p.token], model)
	launcher := keyedTaskLauncher(t, omp, work, p.rpcLog, p.coolDir)
	if implementer {
		other := newPaneStandin(t, keyedTaskSibling)
		models += standinProviderEntry(keyedTaskSibling, other.url, true)
		enabled += "  - " + standinModel(keyedTaskSibling) + "\n"
		overlays[sibling] = filepath.Join(work, "sibling-model.yml")
		writeRoleOverlay(t, overlays[sibling], standinModel(keyedTaskSibling))
		launcher = keyedTaskRoleLauncher(t, work, launcher, omp)
	}
	writeProofFile(t, filepath.Join(profileDir, "models.yml"), "providers:\n"+models)
	writeProofFile(t, filepath.Join(profileDir, "config.yml"), "enabledModels:\n"+enabled+
		"startup:\n  setupWizard: false\nretry:\n  enabled: false\n  maxDelayMs: 1000\n")
	writeProofFile(t, p.rpcLog, "")
	p.rt = newLocalRuntime(t, p.cfg.StateDir, shim(work, p.legion), launcher, home, profile)
	p.rt.overlays = func(token claim.Token) []string { return []string{overlays[token]} }
	panesNATS := startSessionsNATS(t, evidence)
	p.envoy = paneEnvoyOn(t, startKeyedTaskListener(t, evidence, panesNATS), panesNATS, p.notices)
	p.rt.envoyURL, p.rt.natsURLs = p.envoy.listener, []string{p.envoy.natsURL}
	_, p.sign = (&rankCredentials{t: t}).scoped(p.cfg.Project)
	p.awaitBrokerCaller()
	p.front, p.rt.daemonURL = newKeyedTaskFront(t, p.cfg.DaemonURL, p.token)
	p.publish, p.cfg.EnvoyURL = newKeyedTaskPublish(t, p.envoy, p.token, p.sign)
	p.daemon = newRecordingLog(p.log())
	p.overrides = p.rt.daemonOverrides(p.rt)
	p.overrides.workflowTokens = &workflowTokenRecorder{}
	p.overrides.listen = heldSocketListen(takeHeldSocket(t, strings.TrimPrefix(p.cfg.DaemonURL, "http://")), p.cfg.Port)
	if implementer {
		p.overrides.outboxSweep = time.Second
	}
	p.overrides.beforeDecision = func(token claim.Token, ev supervise.Event) {
		if hook := p.decide.Load(); hook != nil {
			(*hook)(token, ev)
		}
	}
	p.d = startDaemonLogging(t, p.cfg, p.overrides, slog.New(p.daemon))
	p.awaitReady(p.token)
	if implementer {
		p.awaitReady(sibling)
	}
	pane := p.stored()
	p.session = pane.Session
	if pane.Session == "" || pane.SessionFile == "" || (!implementer && pane.Pending != nil) {
		t.Fatalf("setup: ready pane has session=%q file=%q pending=%+v", pane.Session, pane.SessionFile, pane.Pending)
	}
	t.Cleanup(func() {
		if body, err := os.ReadFile(pane.SessionFile); err == nil {
			writeProofFile(t, filepath.Join(evidence, "session.jsonl"), string(body))
		}
		p.model.mu.Lock()
		bodies := strings.Join(p.model.turnBodies, "\n")
		p.model.mu.Unlock()
		writeProofFile(t, filepath.Join(evidence, "model-inputs.jsonl"), bodies)
		writeProofFile(t, filepath.Join(evidence, "turn-reports.txt"), p.front.evidence())
	})
	p.awaitRole()
	p.awaitQuiet()
	p.note("session %s holds no task, runs no turn and holds the role; pane task asks held so far: %d", p.session, p.front.asks.Load())
	return p
}

func keyedTaskRoleLauncher(t *testing.T, work, implementer, omp string) string {
	t.Helper()
	launcher := filepath.Join(work, "select-pane-launcher")
	script := fmt.Sprintf("#!/usr/bin/env bash\nif [[ ${LEGION_ROLE:-} == implementer ]]; then exec %s \"$@\"; fi\nexec %s --no-skills \"$@\"\n",
		shellprefix.Word(implementer), shellprefix.Word(omp))
	if err := os.WriteFile(launcher, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return launcher
}

func keyedTaskLauncher(t *testing.T, omp, work, rpcLog, coolDir string) string {
	t.Helper()
	extension := filepath.Join(work, "cool-route.ts")
	writeProofFile(t, extension, fmt.Sprintf(`import { existsSync, readFileSync, writeFileSync } from "node:fs";
export default function (pi) {
  let context;
  let done = 0;
  pi.on("session_start", async (_event, ctx) => {
    context = ctx;
  });
  const timer = setInterval(() => {
    if (context === undefined || !existsSync(%[1]q)) return;
    const [seq, until] = readFileSync(%[1]q, "utf8").trim().split(" ").map(Number);
    if (!(seq > done)) return;
    done = seq;
    const models = context.models;
    const route = models?.current?.();
    const end = route === undefined || models?.recordFailure === undefined
      ? 0
      : models.recordFailure(route, { reason: "the proof cools this route", untilMs: until });
    writeFileSync(%[2]q, seq + " " + end + "\n");
  }, 50);
  timer.unref?.();
}
`, filepath.Join(coolDir, "cool"), filepath.Join(coolDir, "cooled")))
	launcher := filepath.Join(work, "record-pane-rpc")
	script := fmt.Sprintf("#!/usr/bin/env bash\nset -o pipefail\n%s --no-skills --extension %s \"$@\" | tee -a %s\n",
		shellprefix.Word(omp), shellprefix.Word(extension), shellprefix.Word(rpcLog))
	if err := os.WriteFile(launcher, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return launcher
}

func (p *keyedTaskPane) stored() supervise.Claim {
	p.t.Helper()
	return midTurnClaim(p.t, &p.liveAgentProof, p.token)
}

func startKeyedTaskListener(t *testing.T, logs, natsURL string) string {
	t.Helper()
	binary := testbuild.EnvoyBinary(t, "./cmd/listener")
	testbuild.ProvisionFixtureBuckets(t, natsURL)
	held, port := heldSocket(t)
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	broker := sharedScratchBroker()
	command := exec.Command(binary)
	command.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "ENVOY_LISTEN_FD=3", "ENVOY_LISTEN_HOST=127.0.0.1",
		"ENVOY_MACHINE_ID=keyed-task", "NATS_URLS=" + natsURL, "ENVOY_AGENT_SECRETS_URL=" + broker.url,
		"ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + broker.accountFile, "ENVOY_PUBLIC_URL=" + base,
	}
	command.ExtraFiles = []*os.File{held}
	log := sessionsLog(t, logs, "listener.log", nil)
	command.Stdout, command.Stderr = log, log
	startSessionsProcess(t, "the broker-verifying Envoy listener", command)
	_ = held.Close()
	sessionsAwait(t, "the Envoy listener's /healthz to answer healthy", 90*time.Second, func() bool {
		response, err := pollClient.Get(base + "/healthz")
		if err != nil {
			return false
		}
		defer response.Body.Close()
		var health struct {
			Status string `json:"status"`
		}
		return json.NewDecoder(response.Body).Decode(&health) == nil && health.Status == "healthy"
	})
	return base
}

func (p *keyedTaskPane) awaitBrokerCaller() {
	p.t.Helper()
	var status int
	var body []byte
	if !testwait.Holds(30*time.Second, 200*time.Millisecond, func() bool {
		req, err := http.NewRequestWithContext(p.t.Context(), http.MethodGet, p.envoy.listener+"/v1/roles/"+url.PathEscape(string(p.token)), nil)
		if err != nil {
			p.t.Fatal(err)
		}
		p.sign(req)
		resp, err := p.envoy.client.Do(req)
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		status = resp.StatusCode
		body, _ = io.ReadAll(resp.Body)
		return status == http.StatusOK || status == http.StatusNotFound
	}) {
		p.t.Fatalf("setup: the listener did not admit the broker credential of legion-daemon:%s: its role read answered %d %s", p.cfg.Project, status, body)
	}
	p.note("the listener admits the broker credential of legion-daemon:%s (its role read answered %d)", p.cfg.Project, status)
}

func (p *keyedTaskPane) deliver(task string) {
	p.t.Helper()
	path := "/legion/v1/operator/claims/" + string(p.token) + "/deliver"
	if status, body := p.d.request(http.MethodPost, path, api.DeliverRequest{Task: task}, true); status != http.StatusOK {
		p.t.Fatalf("setup: operator deliver returned %d %s", status, body)
	}
}

func (p *keyedTaskPane) coolRoute(seq int) time.Time {
	p.t.Helper()
	return p.coolRouteFor(seq, keyedTaskCoolSpan)
}

func (p *keyedTaskPane) coolRouteFor(seq int, span time.Duration) time.Time {
	p.t.Helper()
	until := time.Now().Add(span)
	trigger := filepath.Join(p.coolDir, "cool")
	writeProofFile(p.t, trigger+".next", fmt.Sprintf("%d %d\n", seq, until.UnixMilli()))
	if err := os.Rename(trigger+".next", trigger); err != nil {
		p.t.Fatal(err)
	}
	var end int64
	if !testwait.Holds(10*time.Second, 20*time.Millisecond, func() bool {
		body, err := os.ReadFile(filepath.Join(p.coolDir, "cooled"))
		if err != nil {
			return false
		}
		fields := strings.Fields(string(body))
		if len(fields) != 2 || fields[0] != strconv.Itoa(seq) {
			return false
		}
		end, _ = strconv.ParseInt(fields[1], 10, 64)
		return true
	}) {
		p.t.Fatalf("setup: the pane's extension did not answer cooling request %d", seq)
	}
	if end < until.UnixMilli() {
		p.t.Fatalf("setup: the pane's router cools its route until %d, want at least %d", end, until.UnixMilli())
	}
	cooled := time.UnixMilli(end)
	p.note("the pane's router cools its only route until %s, past its 1s retry.maxDelayMs (request %d)", cooled.UTC().Format(time.RFC3339Nano), seq)
	return cooled
}

func (p *keyedTaskPane) roleHolder() (int, listenerwire.RoleHolder) {
	p.t.Helper()
	ctx, cancel := context.WithTimeout(p.t.Context(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.envoy.listener+"/v1/roles/"+url.PathEscape(string(p.token)), nil)
	if err != nil {
		p.t.Fatal(err)
	}
	resp, err := p.envoy.client.Do(req)
	if err != nil {
		return 0, listenerwire.RoleHolder{}
	}
	defer resp.Body.Close()
	var holder listenerwire.RoleHolder
	if resp.StatusCode == http.StatusOK {
		if err := json.NewDecoder(resp.Body).Decode(&holder); err != nil {
			p.t.Fatalf("setup: decode the listener's holder: %v", err)
		}
	}
	return resp.StatusCode, holder
}

func (p *keyedTaskPane) awaitRole() {
	p.t.Helper()
	var status int
	var holder listenerwire.RoleHolder
	if !testwait.Holds(30*time.Second, 100*time.Millisecond, func() bool {
		status, holder = p.roleHolder()
		return status == http.StatusOK && holder.Holder == p.session && holder.HolderState == "live"
	}) {
		p.t.Fatalf("setup: the listener holds no live grant of %s to session %s: status=%d holder=%+v", p.token, p.session, status, holder)
	}
	p.note("the listener grants %s to session %s at holder epoch %d", p.token, holder.Holder, holder.HolderEpoch)
}

func (p *keyedTaskPane) awaitQuiet() {
	p.t.Helper()
	if !testwait.Holds(time.Minute, 100*time.Millisecond, func() bool {
		c := p.stored()
		return c.Pending == nil && (c.State == supervise.StateIdle || c.State == supervise.StateReady) &&
			!keyedTaskRunOpen(readMidTurnFrames(p.t, p.rpcLog))
	}) {
		c := p.stored()
		p.t.Fatalf("setup: the pane did not settle with no task and no open run: state=%s pending=%+v", c.State, c.Pending)
	}
}

func keyedTaskRunOpen(frames []midTurnFrame) bool {
	open := false
	for _, f := range frames {
		switch {
		case f.Type == "agent_start":
			open = true
		case f.Type == "agent_end" && (f.IsTerminal == nil || *f.IsTerminal):
			open = false
		}
	}
	return open
}

func (p *keyedTaskPane) runEndedAfter(line int) bool {
	p.t.Helper()
	for _, f := range readMidTurnFrames(p.t, p.rpcLog) {
		if f.line > line && f.Type == "agent_end" && (f.IsTerminal == nil || *f.IsTerminal) {
			return true
		}
	}
	return false
}

type keyedTaskCard struct {
	paneTask
	line int
	key  string
}

func (p *keyedTaskPane) cards(delivery string) []keyedTaskCard {
	p.t.Helper()
	return p.cardsWhere(func(task paneTask) bool { return task.DeliveryID == delivery })
}

func (p *keyedTaskPane) cardsWhere(matches func(paneTask) bool) []keyedTaskCard {
	p.t.Helper()
	stored := map[string]paneTask{}
	for _, task := range p.envoy.tasksTo(p.token) {
		if matches(task) && task.Status == http.StatusOK && task.Holder == p.session && task.EventID != "" {
			stored[task.EventID] = task
		}
	}
	var cards []keyedTaskCard
	keys := keyedTaskCardKeys(p.t, p.rpcLog)
	for _, f := range readMidTurnFrames(p.t, p.rpcLog) {
		if f.Type != "message_end" || f.Message.Role != "custom" || f.Message.CustomType != "envoy-message" {
			continue
		}
		if task, ok := stored[f.Message.Details.EventID]; ok {
			cards = append(cards, keyedTaskCard{paneTask: task, line: f.line, key: keys[f.line]})
		}
	}
	return cards
}

func keyedTaskCardKeys(t *testing.T, path string) map[int]string {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	keys := map[int]string{}
	for i, raw := range bytes.Split(body, []byte{'\n'}) {
		var card struct {
			Type    string `json:"type"`
			Message struct {
				Details struct {
					DedupeKey string `json:"dedupe_key"`
				} `json:"details"`
			} `json:"message"`
		}
		if bytes.Contains(raw, []byte(`"dedupe_key"`)) && json.Unmarshal(raw, &card) == nil && card.Type == "message_end" {
			keys[i+1] = card.Message.Details.DedupeKey
		}
	}
	return keys
}

func keyedTaskStamped(cardKey, publishKey string) bool {
	return strings.TrimPrefix(cardKey, "envoy.role.forward.") == "legion-task:"+publishKey
}

func (p *keyedTaskPane) storedTask(marker string) (paneTask, bool) {
	for _, task := range p.envoy.tasksTo(p.token) {
		if task.Status == http.StatusOK && task.Holder == p.session && task.EventID != "" && strings.Contains(task.Message, marker) {
			return task, true
		}
	}
	return paneTask{}, false
}

func keyedTaskPendingText(d *supervise.Delivery) string {
	if d == nil {
		return "none"
	}
	return fmt.Sprintf("%s (confirmed=%t ran=%t providerErrorRetries=%d eventID=%q publishKey=%q delivered=%t)",
		d.ID, !d.ConfirmedAt.IsZero(), d.Ran, d.ProviderErrorRetries, d.EventID, d.PublishKey, !d.DeliveredAt.IsZero())
}

type keyedTaskRefusal struct {
	delivery string
	held     *keyedTaskHeld
	first    keyedTaskCard
	report   *keyedTaskReport
	answered bool
	released time.Time
}

func (p *keyedTaskPane) refuseBeforeConfirmation(nonce string) keyedTaskRefusal {
	p.t.Helper()
	return p.refuseHeld(p.takeHeld(nonce, func() { p.deliver(nonce) }))
}

func (p *keyedTaskPane) refuseHeld(r keyedTaskRefusal) keyedTaskRefusal {
	p.t.Helper()
	held, report := r.held, r.report
	report.release <- struct{}{}
	if !testwait.Holds(2*time.Second, 20*time.Millisecond, func() bool { return p.front.forwarded(report) }) {
		p.t.Fatal("setup: the front did not forward the refusal to the daemon")
	}
	testwait.Holds(2*time.Second, 20*time.Millisecond, func() bool {
		status, _ := p.front.answer(report)
		return status != 0 || time.Since(held.started) >= keyedTaskPublishBound-time.Second
	})
	status, _ := p.front.answer(report)
	r.answered = status != 0
	if elapsed := time.Since(held.started); elapsed >= keyedTaskPublishBound {
		p.t.Fatalf("setup: the publish answer was held %s, too close to the daemon's publish timeout", elapsed)
	}
	if d := p.stored().Pending; d == nil || d.ID != r.delivery || !d.ConfirmedAt.IsZero() {
		p.t.Fatalf("setup: the task must be unconfirmed when its publish answer is released: pending %s", keyedTaskPendingText(d))
	}
	r.released = p.releasePublish(held)
	p.note("released the publish answer %s after the publish; the daemon had answered the refusal before that: %t (status %d)",
		r.released.Sub(held.started).Round(time.Millisecond), r.answered, status)
	return r
}

func (p *keyedTaskPane) takeHeld(nonce string, start func()) keyedTaskRefusal {
	p.t.Helper()
	return p.takeHeldWithin(nonce, 30*time.Second, start)
}

func (p *keyedTaskPane) takeHeldWithin(nonce string, within time.Duration, start func()) keyedTaskRefusal {
	p.t.Helper()
	p.publish.holdNext(nonce)
	p.front.holdNext.Store(true)
	start()
	held := testwait.ReceiveWithin(p.t, within, "the task's publish", "setup: the real listener's answer is held from the daemon", p.publish.held)
	var stored struct {
		Holder    string `json:"holder"`
		EventID   string `json:"event_id"`
		Duplicate bool   `json:"duplicate"`
	}
	if held.answer.Code != http.StatusOK || json.Unmarshal(held.answer.Body.Bytes(), &stored) != nil ||
		stored.Holder != p.session || stored.EventID == "" || stored.Duplicate {
		p.t.Fatalf("setup: the listener answered the first publish of %+v with %d %s, want a new copy stored for session %s",
			held.task, held.answer.Code, held.answer.Body, p.session)
	}
	r := keyedTaskRefusal{delivery: held.task.DeliveryID, held: held}
	p.note("the listener stored delivery %s under key %s as event %s for session %s; its answer is held from the daemon",
		r.delivery, held.task.DedupeKey, stored.EventID, p.session)
	select {
	case r.report = <-p.front.held:
	case <-time.After(time.Until(held.started.Add(keyedTaskPublishBound - 2*time.Second))):
		p.t.Fatalf("setup: no turn report of the pane reached the daemon front within %s of the held publish; cards %d, model requests carrying the task %d",
			keyedTaskPublishBound-2*time.Second, len(p.cards(r.delivery)), p.model.turnsHolding(nonce))
	}
	currentCopy := func(task paneTask) bool { return task.EventID == stored.EventID }
	if !testwait.Holds(time.Second, 20*time.Millisecond, func() bool {
		cards := p.cardsWhere(currentCopy)
		return len(cards) == 1 && p.runEndedAfter(cards[0].line)
	}) {
		p.t.Fatalf("setup: when the report arrived the pane had not taken card %s once in a run that ended: cards %+v", stored.EventID, p.cards(r.delivery))
	}
	r.first = p.cardsWhere(currentCopy)[0]
	if n := p.model.turnsHolding(nonce); n != 0 {
		p.t.Fatalf("setup: %d model requests carried the task; the run that took it must end before its first request", n)
	}
	p.requireOwnKey("the refusal", r.report, r.first, held.task.DedupeKey)
	before := p.stored()
	if d := before.Pending; d == nil || d.ID != r.delivery || !d.ConfirmedAt.IsZero() {
		p.t.Fatalf("setup: the daemon must still wait on its publish answer when the refusal reaches it: pending %s", keyedTaskPendingText(d))
	}
	p.note("RPC line %d: card %s carries dedupe key %s; the run ended with no model request; the plugin's own report (generation %d, sequence %d) names key %s; the store still owes %s",
		r.first.line, r.first.EventID, r.first.key, r.report.Generation, r.report.Sequence, r.report.Carried, keyedTaskPendingText(before.Pending))
	return r
}

func (p *keyedTaskPane) releasePublish(held *keyedTaskHeld) time.Time {
	p.t.Helper()
	released := time.Now()
	close(held.release)
	select {
	case <-held.written:
	case <-time.After(5 * time.Second):
		p.t.Fatal("setup: the held publish answer was not written back")
	}
	if held.abandoned.Load() {
		p.t.Fatal("setup: the daemon gave up its publish before the held answer was released")
	}
	return released
}

func (p *keyedTaskPane) requireOwnKey(what string, report *keyedTaskReport, card keyedTaskCard, key string) {
	p.t.Helper()
	if !keyedTaskStamped(card.key, key) {
		p.t.Fatalf("setup: %s: card %s reached session %s with dedupe key %q, want legion-task:%s: the listener did not stamp the daemon's signed publish",
			what, card.EventID, p.session, card.key, key)
	}
	if report.Outcome != "refused" || !report.Unprompted || report.HTTPStatus != 0 || report.Carried != key {
		p.t.Fatalf("setup: %s: card %s got outcome %q, unprompted=%t, HTTP status %d and key %q. Expected an unprompted refusal with status 0 and key %q",
			what, card.EventID, report.Outcome, report.Unprompted, report.HTTPStatus, report.Carried, key)
	}
}

func (p *keyedTaskPane) confirmedFirstControl(seq int) {
	p.t.Helper()
	nonce := "KEYED-CONTROL-" + randomSuffix(p.t)
	p.coolRoute(seq)
	p.front.holdNext.Store(true)
	p.deliver(nonce)
	report := testwait.ReceiveWithin(p.t, 30*time.Second, "the control task's turn report", "setup: the same-pane control", p.front.held)
	task, ok := p.storedTask(nonce)
	if !ok {
		p.t.Fatalf("setup: the listener stored no copy of the control task for session %s", p.session)
	}
	if !testwait.Holds(15*time.Second, 50*time.Millisecond, func() bool {
		d := p.stored().Pending
		return d == nil || d.ID != task.DeliveryID || !d.ConfirmedAt.IsZero()
	}) {
		p.t.Fatalf("setup: the control task %s was neither confirmed nor retired while its report was held", task.DeliveryID)
	}
	if !testwait.Holds(time.Second, 20*time.Millisecond, func() bool { return len(p.cards(task.DeliveryID)) == 1 }) {
		p.t.Fatalf("setup: the control run's report arrived with cards %+v, want the one card of %s", p.cards(task.DeliveryID), task.DeliveryID)
	}
	p.requireOwnKey("the same-pane control", report, p.cards(task.DeliveryID)[0], task.DedupeKey)
	report.release <- struct{}{}
	if !testwait.Holds(keyedTaskRetryWindow, 100*time.Millisecond, func() bool { return len(p.cards(task.DeliveryID)) > 1 }) {
		p.t.Fatalf("setup: same-pane control: the refusal of %s, which reached the daemon after the card was confirmed, brought no retry card within %s; cards %+v",
			task.DeliveryID, keyedTaskRetryWindow, p.cards(task.DeliveryID))
	}
	retry := p.cards(task.DeliveryID)[1]
	p.note("same-pane control: the refusal of %s reached the daemon after its card was confirmed, and retry card %s (key %s) reached session %s at RPC line %d",
		task.DeliveryID, retry.EventID, retry.DedupeKey, p.session, retry.line)
}

func (p *keyedTaskPane) drain(delivery, nonce string, wantCards int) {
	p.t.Helper()
	if !testwait.Holds(keyedTaskDrainWindow, 100*time.Millisecond, func() bool {
		cards := p.cards(delivery)
		if len(cards) == 0 || !p.runEndedAfter(cards[len(cards)-1].line) || p.model.turnsHolding(nonce) == 0 {
			return false
		}
		c := p.stored()
		return c.Session == p.session && c.Pending == nil && (c.State == supervise.StateIdle || c.State == supervise.StateReady)
	}) {
		c := p.stored()
		p.t.Fatalf("drain: session %s did not answer and retire %s: state %s, pending %s, cards %d, model requests carrying it %d",
			p.session, delivery, c.State, keyedTaskPendingText(c.Pending), len(p.cards(delivery)), p.model.turnsHolding(nonce))
	}
	if testwait.Holds(liveSettle, 50*time.Millisecond, func() bool { return len(p.cards(delivery)) > wantCards }) {
		p.t.Fatalf("drain: %d cards of %s reached session %s, want %d", len(p.cards(delivery)), delivery, p.session, wantCards)
	}
	if n, launches := len(p.cards(delivery)), len(p.rt.LaunchesOf(p.token)); n != wantCards || launches != 1 {
		p.t.Fatalf("drain: %d cards of %s and %d launches, want %d cards in one launch", n, delivery, launches, wantCards)
	}
}

type keyedTaskReport struct {
	Generation uint64 `json:"generation"`
	Sequence   uint64 `json:"sequence"`
	Outcome    string `json:"outcome"`
	Message    string `json:"message"`
	HTTPStatus int    `json:"httpStatus"`
	Unprompted bool   `json:"unprompted"`
	Carried    string `json:"carried"`

	arrived                  time.Time
	release                  chan struct{}
	forwardAt                time.Time
	status                   int
	answeredAt               time.Time
	acknowledgeAsPredecessor atomic.Bool
}

type keyedTaskFront struct {
	token    claim.Token
	holdNext atomic.Bool
	asks     atomic.Int32
	held     chan *keyedTaskReport

	mu   sync.Mutex
	seen []*keyedTaskReport
}

func newKeyedTaskFront(t *testing.T, target string, token claim.Token) (*keyedTaskFront, string) {
	t.Helper()
	upstream, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	f := &keyedTaskFront{token: token, held: make(chan *keyedTaskReport, 4)}
	done := make(chan struct{})
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		path := req.URL.Path
		if req.Method != http.MethodPost || (path != "/legion/v1/claims/turn-outcome" && path != "/legion/v1/claims/task") {
			proxy.ServeHTTP(w, req)
			return
		}
		body, err := io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err != nil {
			http.Error(w, "read the pane's request", http.StatusBadRequest)
			return
		}
		var caller struct {
			ClaimToken string `json:"claimToken"`
		}
		if json.Unmarshal(body, &caller) != nil || caller.ClaimToken != string(token) {
			req.Body = io.NopCloser(bytes.NewReader(body))
			proxy.ServeHTTP(w, req)
			return
		}
		if path == "/legion/v1/claims/task" {
			f.asks.Add(1)
			select {
			case <-done:
			case <-req.Context().Done():
			}
			return
		}
		report := &keyedTaskReport{arrived: time.Now(), release: make(chan struct{}, 1)}
		_ = json.Unmarshal(body, report)
		f.mu.Lock()
		f.seen = append(f.seen, report)
		f.mu.Unlock()
		if f.holdNext.CompareAndSwap(true, false) {
			f.held <- report
			select {
			case <-report.release:
			case <-done:
				return
			}
		}
		req.Body = io.NopCloser(bytes.NewReader(body))
		req.ContentLength = int64(len(body))
		req.Header.Del("Content-Length")
		ctx, cancel := context.WithTimeout(context.WithoutCancel(req.Context()), 2*time.Minute)
		defer cancel()
		f.mu.Lock()
		report.forwardAt = time.Now()
		f.mu.Unlock()
		answer := httptest.NewRecorder()
		if report.acknowledgeAsPredecessor.Load() {
			answer.Header().Set("Content-Type", "application/json")
			answer.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(answer).Encode(claim.TurnOutcomeResponse{RefusedRun: 1})
		} else {
			proxy.ServeHTTP(answer, req.WithContext(ctx))
		}
		f.mu.Lock()
		report.status, report.answeredAt = answer.Code, time.Now()
		f.mu.Unlock()
		keyedTaskWrite(w, answer)
	}))
	t.Cleanup(func() {
		close(done)
		front.Close()
	})
	return f, front.URL
}

func (f *keyedTaskFront) forwarded(report *keyedTaskReport) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return !report.forwardAt.IsZero()
}

func (f *keyedTaskFront) answer(report *keyedTaskReport) (int, time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return report.status, report.answeredAt
}

func (f *keyedTaskFront) evidence() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var lines strings.Builder
	for _, r := range f.seen {
		fmt.Fprintf(&lines, "arrived=%s generation=%d sequence=%d outcome=%s unprompted=%t httpStatus=%d carried=%q forwarded=%s answered=%d at %s\n",
			r.arrived.UTC().Format(time.RFC3339Nano), r.Generation, r.Sequence, r.Outcome, r.Unprompted, r.HTTPStatus, r.Carried,
			r.forwardAt.UTC().Format(time.RFC3339Nano), r.status, r.answeredAt.UTC().Format(time.RFC3339Nano))
	}
	fmt.Fprintf(&lines, "task asks held: %d\n", f.asks.Load())
	return lines.String()
}

type keyedTaskHeld struct {
	task      rigTask
	answer    *httptest.ResponseRecorder
	started   time.Time
	release   chan struct{}
	written   chan struct{}
	abandoned atomic.Bool
}

type keyedTaskGate func(req *http.Request, task rigTask, payload string) bool

type keyedTaskPublish struct {
	envoy   *paneEnvoy
	sign    func(*http.Request)
	holding atomic.Pointer[string]
	held    chan *keyedTaskHeld
	gate    atomic.Pointer[keyedTaskGate]
}

func (p *keyedTaskPublish) holdNext(marker string) { p.holding.Store(&marker) }

func newKeyedTaskPublish(t *testing.T, envoy *paneEnvoy, token claim.Token, sign func(*http.Request)) (*keyedTaskPublish, string) {
	t.Helper()
	p := &keyedTaskPublish{envoy: envoy, sign: sign, held: make(chan *keyedTaskHeld, 1)}
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost || req.URL.Path != "/v1/messages/publish" {
			envoy.ServeHTTP(w, req)
			return
		}
		started := time.Now()
		body, err := io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err != nil {
			http.Error(w, "read the publish request", http.StatusBadRequest)
			return
		}
		req.Body = io.NopCloser(bytes.NewReader(body))
		var published listenerPublish
		_ = json.Unmarshal(body, &published)
		task, isTask := taskOf(published.Topic, published.Message, []byte(published.Payload), published.DedupeKey)
		if !isTask || task.Claim != token {
			envoy.ServeHTTP(w, req)
			return
		}
		if gate := p.gate.Load(); gate != nil && !(*gate)(req, task, published.Payload) {
			return
		}
		answer := p.forward(req, body, task, published.Payload)
		marker := p.holding.Load()
		if marker == nil || !strings.Contains(task.Message, *marker) || !p.holding.CompareAndSwap(marker, nil) {
			keyedTaskWrite(w, answer)
			return
		}
		h := &keyedTaskHeld{task: task, answer: answer, started: started, release: make(chan struct{}), written: make(chan struct{})}
		p.held <- h
		select {
		case <-h.release:
			keyedTaskWrite(w, h.answer)
		case <-req.Context().Done():
			h.abandoned.Store(true)
		}
		close(h.written)
	}))
	t.Cleanup(front.Close)
	return p, front.URL
}

func (p *keyedTaskPublish) forward(req *http.Request, body []byte, task rigTask, payload string) *httptest.ResponseRecorder {
	answer := httptest.NewRecorder()
	taken := paneTask{rigTask: task, At: time.Now()}
	var named struct {
		Replaces   string `json:"replaces"`
		Generation uint64 `json:"generation"`
	}
	_ = json.Unmarshal([]byte(payload), &named)
	taken.Replaces, taken.Generation = named.Replaces, named.Generation
	out, err := http.NewRequestWithContext(req.Context(), http.MethodPost, p.envoy.listener+"/v1/messages/publish", bytes.NewReader(body))
	if err != nil {
		http.Error(answer, err.Error(), http.StatusInternalServerError)
		return answer
	}
	out.Header = req.Header.Clone()
	out.Header.Del("Accept-Encoding")
	p.sign(out)
	response, err := p.envoy.client.Do(out)
	if err != nil {
		taken.Status = http.StatusBadGateway
		p.envoy.record(taken)
		http.Error(answer, err.Error(), http.StatusBadGateway)
		return answer
	}
	defer response.Body.Close()
	for key, values := range response.Header {
		answer.Header()[key] = values
	}
	answer.WriteHeader(response.StatusCode)
	_, _ = io.Copy(answer, response.Body)
	taken.Status = response.StatusCode
	var stored struct {
		Holder    string `json:"holder"`
		EventID   string `json:"event_id"`
		Duplicate bool   `json:"duplicate"`
	}
	if response.StatusCode == http.StatusOK && json.Unmarshal(answer.Body.Bytes(), &stored) == nil {
		taken.Holder, taken.Duplicate = stored.Holder, stored.Duplicate
		if !stored.Duplicate {
			taken.EventID = stored.EventID
		}
	}
	p.envoy.record(taken)
	return answer
}

func keyedTaskWrite(w http.ResponseWriter, answer *httptest.ResponseRecorder) {
	for key, values := range answer.Header() {
		w.Header()[key] = values
	}
	w.WriteHeader(answer.Code)
	_, _ = w.Write(answer.Body.Bytes())
}
