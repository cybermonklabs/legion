//go:build e2e

package daemon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/roleholder"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const roleGrantReceiptWindow = 15 * time.Second

//nolint:paralleltest // fixtureenv.Live changes the process environment.
func TestRoleGrantDeliversTheOwedTaskWithoutAnotherReadyLive(t *testing.T) {
	p := newRoleGrantPane(t, roleGrantDelayedReply)
	p.deliver()
	refusal := testwait.Receive(t, "setup: the real listener's held no-holder publish reply", p.publish.refused)
	delivery := p.requireNoHolder(refusal)
	stream := p.requireShim()

	p.roles.unblockRole(p.token)
	granted := p.awaitGrant()
	p.awaitHeldReady()
	if elapsed := time.Since(refusal.started); elapsed >= 8*time.Second {
		t.Fatalf("setup: held the no-holder reply for %s, too close to the daemon's publish timeout", elapsed)
	}
	close(p.publish.release)
	p.note("released the held no-holder reply after the grant to %s at epoch %d", granted.Holder, granted.HolderEpoch)

	if !testwait.Holds(roleGrantReceiptWindow, 50*time.Millisecond, func() bool {
		return p.receipts(delivery).cards != 0 || p.model.turns() != 0
	}) {
		if owed := p.owed(); owed.ID != delivery || owed.SendFailures == 0 || !owed.ConfirmedAt.IsZero() {
			t.Fatalf("setup: the delayed refusal did not leave delivery %s owed and unconfirmed: %+v", delivery, owed)
		}
		p.requireHeldTraffic(1)
		if p.requireShim() != stream {
			t.Fatal("setup: the shim reconnected while the second ready was held")
		}
		p.requireNoTurn()
		p.note("zero cards and model requests for %s during %s with the second ready held", delivery, roleGrantReceiptWindow)
		p.releaseReady()
		p.awaitReceipt(delivery, "setup: same-pane control after releasing only the held ready", 30*time.Second)
		p.drain(delivery, 2)
		p.note("same-pane control received exactly one card and model input after releasing only the held ready")
		t.Fatal("FAIL role-grant-delivery: the listener granted the role to the live pane and the owed task reached no card before the second ready")
	}
	p.awaitReceipt(delivery, "role-grant-delivery: the granted pane's first model input", roleGrantReceiptWindow)
	p.drain(delivery, 1)
	if p.requireShim() != stream {
		t.Fatal("setup: the shim reconnected while the second ready was held")
	}
	p.releaseReady()
	p.drain(delivery, 2)
}

//nolint:paralleltest // fixtureenv.Live changes the process environment.
func TestRoleGrantCommittedWhileDaemonDownReachesTheSamePaneLive(t *testing.T) {
	p := newRoleGrantPane(t, roleGrantDuringRestart)
	pane := p.rt.current(p.token)
	if pane == nil || !pane.running() {
		t.Fatal("setup: no running pane before daemon shutdown")
	}
	oldShim := p.requireShim()
	p.deliver()
	refusal := testwait.Receive(t, "setup: the listener refused the owed task before daemon shutdown", p.publish.refused)
	delivery := p.requireNoHolder(refusal)
	close(p.publish.release)
	if !testwait.Holds(10*time.Second, 50*time.Millisecond, func() bool {
		row := p.owed()
		return row.ID == delivery && row.SendFailures > 0 && row.ConfirmedAt.IsZero()
	}) {
		t.Fatalf("setup: delivery %s was not durably owed and unconfirmed after the no-holder reply", delivery)
	}

	p.d.stop()
	exited := time.Now()
	stopped := lastBootStopped(t, p.cfg)
	if stopped == nil || stopped.After(exited) || !pane.running() {
		t.Fatalf("setup: old daemon exit or surviving pane missing; stored stop=%v, pane PID=%d running=%t", stopped, pane.pid, pane.running())
	}
	if status, _ := p.roleHolder(); status != http.StatusNotFound || p.owed().ID != delivery {
		t.Fatalf("setup: after the old daemon exited, role lookup returned %d or the owed row changed", status)
	}
	p.note("old daemon returned at %s with stored stop %s; delivery %s still owed; original pane PID %d is running", exited.UTC(), stopped.UTC(), delivery, pane.pid)

	p.roles.unblockRole(p.token)
	committed := p.awaitGrant()
	p.awaitHeldReady()
	p.requireNoTurn()
	if p.owed().ID != delivery || !pane.running() {
		t.Fatalf("setup: after the offline grant, delivery %s or original pane PID %d was lost", delivery, pane.pid)
	}
	p.note("pre-restart read found grant to session %s at holder epoch %d", committed.Holder, committed.HolderEpoch)

	p.publish.restarting.Store(true)
	p.d = startDaemonLogging(t, p.cfg, p.overrides, p.log())
	if !testwait.Holds(30*time.Second, 50*time.Millisecond, func() bool {
		conn, ok := p.rt.conns.Conn(p.token)
		return ok && conn != oldShim
	}) {
		t.Fatal("setup: the original pane did not reconnect its shim to the restarted daemon")
	}
	p.note("the original shim reconnected after restart; no later ready or task ask crossed the HTTP front")
	p.requireHeldTraffic(1)
	if current := p.awaitGrant(); current.HolderEpoch != committed.HolderEpoch || current.ClaimRevision != committed.ClaimRevision {
		t.Fatalf("setup: restart changed the committed grant: before=%+v after=%+v", committed, current)
	}
	p.awaitReceipt(delivery, "FAIL role-grant-during-downtime: the committed grant did not deliver the owed task after restart", roleGrantReceiptWindow)
	p.drain(delivery, 1)
	if !pane.running() || p.rt.current(p.token) != pane || p.traffic.tasks.Load() != 0 {
		t.Fatalf("setup: pane PID %d did not survive restart and drain, or a task ask was attempted (%d)", pane.pid, p.traffic.tasks.Load())
	}
	read := p.publish.bootHolder.Load()
	if read == nil || read.Holder != committed.Holder || read.HolderEpoch != committed.HolderEpoch ||
		read.ClaimRevision != committed.ClaimRevision || p.publish.publishedBeforeRead.Load() {
		t.Fatalf("FAIL role-grant-startup-holder: delivery %s reached the pane, but the daemon did not read the committed holder and epoch before publishing it; lookup=%+v", delivery, read)
	}
	p.note("startup read session %s at holder epoch %d before delivering %s to the original pane", read.Holder, read.HolderEpoch, delivery)
}

//nolint:paralleltest // fixtureenv.Live changes the process environment.
func TestRoleGrantBeforeTheFirstPublishReachesThePaneLive(t *testing.T) {
	p := newRoleGrantPane(t, roleGrantBeforePublish)
	p.deliver()
	parked := testwait.Receive(t, "setup: first task publish parked upstream of the listener", p.publish.parked)
	if parked.DeliveryID != p.owed().ID || parked.DedupeKey == "" || len(p.listener.tasksTo(p.token)) != 0 {
		t.Fatalf("setup: the first publish was not parked before reaching the listener: %+v", parked)
	}
	p.roles.unblockRole(p.token)
	p.awaitGrant()
	p.awaitHeldReady()
	p.requireNoTurn()
	if elapsed := time.Since(parked.started); elapsed >= 8*time.Second {
		t.Fatalf("setup: the parked publish spent %s before the grant, too close to its timeout", elapsed)
	}

	released := time.Now()
	close(p.publish.release)
	p.awaitReceipt(parked.DeliveryID, "setup: grant-before-publish timing control", roleGrantReceiptWindow)
	elapsed := time.Since(released)
	p.note("grant-before-publish reached the joined card and model input in %s", elapsed.Round(time.Millisecond))
	if elapsed >= roleGrantReceiptWindow/3 {
		t.Fatalf("setup: the timing control took %s; want less than one third of %s", elapsed, roleGrantReceiptWindow)
	}
	p.drain(parked.DeliveryID, 1)
}

//nolint:paralleltest // fixtureenv.Live changes the process environment.
func TestRoleGrantDroppedByAFullWakeReporterReachesThePaneAfterAnEarlyReadyLive(t *testing.T) {
	p := newRoleGrantPane(t, roleGrantSaturatedWake)
	p.fillWakeReporter()
	p.deliver()
	refusal := testwait.Receive(t, "setup: the real listener's held no-holder publish reply", p.publish.refused)
	delivery := p.requireNoHolder(refusal)
	stream := p.requireShim()

	p.roles.unblockRole(p.token)
	granted := p.awaitGrant()
	p.requireGrantWakeDropped(granted)
	p.awaitHeldReady()
	p.releaseReady()
	p.requireReadyAnsweredBeforeRefusal(delivery)
	if elapsed := time.Since(refusal.started); elapsed >= 8*time.Second {
		t.Fatalf("setup: held the no-holder reply for %s, too close to the daemon's publish timeout", elapsed)
	}
	reads, probes := p.publish.roleReads.Load(), p.probes.Load()
	released := time.Now()
	close(p.publish.release)
	p.note("released the held no-holder reply after the daemon answered the second ready; the grant to %s at epoch %d reached no bus", granted.Holder, granted.HolderEpoch)

	if !testwait.Holds(roleGrantReceiptWindow, 50*time.Millisecond, func() bool {
		return p.receipts(delivery).cards != 0 || p.model.turns() != 0
	}) {
		if owed := p.owed(); owed.ID != delivery || owed.SendFailures == 0 || !owed.ConfirmedAt.IsZero() {
			t.Fatalf("setup: the released refusal did not leave delivery %s owed and unconfirmed: %+v", delivery, owed)
		}
		if attempts := p.listener.tasksTo(p.token); len(attempts) != 1 {
			t.Fatalf("setup: want only the refused publish of %s, the listener saw %+v", delivery, attempts)
		}
		if p.requireShim() != stream {
			t.Fatal("setup: the shim reconnected after the refusal")
		}
		p.requireNoTurn()
		if current := p.awaitGrant(); current.Holder != granted.Holder || current.HolderEpoch != granted.HolderEpoch {
			t.Fatalf("setup: the grant changed while the task waited: before=%+v after=%+v", granted, current)
		}
		p.requireGrantNeverReported()
		p.note("zero cards and model requests for %s during %s; after the release the daemon read the role %d times and made %d runtime probes; the pane made %d task asks",
			delivery, roleGrantReceiptWindow, p.publish.roleReads.Load()-reads, p.probes.Load()-probes, p.traffic.tasks.Load())
		t.Fatal("FAIL role-grant-saturated-wake: the listener's full wake reporter dropped the grant to the live pane, the second ready reached the daemon before the no-holder reply, and the owed task reached no card")
	}
	p.awaitReceipt(delivery, "FAIL role-grant-saturated-wake: the granted pane's first model input", roleGrantReceiptWindow)
	probed, asked, reconnected := p.probes.Load()-probes, p.traffic.tasks.Load(), p.requireShim() != stream
	p.drain(delivery, 2)
	p.requireOneStoredRetry(delivery, released)
	p.requireGrantNeverReported()
	if probed != 0 || asked != 0 || reconnected {
		t.Fatalf("control: delivery %s reached the pane after %d runtime probes, %d task asks and shim reconnected=%t; want none", delivery, probed, asked, reconnected)
	}
	p.note("delivery %s reached the same pane after %d role reads by the daemon and no wake, probe, ask or reconnect", delivery, p.publish.roleReads.Load()-reads)
}

type roleGrantOrder int

const (
	roleGrantDelayedReply roleGrantOrder = iota
	roleGrantDuringRestart
	roleGrantBeforePublish
	roleGrantSaturatedWake
)

type roleGrantPane struct {
	liveAgentProof
	token       claim.Token
	session     string
	rpcLog      string
	nonce       string
	model       *paneStandin
	roles       *rigFront
	traffic     *roleGrantTraffic
	publish     *roleGrantPublish
	listener    *paneEnvoy
	listenerLog string
	wakes       *roleGrantWakeRelay
	probes      atomic.Int32
	overrides   overrides
}

func newRoleGrantPane(t *testing.T, order roleGrantOrder) *roleGrantPane {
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
	p := &roleGrantPane{
		liveAgentProof: liveAgentProof{liveProof: newLiveProofWith(t, natsURL, false, true), omp: omp},
		rpcLog:         filepath.Join(evidence, "pane-rpc.jsonl"),
		nonce:          "ROLE-GRANT-TASK-" + randomSuffix(t),
	}
	p.cfg.DispatchURL = board.base
	p.cfg.ProbeInterval = time.Hour
	writeProofFile(t, p.cfg.DispatchTokenFile, board.token+"\n")
	p.token, _, _ = seedMidTurnClaim(t, &p.liveProof, board.base, false)

	const profile = "role-grant"
	home := filepath.Join(work, "home")
	p.legion = buildProofLegion(t, root, work)
	installProofPlugins(t, root, work, home, profile, omp)
	p.model = newPaneStandin(t, midTurnProvider)
	model := standinModel(midTurnProvider)
	profileDir := filepath.Join(home, ".omp", "profiles", profile, "agent")
	if err := os.MkdirAll(profileDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeProofFile(t, filepath.Join(profileDir, "models.yml"), "providers:\n"+standinProviderEntry(midTurnProvider, p.model.url, true))
	writeProofFile(t, filepath.Join(profileDir, "config.yml"), "enabledModels:\n  - "+model+"\nstartup:\n  setupWizard: false\nretry:\n  enabled: false\n")
	overlay := filepath.Join(work, "model.yml")
	writeRoleOverlay(t, overlay, model)
	writeProofFile(t, p.rpcLog, "")
	paneOMP := filepath.Join(work, "omp-without-startup-skills")
	if err := os.WriteFile(paneOMP, []byte("#!/usr/bin/env bash\nexec "+shellprefix.Word(omp)+" --no-skills \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	launcher := midTurnPaneLauncher(t, paneOMP, work, p.rpcLog, filepath.Join(work, "tool-started"), filepath.Join(work, "tool-release"))
	p.rt = newLocalRuntime(t, p.cfg.StateDir, p.legion, launcher, home, profile)
	p.rt.overlays = func(claim.Token) []string { return []string{overlay} }
	logs := filepath.Dir(p.rt.paneLogs)
	switch order {
	case roleGrantDuringRestart:
		p.listener = startPaneEnvoy(t, logs, p.notices)
	case roleGrantSaturatedWake:
		p.wakes = newRoleGrantWakeRelay(t, natsURL)
		p.listener = relayedPaneEnvoy(t, logs, natsURL, p.wakes.url, p.notices)
	default:
		p.listener = sharedPaneEnvoy(t, logs, natsURL, p.notices)
	}
	p.listenerLog = filepath.Join(logs, "listener.log")
	p.roles = newRigFront(t, p.listener.listener)
	p.roles.blockRole(p.token)
	p.rt.envoyURL, p.rt.natsURLs = p.roles.url, []string{p.listener.natsURL}
	p.traffic, p.rt.daemonURL = newRoleGrantTraffic(t, p.cfg.DaemonURL, p.token)
	p.publish, p.cfg.EnvoyURL = newRoleGrantPublish(t, p.listener, p.token, p.nonce, order)
	p.overrides = p.rt.daemonOverrides(roleGrantRuntime{localRuntime: p.rt, token: p.token, probes: &p.probes})
	p.overrides.workflowTokens = &workflowTokenRecorder{}
	if order == roleGrantDuringRestart {
		socket := takeHeldSocket(t, strings.TrimPrefix(p.cfg.DaemonURL, "http://"))
		p.overrides.listen = heldSocketListen(socket, p.cfg.Port)
	}
	p.d = startDaemonLogging(t, p.cfg, p.overrides, p.log())
	p.awaitReady(p.token)
	pane := midTurnClaim(t, &p.liveAgentProof, p.token)
	p.session = pane.Session
	if pane.Session == "" || pane.SessionFile == "" || pane.Pending != nil {
		t.Fatalf("setup: ready pane has session=%q file=%q pending=%+v", pane.Session, pane.SessionFile, pane.Pending)
	}
	t.Cleanup(func() {
		body, err := os.ReadFile(pane.SessionFile)
		if err != nil {
			t.Errorf("read the pane's session transcript: %v", err)
			return
		}
		writeProofFile(t, filepath.Join(evidence, "session.jsonl"), string(body))
		p.model.mu.Lock()
		defer p.model.mu.Unlock()
		writeProofFile(t, filepath.Join(evidence, "model-inputs.jsonl"), strings.Join(p.model.turnBodies, "\n"))
	})
	if !testwait.Holds(30*time.Second, 50*time.Millisecond, func() bool { return p.roles.heldRole(p.token) }) {
		t.Fatal("setup: the pane never sent a role claim to the listener front")
	}
	p.requireHeldTraffic(1)
	if status, _ := p.roleHolder(); status != http.StatusNotFound {
		t.Fatalf("setup: the real listener answered %d for the role before grant, want 404", status)
	}
	p.requireNoTurn()
	p.note("one ready forwarded (204) for session %s, whose role claim is held before the listener", p.session)
	return p
}

func (p *roleGrantPane) requireNoHolder(refusal roleGrantRefusal) string {
	p.t.Helper()
	var noHolder listenerwire.RoleRefusal
	if refusal.reply.Code != http.StatusNotFound || json.Unmarshal(refusal.reply.Body.Bytes(), &noHolder) != nil ||
		!roleholder.IsNoHolderReason(string(noHolder.Reason)) || refusal.task.DedupeKey == "" {
		p.t.Fatalf("setup: first publish of %+v returned %d %s, want the listener's no-holder refusal", refusal.task, refusal.reply.Code, refusal.reply.Body)
	}
	delivery := p.owed().ID
	if refusal.task.DeliveryID != delivery {
		p.t.Fatalf("setup: refused publish carried delivery %s, store owes %s", refusal.task.DeliveryID, delivery)
	}
	p.note("listener refused delivery %s, key %s, reason %s; reply held", delivery, refusal.task.DedupeKey, noHolder.Reason)
	return delivery
}

type roleGrantRuntime struct {
	*localRuntime
	token  claim.Token
	probes *atomic.Int32
}

func (r roleGrantRuntime) Observe(ctx context.Context) (<-chan runtime.Observation, error) {
	in, err := r.localRuntime.Observe(ctx)
	if err != nil {
		return nil, err
	}
	out := make(chan runtime.Observation)
	go func() {
		defer close(out)
		for observation := range in {
			if observation.Locator.Claim == r.token && observation.Kind == runtime.Alive {
				continue
			}
			select {
			case out <- observation:
			case <-ctx.Done():
				return
			}
		}
	}()
	return out, nil
}

func (r roleGrantRuntime) Probe(ctx context.Context, loc runtime.Locator) (runtime.Observation, error) {
	if loc.Claim == r.token && r.probes != nil {
		r.probes.Add(1)
	}
	return r.localRuntime.Probe(ctx, loc)
}

func (p *roleGrantPane) requireShim() runtime.Conn {
	p.t.Helper()
	conn, ok := p.rt.conns.Conn(p.token)
	if !ok {
		p.t.Fatalf("setup: the pane's shim for %s is disconnected", p.token)
	}
	return conn
}

func (p *roleGrantPane) deliver() {
	p.t.Helper()
	path := "/legion/v1/operator/claims/" + string(p.token) + "/deliver"
	if status, body := p.d.request(http.MethodPost, path, api.DeliverRequest{Task: p.nonce}, true); status != http.StatusOK {
		p.t.Fatalf("setup: operator deliver returned %d %s", status, body)
	}
}

func (p *roleGrantPane) owed() supervise.Delivery {
	p.t.Helper()
	c := midTurnClaim(p.t, &p.liveAgentProof, p.token)
	if c.Session != p.session || c.Pending == nil || c.Pending.Task != p.nonce || c.Pending.ID == "" {
		p.t.Fatalf("setup: session %s should still owe task %s, claim session=%s pending=%+v", p.session, p.nonce, c.Session, c.Pending)
	}
	return *c.Pending
}

func (p *roleGrantPane) roleHolder() (int, listenerwire.RoleHolder) {
	p.t.Helper()
	ctx, cancel := context.WithTimeout(p.t.Context(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.listener.listener+"/v1/roles/"+url.PathEscape(string(p.token)), nil)
	if err != nil {
		p.t.Fatal(err)
	}
	resp, err := p.listener.client.Do(req)
	if err != nil {
		p.t.Fatalf("setup: read the listener's holder: %v", err)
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

func (p *roleGrantPane) awaitGrant() listenerwire.RoleHolder {
	p.t.Helper()
	var status int
	var holder listenerwire.RoleHolder
	if !testwait.Holds(5*time.Second, 50*time.Millisecond, func() bool {
		status, holder = p.roleHolder()
		return status == http.StatusOK && holder.Holder == p.session && holder.HolderState == "live" && holder.HolderEpoch != 0
	}) {
		p.t.Fatalf("setup: listener has no live grant to %s: status=%d holder=%+v", p.session, status, holder)
	}
	p.note("listener granted %s to %s at holder epoch %d, claim revision %d", p.token, holder.Holder, holder.HolderEpoch, holder.ClaimRevision)
	return holder
}

func (p *roleGrantPane) awaitHeldReady() {
	p.t.Helper()
	ready := testwait.Receive(p.t, "setup: the same pane's second ready held before the daemon", p.traffic.heldReady)
	if ready != p.session {
		p.t.Fatalf("setup: second ready names %s, want session %s", ready, p.session)
	}
	p.requireHeldTraffic(1)
}

func (p *roleGrantPane) releaseReady() {
	p.t.Helper()
	close(p.traffic.releaseReady)
	if status := testwait.Receive(p.t, "setup: upstream answer to the released second ready", p.traffic.secondStatus); status != http.StatusNoContent {
		p.t.Fatalf("setup: released ready returned %d, want 204", status)
	}
}

func (p *roleGrantPane) requireHeldTraffic(wantForwarded int32) {
	p.t.Helper()
	f := p.traffic
	first, forwarded := f.firstStatus.Load(), f.forwarded.Load()
	p.note("pane HTTP requests: ready seen=%d forwarded=%d, task asks held=%d", f.ready.Load(), forwarded, f.tasks.Load())
	if forwarded != wantForwarded || first != http.StatusNoContent {
		p.t.Fatalf("setup: ready forwarded=%d, first status=%d, want %d and 204", forwarded, first, wantForwarded)
	}
}

func (p *roleGrantPane) requireNoTurn() {
	p.t.Helper()
	if frames := readMidTurnFrames(p.t, p.rpcLog); p.model.turns() != 0 || midTurnFrameIndex(frames, midTurnRunBoundary) >= 0 {
		p.t.Fatal("setup: the pane started a turn before the task receipt")
	}
}

type roleGrantReceipts struct {
	cards  int
	joined int
	starts int
	event  string
	line   int
	end    bool
}

func (p *roleGrantPane) receipts(delivery string) roleGrantReceipts {
	p.t.Helper()
	stored := make(map[string]bool)
	for _, attempt := range p.listener.tasksTo(p.token) {
		if attempt.DeliveryID == delivery && attempt.Status == http.StatusOK && attempt.Holder == p.session && attempt.EventID != "" {
			stored[attempt.EventID] = true
		}
	}
	trace, err := os.ReadFile(p.rpcLog)
	if err != nil {
		p.t.Fatal(err)
	}
	var seen roleGrantReceipts
	for line := 1; ; line++ {
		raw, rest, complete := bytes.Cut(trace, []byte{'\n'})
		if !complete {
			return seen
		}
		trace = rest
		var kind struct{ Type string }
		if err := json.Unmarshal(raw, &kind); err != nil {
			p.t.Fatalf("decode pane RPC line %d: %v", line, err)
		}
		switch kind.Type {
		case "agent_start", "agent_end", "message_end":
		default:
			continue
		}
		var frame struct {
			midTurnFrame
			Message struct {
				Role       string          `json:"role"`
				CustomType string          `json:"customType"`
				Content    json.RawMessage `json:"content"`
				Details    struct {
					EventID string `json:"event_id"`
				} `json:"details"`
			} `json:"message"`
		}
		if err := json.Unmarshal(raw, &frame); err != nil {
			p.t.Fatalf("decode pane RPC line %d: %v", line, err)
		}
		if frame.Type == "agent_start" {
			seen.starts++
		}
		if seen.cards > 0 && frame.Type == "agent_end" && (frame.IsTerminal == nil || *frame.IsTerminal) {
			seen.end = true
		}
		if frame.Type != "message_end" || frame.Message.Role != "custom" || frame.Message.CustomType != "envoy-message" {
			continue
		}
		event := frame.Message.Details.EventID
		text, _ := contentText(frame.Message.Content)
		marked := strings.Contains(text, p.nonce)
		if stored[event] || marked {
			seen.cards++
			if stored[event] && marked && strings.Contains(text, event) {
				seen.joined++
				seen.event, seen.line = event, line
			}
		}
	}
}

func (p *roleGrantPane) awaitReceipt(delivery, description string, window time.Duration) {
	p.t.Helper()
	if !testwait.Holds(window, 50*time.Millisecond, func() bool {
		return p.receipts(delivery).joined > 0 && p.model.turnsHolding(p.nonce) > 0
	}) {
		p.t.Fatalf("%s: delivery %s, pane receipt %+v, model inputs %d carrying the task out of %d",
			description, delivery, p.receipts(delivery), p.model.turnsHolding(p.nonce), p.model.turns())
	}
	p.requireOneReceipt(delivery)
}

func (p *roleGrantPane) requireOneReceipt(delivery string) {
	p.t.Helper()
	seen := p.receipts(delivery)
	p.model.mu.Lock()
	total := len(p.model.turnBodies)
	firstMatches := total > 0 && seen.event != "" &&
		requestCarriesPrompt(p.model.turnBodies[0], p.nonce) && requestCarriesPrompt(p.model.turnBodies[0], seen.event)
	p.model.mu.Unlock()
	if seen.cards != 1 || seen.joined != 1 || seen.starts != 1 || !firstMatches || total != 1 || len(p.rt.LaunchesOf(p.token)) != 1 {
		p.t.Fatalf("delivery %s in session %s: pane receipt %+v, model inputs=%d first matches=%t, launches=%d; want one of each",
			delivery, p.session, seen, total, firstMatches, len(p.rt.LaunchesOf(p.token)))
	}
	p.note("delivery %s joined to listener event %s, pane RPC line %d and the pane's first model input", delivery, seen.event, seen.line)
}

func (p *roleGrantPane) drain(delivery string, forwarded int32) {
	p.t.Helper()
	if !testwait.Holds(30*time.Second, 50*time.Millisecond, func() bool {
		if !p.receipts(delivery).end {
			return false
		}
		c := midTurnClaim(p.t, &p.liveAgentProof, p.token)
		return c.Session == p.session && c.Pending == nil && (c.State == supervise.StateIdle || c.State == supervise.StateReady)
	}) {
		p.t.Fatalf("drain: session %s did not finish and retire delivery %s", p.session, delivery)
	}
	if testwait.Holds(liveSettle, 50*time.Millisecond, func() bool {
		return p.receipts(delivery).cards > 1 || p.model.turns() > 1
	}) {
		p.t.Fatalf("drain: a second receipt or turn appeared for %s", delivery)
	}
	p.requireOneReceipt(delivery)
	p.requireHeldTraffic(forwarded)
}

type roleGrantTraffic struct {
	ready, forwarded, firstStatus, tasks atomic.Int32
	heldReady                            chan string
	releaseReady                         chan struct{}
	secondStatus                         chan int
}

func newRoleGrantTraffic(t *testing.T, target string, token claim.Token) (*roleGrantTraffic, string) {
	t.Helper()
	upstream, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	f := &roleGrantTraffic{heldReady: make(chan string, 1), releaseReady: make(chan struct{}), secondStatus: make(chan int, 1)}
	done := make(chan struct{})
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost || (req.URL.Path != "/legion/v1/claims/ready" && req.URL.Path != "/legion/v1/claims/task") {
			proxy.ServeHTTP(w, req)
			return
		}
		body, err := io.ReadAll(req.Body)
		_ = req.Body.Close()
		var call rigCallBody
		if err != nil || json.Unmarshal(body, &call) != nil {
			http.Error(w, "read the pane claim request", http.StatusBadRequest)
			return
		}
		req.Body = io.NopCloser(bytes.NewReader(body))
		if call.ClaimToken != string(token) {
			proxy.ServeHTTP(w, req)
			return
		}
		if req.URL.Path == "/legion/v1/claims/task" {
			f.tasks.Add(1)
			select {
			case <-done:
			case <-req.Context().Done():
			}
			return
		}
		n := f.ready.Add(1)
		if n == 2 {
			f.heldReady <- call.SessionID
			select {
			case <-f.releaseReady:
			case <-done:
				return
			}
		} else if n > 2 {
			select {
			case <-done:
			case <-req.Context().Done():
			}
			return
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(req.Context()), 30*time.Second)
		defer cancel()
		answer := httptest.NewRecorder()
		f.forwarded.Add(1)
		proxy.ServeHTTP(answer, req.WithContext(ctx))
		if n == 1 {
			f.firstStatus.Store(int32(answer.Code))
		} else {
			f.secondStatus <- answer.Code
		}
		writeRoleGrantResponse(w, answer)
	}))
	t.Cleanup(func() {
		close(done)
		front.Close()
	})
	return f, front.URL
}

type roleGrantRefusal struct {
	task    rigTask
	reply   *httptest.ResponseRecorder
	started time.Time
}

type roleGrantParkedPublish struct {
	rigTask
	started time.Time
}

type roleGrantPublish struct {
	refused             chan roleGrantRefusal
	parked              chan roleGrantParkedPublish
	release             chan struct{}
	restarting          atomic.Bool
	bootHolder          atomic.Pointer[listenerwire.RoleHolder]
	publishedBeforeRead atomic.Bool
	roleReads           atomic.Int32
}

func newRoleGrantPublish(t *testing.T, listener *paneEnvoy, token claim.Token, nonce string, order roleGrantOrder) (*roleGrantPublish, string) {
	t.Helper()
	p := &roleGrantPublish{refused: make(chan roleGrantRefusal, 1), parked: make(chan roleGrantParkedPublish, 1), release: make(chan struct{})}
	var intercepted atomic.Bool
	upstream, err := url.Parse(listener.listener)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet && req.URL.Path == "/v1/roles/"+string(token) {
			p.roleReads.Add(1)
		}
		if p.restarting.Load() && req.Method == http.MethodGet && req.URL.Path == "/v1/roles/"+string(token) {
			answer := httptest.NewRecorder()
			proxy.ServeHTTP(answer, req)
			var holder listenerwire.RoleHolder
			if answer.Code == http.StatusOK && json.Unmarshal(answer.Body.Bytes(), &holder) == nil && holder.HolderState == "live" {
				p.bootHolder.CompareAndSwap(nil, &holder)
			}
			writeRoleGrantResponse(w, answer)
			return
		}
		if req.Method != http.MethodPost || req.URL.Path != "/v1/messages/publish" {
			proxy.ServeHTTP(w, req)
			return
		}
		body, err := io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err != nil {
			http.Error(w, "read the publish request", http.StatusBadRequest)
			return
		}
		req.Body = io.NopCloser(bytes.NewReader(body))
		var publish listenerPublish
		_ = json.Unmarshal(body, &publish)
		task, ok := taskOf(publish.Topic, publish.Message, []byte(publish.Payload), publish.DedupeKey)
		if !ok || task.Claim != token || !strings.Contains(task.Message, nonce) {
			listener.ServeHTTP(w, req)
			return
		}
		if p.restarting.Load() && p.bootHolder.Load() == nil {
			p.publishedBeforeRead.Store(true)
		}
		if !intercepted.CompareAndSwap(false, true) {
			listener.ServeHTTP(w, req)
			return
		}
		if order == roleGrantBeforePublish {
			p.parked <- roleGrantParkedPublish{rigTask: task, started: time.Now()}
			select {
			case <-p.release:
				listener.ServeHTTP(w, req)
			case <-req.Context().Done():
			}
			return
		}
		started := time.Now()
		answer := httptest.NewRecorder()
		listener.ServeHTTP(answer, req)
		p.refused <- roleGrantRefusal{task: task, reply: answer, started: started}
		select {
		case <-p.release:
			writeRoleGrantResponse(w, answer)
		case <-req.Context().Done():
			return
		}
	}))
	t.Cleanup(front.Close)
	return p, front.URL
}

func writeRoleGrantResponse(w http.ResponseWriter, answer *httptest.ResponseRecorder) {
	for key, values := range answer.Header() {
		w.Header()[key] = values
	}
	w.WriteHeader(answer.Code)
	_, _ = w.Write(answer.Body.Bytes())
}

const (
	roleGrantWakeDropLine      = "legion wake report dropped: too many are already retrying"
	roleGrantWakeFillerBound   = 256
	roleGrantRoleTopicPrefix   = "notifications.role."
	roleGrantSharedWakeSubject = "notifications.legion.wake"
	roleGrantProjectWakePrefix = "notifications.legion."
	roleGrantProjectWakeSuffix = ".wake"
)

func (p *roleGrantPane) fillWakeReporter() {
	p.t.Helper()
	p.wakes.arm()
	prefix := "wake-filler-" + randomSuffix(p.t) + "-"
	status, answer := 0, ""
	for n := 1; n <= roleGrantWakeFillerBound; n++ {
		role := prefix + strconv.Itoa(n)
		status, answer = p.publishWakeFiller(role)
		if len(p.wakeDrops(intake.ListenerWakeRole, role)) == 0 {
			continue
		}
		held := 0
		if !testwait.Holds(10*time.Second, 50*time.Millisecond, func() bool {
			held = p.wakes.fillersHeld(prefix)
			return held == n-1
		}) {
			p.t.Fatalf("setup: the listener's wake reporter dropped filler %d as full, but the relay holds the wake publishes of %d fillers; want the %d before it",
				n, held, n-1)
		}
		p.note("the listener's wake reporter dropped filler %d as full; the %d fillers before it hold its slots, each retrying a wake publish the relay keeps from the bus", n, n-1)
		return
	}
	p.t.Fatalf("setup: %d holderless role publishes raised no %q line; the relay holds the wake publishes of %d fillers; the last publish answered %d %s",
		roleGrantWakeFillerBound, roleGrantWakeDropLine, p.wakes.fillersHeld(prefix), status, answer)
}

func (p *roleGrantPane) publishWakeFiller(role string) (int, string) {
	p.t.Helper()
	body, err := json.Marshal(map[string]string{"topic": roleGrantRoleTopicPrefix + role, "message": "a message for a role no session holds"})
	if err != nil {
		p.t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(p.t.Context(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.listener.listener+"/v1/messages/publish", bytes.NewReader(body))
	if err != nil {
		p.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.listener.client.Do(req)
	if err != nil {
		p.t.Fatalf("setup: publish to the holderless role %s: %v", role, err)
	}
	defer resp.Body.Close()
	answer, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(answer)
}

type roleGrantWakeDrop struct {
	Msg     string `json:"msg"`
	Kind    string `json:"kind"`
	Role    string `json:"role"`
	Session string `json:"session"`
	Key     string `json:"dedupe_key"`
}

func (p *roleGrantPane) wakeDrops(kind, role string) []roleGrantWakeDrop {
	p.t.Helper()
	logged, err := os.ReadFile(p.listenerLog)
	if err != nil {
		p.t.Fatalf("setup: read the listener's log: %v", err)
	}
	var drops []roleGrantWakeDrop
	for line := range bytes.SplitSeq(logged, []byte{'\n'}) {
		var drop roleGrantWakeDrop
		if json.Unmarshal(line, &drop) == nil && drop.Msg == roleGrantWakeDropLine && drop.Kind == kind && drop.Role == role {
			drops = append(drops, drop)
		}
	}
	return drops
}

func (p *roleGrantPane) requireGrantWakeDropped(granted listenerwire.RoleHolder) {
	p.t.Helper()
	var drops []roleGrantWakeDrop
	if !testwait.Holds(5*time.Second, 50*time.Millisecond, func() bool {
		drops = p.wakeDrops(intake.ListenerWakeRoleGrant, string(p.token))
		return len(drops) != 0
	}) {
		p.t.Fatalf("setup: the listener granted %s to %s at epoch %d and logged no drop of the grant's wake; the relay holds %d grant wake publishes for it",
			p.token, granted.Holder, granted.HolderEpoch, len(p.wakes.held(intake.ListenerWakeRoleGrant, string(p.token))))
	}
	for _, drop := range drops {
		if drop.Session != p.session {
			p.t.Fatalf("setup: the dropped grant wake names session %s, want %s: %+v", drop.Session, p.session, drop)
		}
	}
	p.requireGrantNeverReported()
	p.note("the listener's full wake reporter dropped grant wake %s for session %s at epoch %d", drops[0].Key, p.session, granted.HolderEpoch)
}

func (p *roleGrantPane) requireGrantNeverReported() {
	p.t.Helper()
	if held := p.wakes.held(intake.ListenerWakeRoleGrant, string(p.token)); len(held) != 0 {
		p.t.Fatalf("setup: a wake report took the grant of %s into a slot and tried the bus with it: %+v", p.token, held)
	}
}

func (p *roleGrantPane) requireReadyAnsweredBeforeRefusal(delivery string) {
	p.t.Helper()
	owed, attempts := p.owed(), p.listener.tasksTo(p.token)
	if owed.ID != delivery || owed.SendFailures != 0 || !owed.ConfirmedAt.IsZero() || len(attempts) != 1 {
		p.t.Fatalf("setup: after the daemon answered the second ready, delivery %s is %+v with publishes %+v; want the first publish's reply still held and no other publish",
			delivery, owed, attempts)
	}
	p.note("the daemon answered the second ready while the first publish's no-holder reply was held")
}

func (p *roleGrantPane) requireOneStoredRetry(delivery string, released time.Time) {
	p.t.Helper()
	attempts := p.listener.tasksTo(p.token)
	if len(attempts) != 2 || attempts[0].Status != http.StatusNotFound || attempts[1].DeliveryID != delivery || attempts[1].Status != http.StatusOK ||
		attempts[1].Holder != p.session || attempts[1].EventID == "" || !attempts[1].At.After(released) {
		p.t.Fatalf("control: publishes of delivery %s: %+v; want the refused first publish, then one stored retry to session %s begun after the reply was released at %s",
			delivery, attempts, p.session, released.UTC())
	}
	p.note("one stored retry of %s began %s after the release as event %s", delivery, attempts[1].At.Sub(released).Round(time.Millisecond), attempts[1].EventID)
}

func relayedPaneEnvoy(t *testing.T, logs, natsURL, relayed string, notices *noticeListener) *paneEnvoy {
	t.Helper()
	e := paneEnvoyOn(t, startSessionsListener(t, logs, relayed), natsURL, notices)
	target, err := url.Parse(e.listener)
	if err != nil {
		t.Fatalf("read the listener's URL %q: %v", e.listener, err)
	}
	e.panes = httputil.NewSingleHostReverseProxy(target)
	return e
}

type roleGrantWakeReport struct {
	Kind    string `json:"kind"`
	Role    string `json:"role"`
	Session string `json:"session"`
}

type roleGrantWakeRelay struct {
	url      string
	upstream string
	armed    atomic.Bool

	mu    sync.Mutex
	wakes []roleGrantWakeReport
	conns []net.Conn
}

func newRoleGrantWakeRelay(t *testing.T, natsURL string) *roleGrantWakeRelay {
	t.Helper()
	first, _, _ := strings.Cut(natsURL, ",")
	server, err := url.Parse(strings.TrimSpace(first))
	if err != nil || server.Host == "" {
		t.Fatalf("setup: read the NATS address %q for the wake relay: %v", natsURL, err)
	}
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("setup: listen for the wake relay: %v", err)
	}
	relayed := *server
	relayed.Host = listener.Addr().String()
	r := &roleGrantWakeRelay{url: relayed.String(), upstream: server.Host}
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			go r.relay(client)
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		r.mu.Lock()
		defer r.mu.Unlock()
		for _, conn := range r.conns {
			_ = conn.Close()
		}
	})
	return r
}

func (r *roleGrantWakeRelay) arm() { r.armed.Store(true) }

func (r *roleGrantWakeRelay) relay(client net.Conn) {
	defer client.Close()
	server, err := net.Dial("tcp", r.upstream)
	if err != nil {
		return
	}
	defer server.Close()
	r.mu.Lock()
	r.conns = append(r.conns, client, server)
	r.mu.Unlock()
	go func() {
		_, _ = io.Copy(client, server)
		_ = client.Close()
	}()
	frames := bufio.NewReader(client)
	for {
		line, err := frames.ReadBytes('\n')
		if err != nil {
			return
		}
		fields := strings.Fields(string(line))
		var payload []byte
		if len(fields) >= 3 && (strings.EqualFold(fields[0], "PUB") || strings.EqualFold(fields[0], "HPUB")) {
			size, err := strconv.Atoi(fields[len(fields)-1])
			if err != nil || size < 0 {
				return
			}
			payload = make([]byte, size+len("\r\n"))
			if _, err := io.ReadFull(frames, payload); err != nil {
				return
			}
			if r.armed.Load() && isRoleGrantWakeSubject(fields[1]) {
				r.hold(fields, payload[:size])
				continue
			}
		}
		if _, err := server.Write(append(line, payload...)); err != nil {
			return
		}
	}
}

func (r *roleGrantWakeRelay) hold(fields []string, data []byte) {
	if strings.EqualFold(fields[0], "HPUB") {
		if headers, err := strconv.Atoi(fields[len(fields)-2]); err == nil && headers >= 0 && headers <= len(data) {
			data = data[headers:]
		}
	}
	var envelope struct {
		Payload string `json:"payload"`
	}
	var wake roleGrantWakeReport
	if json.Unmarshal(data, &envelope) == nil {
		_ = json.Unmarshal([]byte(envelope.Payload), &wake)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.wakes = append(r.wakes, wake)
}

func (r *roleGrantWakeRelay) held(kind, role string) []roleGrantWakeReport {
	r.mu.Lock()
	defer r.mu.Unlock()
	var held []roleGrantWakeReport
	for _, wake := range r.wakes {
		if wake.Kind == kind && wake.Role == role {
			held = append(held, wake)
		}
	}
	return held
}

func (r *roleGrantWakeRelay) fillersHeld(prefix string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	fillers := map[string]bool{}
	for _, wake := range r.wakes {
		if wake.Kind == intake.ListenerWakeRole && strings.HasPrefix(wake.Role, prefix) {
			fillers[wake.Role] = true
		}
	}
	return len(fillers)
}

func isRoleGrantWakeSubject(subject string) bool {
	if subject == roleGrantSharedWakeSubject {
		return true
	}
	rest, legion := strings.CutPrefix(subject, roleGrantProjectWakePrefix)
	token, wake := strings.CutSuffix(rest, roleGrantProjectWakeSuffix)
	return legion && wake && token != "" && !strings.Contains(token, ".")
}
