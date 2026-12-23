package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The idle rig uses real NATS and the Envoy listener. An architect escalates while a controller
// is away or not reading. The daemon publishes to the controller's role topic, and the same
// session or its successor receives the escalation exactly once. Publishing to the old project
// controller topic would miss the session's replay after taking the role.

// idleRigControllerListenerEnv is the listener's session windows for the controller cases: a
// session is live for ten seconds after its last registration and gone two seconds after that,
// and both reapers run every second, so a session that stops registering has its role claim freed
// about 13 s later. The rig's implementer is the issue's pod, which registers again every
// idleRigRegistrationRefresh (ExitsAsReleasedInProduction), inside the live window, so only the
// controller stand-in goes away. The cases wait for that claim to be freed, so the horizon sits
// just past the live window.
var idleRigControllerListenerEnv = []string{
	"ENVOY_SESSION_LIVE_WINDOW=10s",
	"ENVOY_SESSION_GONE_HORIZON=12s",
	"ENVOY_ROLE_CLAIM_REAP_INTERVAL=1s",
	"ENVOY_SESSION_REAP_INTERVAL=1s",
}

const (
	// idleRigControllerHeartbeat is how often the controller stand-in registers again while it
	// beats, five times inside the shortened live window, as pi-envoy's 90 s heartbeat is inside
	// the five-minute one.
	idleRigControllerHeartbeat = 2 * time.Second
	// idleRigControllerNoticeWait bounds a controller notice reaching the controller once its
	// session holds the role: the outbox's sweep finds a row the rig's own engine wrote within
	// outboxLease (30 s), and a row that has waited retries at most 64 s later (fault.Backoff),
	// so three minutes is twice the longest wait the daemon's own clock gives it.
	idleRigControllerNoticeWait = 3 * time.Minute
	// idleRigControllerSettle is how long the count is read again after the first copy arrived:
	// a second copy of one notice is a kept-lane or takeover copy, which the listener hands over
	// within seconds of the claim.
	idleRigControllerSettle = 20 * time.Second
)

// idleRigHeld is the name the controller cases give the rig's one issue.
const idleRigHeld = "issue escalated to the controller"

// R2 (a): the controller session registers, claims the role and registers its topics, then stops
// its heartbeats until its claim is freed. An architect escalates, then the session registers
// its agent subject alone, reads its backlog and claims the role.
func TestIdleRigAControllerAwayUntilItsClaimIsFreedIsGivenTheHoldOnceItClaimsItsRole(t *testing.T) {
	t.Parallel()
	rig := newIdleRigControllerRig(t)
	issue := rig.issue(idleRigHeld)
	controller := rig.startController("ses-idle-rig-controller-a", true)
	controller.registerWithDaemon()
	controller.holdRole()

	controller.silence()
	rig.awaitControllerRoleFree()
	rig.escalateIssue(issue)
	rig.awaitControllerNoticeTried(issue)

	controller.beat(nil)
	after := "sent to the controller after the escalation"
	status, body := rig.listener.send(map[string]any{
		"target_session": controller.session, "message": after,
		"source": "agent", "source_session": idleRigSender, "idempotency_key": "controller-after-hold",
	})
	if status/100 != 2 {
		t.Fatalf("send the controller a message after the hold = %d %s, want it stored", status, body)
	}
	idleRigEventually(t, "the controller reading its backlog to the message sent after the hold", func() bool {
		return controller.given(after) == 1
	})
	controller.holdRole()

	controller.awaitGivenOnce("architect-escalation on " + issue.key)
}

// R2 (b): the session registers but reads no frame. The publish is answered 200. The session
// ends and returns with the same id, registers its agent subject alone and claims the role.
func TestIdleRigAControllerThatReadsNoFrameAndEndsIsGivenTheHoldOnceWhenItComesBack(t *testing.T) {
	t.Parallel()
	rig := newIdleRigControllerRig(t)
	issue := rig.issue(idleRigHeld)
	controller := rig.startController("ses-idle-rig-controller-b", false)
	controller.registerWithDaemon()
	controller.holdRole()

	rig.escalateIssue(issue)
	idleRigEventually(t, "the daemon's escalation publish answered 200 while the controller reads no frame", func() bool {
		return rig.controllerEscalationPublished(issue)
	})
	controller.end()
	rig.awaitControllerRoleFree()

	controller = rig.startController(controller.session, true)
	controller.beat(nil)
	controller.holdRole()

	controller.awaitGivenOnce("architect-escalation on " + issue.key)
}

// R2 (c): as (a), but the session that claims the role after the old one's claim was freed, with
// nothing stored for it, is a controller under a new session id. It is given the notice exactly
// once.
func TestIdleRigANewControllerSessionIsGivenTheHoldItsPredecessorWasAwayFor(t *testing.T) {
	t.Parallel()
	rig := newIdleRigControllerRig(t)
	issue := rig.issue(idleRigHeld)
	old := rig.startController("ses-idle-rig-controller-c-old", true)
	old.registerWithDaemon()
	old.holdRole()

	old.silence()
	rig.awaitControllerRoleFree()
	rig.escalateIssue(issue)
	rig.awaitControllerNoticeTried(issue)
	old.end()

	successor := rig.startController("ses-idle-rig-controller-c-new", true)
	successor.registerWithDaemon()
	successor.beat(nil)
	successor.holdRole()

	summary := "architect-escalation on " + issue.key
	successor.awaitGivenOnce(summary)
	if n := old.given(summary); n != 0 {
		t.Fatalf("the controller session that went away was given the escalation %d times, want none", n)
	}
}

// newIdleRigControllerRig is the idle rig with the controller cases' listener windows and one
// issue, whose implementer registers again inside the shortened live window, as it does in
// production, so its pod stays live while the controller goes away. Each case starts the issue's
// architect beside the implementer in the implementer's live pod to escalate (escalateIssue). The
// pod's start gate holds that second start until the implementer's session load settles, a timer
// stillClock never fires, so the rig runs on the real clock, as the checker-wait rigs do.
func newIdleRigControllerRig(t *testing.T) *idleWakeRig {
	t.Helper()
	return newIdleWakeRigWith(t, idleRigOptions{ListenerEnv: idleRigControllerListenerEnv, Clock: supervise.RealClock{}}, map[string]idleRigPlan{
		idleRigHeld: {TakeTurn: true, ExitsAsReleasedInProduction: true},
	}, idleRigHeld)
}

// controllerRole is the project's controller role token, the role a controller session claims.
func (r *idleWakeRig) controllerRole() string { return string(claim.ControllerToken(r.project)) }

// controllerNoticeTopic is the project's controller topic (legionControllerNoticeSubject,
// packages/contracts/src/subject.ts), which pi-legion's controller registers once it holds its
// role and keeps registering for as long as it holds it.
func (r *idleWakeRig) controllerNoticeTopic() string {
	return "notifications.legion." + r.project + ".controller"
}

// escalateIssue queues the notice through the owning architect's grant and the daemon's API. The
// architect registers again inside the shortened live window, as the implementer does, so the
// controller stand-in stays the one session that goes away.
func (r *idleWakeRig) escalateIssue(issue idleRigIssue) {
	r.t.Helper()
	r.agents.setPlan(issue.key, string(claim.RoleArchitect), idleRigPlan{ExitsAsReleasedInProduction: true})
	architect := r.startArchitect(issue)
	seen := r.agents.role(architect.key, string(architect.role))
	status, body := r.api.request(http.MethodPost, "/legion/v1/grants",
		api.GrantRequest{SessionID: seen.Session, Secret: seen.Secret, Tree: issue.tree, Issue: issue.key}, false)
	if status != http.StatusOK {
		r.t.Fatalf("mint the architect's grant for %s = %d, want 200", issue.key, status)
	}
	var grant api.GrantResponse
	if err := json.Unmarshal(body, &grant); err != nil || grant.GrantID == "" {
		r.t.Fatalf("decode the architect's grant for %s: %v", issue.key, err)
	}
	status, body = r.api.request(http.MethodPost, "/legion/v1/escalations", api.EscalateRequest{
		GrantID: grant.GrantID, RequestID: "0b6f3c1e-4a2d-4f8b-9c7e-1d2a3b4c5d6e",
		Reason: "the architect asks the controller to inspect the implementer's failed launches",
	}, false)
	if status != http.StatusOK {
		r.t.Fatalf("escalate %s = %d %s, want 200", issue.key, status, body)
	}
	var current string
	if err := r.pool.QueryRow(r.t.Context(), "select phase from issues where key = $1", issue.key).Scan(&current); err != nil || current != string(phase.Implementing) {
		r.t.Fatalf("%s after escalation is in %q (%v), want it still implementing", issue.key, current, err)
	}
}

// controllerEscalationPublished checks the exact notice's retained payload and confirms that its
// outbox row ended. An empty outbox by itself cannot show the notice was ever published.
func (r *idleWakeRig) controllerEscalationPublished(issue idleRigIssue) bool {
	r.t.Helper()
	var published bool
	err := r.pool.QueryRow(r.t.Context(), `select exists (
	    select 1 from published_controller_notices n
	    where n.project = $1 and n.issue = $2 and n.payload->>'kind' = $3
	      and not exists (select 1 from outbox o where o.id = n.id))`,
		r.cfg.Project, issue.key, string(record.ArchitectEscalationNotice)).Scan(&published)
	if err != nil {
		r.t.Fatalf("read the published escalation for %s: %v", issue.key, err)
	}
	return published
}

// awaitControllerNoticeTried waits until the daemon's outbox has run the issue's controller
// escalation at least once while the controller has no live holder. The row must still be
// queued; a controller that came back first could be given the notice without any outage.
func (r *idleWakeRig) awaitControllerNoticeTried(issue idleRigIssue) {
	r.t.Helper()
	var rows, attempts int
	idleRigEventually(r.t, "the daemon's first attempt of the controller escalation", func() bool {
		if err := r.pool.QueryRow(r.t.Context(), `select count(*), coalesce(max(attempts), 0)
		    from outbox where issue = $1 and kind = $2 and payload->>'kind' = $3`,
			issue.key, string(record.OutboxKindControllerNotice), string(record.ArchitectEscalationNotice)).Scan(&rows, &attempts); err != nil {
			r.t.Fatalf("read the controller notice rows of %s: %v", issue.key, err)
		}
		return rows == 1 && attempts >= 1
	})
	r.t.Logf("the daemon tried the controller escalation: %d rows left, %d attempts", rows, attempts)
}

// awaitControllerRoleFree waits until the listener names no holder of the controller role: the
// role claim reaper freed the claim of a session the listener no longer hears from.
func (r *idleWakeRig) awaitControllerRoleFree() {
	r.t.Helper()
	lookup := notify.New(r.listener.url, "")
	var last string
	idleRigEventually(r.t, "the listener freeing the controller role's claim", func() bool {
		holder, state, err := lookup.RoleHolder(context.Background(), r.controllerRole())
		last = fmt.Sprintf("holder %q, state %q, error %v", holder, state, err)
		return err == nil && holder == ""
	})
	r.t.Logf("the controller role is free (%s)", last)
}

// idleRigController is the controller stand-in: a session that does at the listener what
// pi-legion's controller does under `legion controller start` (packages/pi-legion's
// controller-session.ts) and records what its own consumer relays to it. It registers with the
// daemon on the capability the operator's start mints, registers with the listener on its own
// consumer, claims the controller role, and then registers again with the controller topic, as the
// plugin claims the role first and follows the topic after it. Its heartbeats are pi-envoy's
// registrations, sent again every idleRigControllerHeartbeat while it beats.
//
// It reads its relay frames as the role processes of the rig do (idleRigRoleProcess.relayed):
// each stored message once by its stream sequence. What it was given is counted by event id, as
// pi-envoy's delivery dedupe counts what it shows (extensions/envoy.ts): a kept-lane or takeover
// copy of a message keeps the event id of the message it copies.
type idleRigController struct {
	t       *testing.T
	rig     *idleWakeRig
	session string
	client  *http.Client
	bus     *nats.Conn
	// epoch is this process's one NATS connection, as a plugin's registration names it.
	epoch string
	// reads is whether the session answers its relay frames; one that answers none is a session
	// that registers and takes no frame, whose consumer keeps every message unacknowledged.
	reads bool

	mu       sync.Mutex
	recorded map[uint64]bool
	frames   []idleRigEnvelope
	stop     chan struct{}
	beating  sync.WaitGroup
}

// startController starts a controller process of session: its own NATS connection, taken on the
// session's relay subject before anything registers, as openDelivery takes it for a role process.
func (r *idleWakeRig) startController(session string, reads bool) *idleRigController {
	r.t.Helper()
	c := &idleRigController{t: r.t, rig: r, session: session, reads: reads, recorded: map[uint64]bool{},
		client: &http.Client{Timeout: 10 * time.Second}, epoch: fmt.Sprintf("idle-rig-controller-%s-%d", session, time.Now().UnixNano())}
	bus, err := nats.Connect(r.natsURL, nats.Name("idle-rig-controller-"+session), nats.MaxReconnects(-1))
	if err != nil {
		r.t.Fatalf("connect the controller %s to NATS: %v", session, err)
	}
	c.bus = bus
	if _, err := bus.Subscribe(idleRigDeliverSubjectPrefix+session, c.relayed); err != nil {
		r.t.Fatalf("subscribe the controller %s to its relay subject: %v", session, err)
	}
	if err := bus.Flush(); err != nil {
		r.t.Fatalf("flush the controller %s's subscription: %v", session, err)
	}
	r.t.Cleanup(c.end)
	return c
}

// registerWithDaemon is `legion controller start` and the plugin's registration: the operator's
// mint of a controller capability, then the session's registration on the claim route with that
// capability, which records the session as the project's registered controller.
func (c *idleRigController) registerWithDaemon() {
	c.t.Helper()
	status, body := c.rig.api.request(http.MethodPost, "/legion/v1/controller/secret",
		api.ControllerSecretRequest{PluginContract: api.DaemonAPIVersion()}, true)
	if status != http.StatusOK {
		c.t.Fatalf("mint the controller's capability = %d %s", status, body)
	}
	var minted api.ControllerSecretResponse
	if err := json.Unmarshal(body, &minted); err != nil || minted.Secret == "" {
		c.t.Fatalf("decode the controller's capability %s: %v", body, err)
	}
	status, body = c.rig.api.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: minted.Secret, SessionID: c.session, OmpSessionFile: "/sessions/" + c.session + ".jsonl",
		AgentID: "idle-rig-controller", PluginContract: api.DaemonAPIVersion(),
	}, false)
	if status != http.StatusOK {
		c.t.Fatalf("register %s as the controller = %d %s", c.session, status, body)
	}
}

// holdRole is the plugin's claim: the registration that starts the session's heartbeat, the role
// claim, and the registration again with the controller topic, which the session follows for as
// long as it holds the role.
func (c *idleRigController) holdRole() {
	c.t.Helper()
	if !c.isBeating() {
		c.beat(nil)
	}
	if err := c.post("/v1/roles/set", map[string]any{"role": c.rig.controllerRole(), "session_id": c.session}); err != nil {
		c.t.Fatalf("claim the controller role for %s: %v", c.session, err)
	}
	c.beat([]string{c.rig.controllerNoticeTopic()})
}

// beat registers the session with topics beside its agent subject at once, and again every
// idleRigControllerHeartbeat until silence or end.
func (c *idleRigController) beat(topics []string) {
	c.t.Helper()
	c.silence()
	if err := c.register(topics); err != nil {
		c.t.Fatalf("register %s with the listener: %v", c.session, err)
	}
	c.mu.Lock()
	c.stop = make(chan struct{})
	stop := c.stop
	c.mu.Unlock()
	c.beating.Add(1)
	go func() {
		defer c.beating.Done()
		ticker := time.NewTicker(idleRigControllerHeartbeat)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				if err := c.register(topics); err != nil {
					fmt.Fprintf(os.Stderr, "idle rig controller %s: heartbeat: %v\n", c.session, err)
				}
			}
		}
	}()
}

func (c *idleRigController) isBeating() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stop != nil
}

// silence stops the heartbeats and waits for one in flight: from here the listener hears nothing
// of the session.
func (c *idleRigController) silence() {
	c.mu.Lock()
	stop := c.stop
	c.stop = nil
	c.mu.Unlock()
	if stop != nil {
		close(stop)
	}
	c.beating.Wait()
}

// end is the process ending: no heartbeat, and its NATS connection closed.
func (c *idleRigController) end() {
	c.silence()
	c.mu.Lock()
	bus := c.bus
	c.bus = nil
	c.mu.Unlock()
	if bus != nil {
		bus.Close()
	}
}

// register is one registration with the listener, as idleRigRoleProcess.subscribe makes it: the
// session's own consumer, relayed to this process's connection under its epoch.
func (c *idleRigController) register(topics []string) error {
	if topics == nil {
		topics = []string{}
	}
	var answer struct {
		Delivery *struct {
			Mode string `json:"mode"`
		} `json:"delivery"`
	}
	if err := c.postAnswer("/v1/interests/subscribe", map[string]any{
		"session_id": c.session, "dir": "/legion/controller", "topics": topics,
		"host": "127.0.0.1", "title": "controller", "self_subscribed": true,
		"capabilities": []string{"prompt_async"}, "plugin": "idle-rig", "plugin_version": "0",
		"delivery": map[string]any{"consumer": true, "epoch": c.epoch},
	}, &answer); err != nil {
		return err
	}
	if answer.Delivery == nil || answer.Delivery.Mode != idleRigDeliveryConsumer {
		return fmt.Errorf("the listener registered %s on delivery %+v, want its own consumer's", c.session, answer.Delivery)
	}
	return nil
}

func (c *idleRigController) post(path string, body any) error {
	return c.postAnswer(path, body, nil)
}

func (c *idleRigController) postAnswer(path string, body, answer any) error {
	encoded, err := json.Marshal(body)
	if err != nil {
		return err
	}
	response, err := c.client.Post(c.rig.listener.url+path, "application/json", bytes.NewReader(encoded))
	if err != nil {
		return err
	}
	defer response.Body.Close()
	read, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return err
	}
	if response.StatusCode/100 != 2 {
		return fmt.Errorf("POST %s = %d %s", path, response.StatusCode, read)
	}
	if answer == nil {
		return nil
	}
	return json.Unmarshal(read, answer)
}

// relayed takes one frame of the session's consumer as idleRigRoleProcess.relayed does: the
// listener's connection probe is answered done, a frame is answered received, recorded once by
// its stream sequence and answered done. A session that reads no frame answers the probe alone.
func (c *idleRigController) relayed(msg *nats.Msg) {
	if msg.Header.Get(idleRigProbeHeader) == "1" {
		if msg.Reply != "" {
			c.reply(msg, idleRigRelayDone)
		}
		return
	}
	if !c.reads || msg.Reply == "" {
		return
	}
	var item idleRigEnvelope
	if err := json.Unmarshal(msg.Data, &item); err != nil {
		fmt.Fprintf(os.Stderr, "idle rig controller %s: decode a frame: %v\n", c.session, err)
		return
	}
	sequence, err := strconv.ParseUint(msg.Header.Get(idleRigStreamSeqHeader), 10, 64)
	if err != nil {
		fmt.Fprintf(os.Stderr, "idle rig controller %s: a frame carries stream sequence %q: %v\n", c.session, msg.Header.Get(idleRigStreamSeqHeader), err)
		return
	}
	c.reply(msg, idleRigRelayReceived)
	c.mu.Lock()
	if !c.recorded[sequence] {
		c.recorded[sequence] = true
		c.frames = append(c.frames, item)
	}
	c.mu.Unlock()
	c.reply(msg, idleRigRelayDone)
}

func (c *idleRigController) reply(msg *nats.Msg, word string) {
	c.mu.Lock()
	bus := c.bus
	c.mu.Unlock()
	if bus == nil {
		return
	}
	if err := bus.Publish(msg.Reply, []byte(word)); err == nil {
		_ = bus.Flush()
	}
}

// given is how many distinct events the session was given whose summary is summary, as pi-envoy
// shows them: one per event id.
func (c *idleRigController) given(summary string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	var events []string
	for _, frame := range c.frames {
		if frame.PayloadSummary == summary && !slices.Contains(events, frame.EventID) {
			events = append(events, frame.EventID)
		}
	}
	return len(events)
}

// framesOf is every frame the session recorded whose summary is summary, by stream sequence.
func (c *idleRigController) framesOf(summary string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, frame := range c.frames {
		if frame.PayloadSummary == summary {
			n++
		}
	}
	return n
}

// summaries is every frame's summary, for a failure to name what the session was given.
func (c *idleRigController) summaries() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var all []string
	for _, frame := range c.frames {
		all = append(all, fmt.Sprintf("%s (%s)", frame.PayloadSummary, frame.EventID))
	}
	return strings.Join(all, "; ")
}

// awaitGivenOnce waits for the session to be given summary and then reads the count again once
// idleRigControllerSettle has passed: it must be one event, given once. A session never given it
// fails naming the count, 0. For diagnosis, also print the listener's answers on the current
// controller role topic and the legacy controller topic. The caller records omit the notice text.
func (c *idleRigController) awaitGivenOnce(summary string) {
	c.t.Helper()
	defer func() {
		roleTopic := notify.RoleTopicPrefix + c.rig.controllerRole()
		for _, line := range c.rig.listener.publishesTo(roleTopic, c.rig.controllerNoticeTopic()) {
			c.t.Logf("listener controller publish: %s", line)
		}
		if c.t.Failed() {
			c.t.Logf("the controller %s was given: %s", c.session, c.summaries())
		}
	}()
	if !testwait.Holds(idleRigControllerNoticeWait, idleRigPoll, func() bool { return c.given(summary) != 0 }) {
		c.t.Fatalf("the controller %s was given %q 0 times in %s, want exactly once", c.session, summary, idleRigControllerNoticeWait)
	}
	time.Sleep(idleRigControllerSettle)
	if n := c.given(summary); n != 1 {
		c.t.Fatalf("the controller %s was given %q %d times, want exactly once", c.session, summary, n)
	}
	c.t.Logf("the controller %s was given %q once, in %d relay frames", c.session, summary, c.framesOf(summary))
}
