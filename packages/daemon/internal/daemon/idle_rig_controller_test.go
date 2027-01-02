package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var idleRigControllerListenerEnv = []string{
	"ENVOY_SESSION_LIVE_WINDOW=10s",
	"ENVOY_SESSION_GONE_HORIZON=12s",
	"ENVOY_ROLE_CLAIM_REAP_INTERVAL=1s",
	"ENVOY_SESSION_REAP_INTERVAL=1s",
}

const (
	idleRigControllerHeartbeat  = 2 * time.Second
	idleRigControllerNoticeWait = 3 * time.Minute
)

const idleRigHeld = "issue escalated to the controller"

const idleRigSender = "idle-rig-sender"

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

	controller.awaitGivenOnce(issue)
}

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

	controller.awaitGivenOnce(issue)
}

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

	successor.awaitGivenOnce(issue)
	if n := old.given("architect-escalation on " + issue.key); n != 0 {
		t.Fatalf("the controller session that went away was given the escalation %d times, want none", n)
	}
}

func newIdleRigControllerRig(t *testing.T) *idleWakeRig {
	t.Helper()
	return newIdleWakeRigWith(t, idleRigOptions{ListenerEnv: idleRigControllerListenerEnv, Clock: supervise.RealClock{}}, map[string]idleRigPlan{
		idleRigHeld: {TakeTurn: true, ExitsAsReleasedInProduction: true},
	}, idleRigHeld)
}

func (r *idleWakeRig) controllerRole() string { return string(claim.ControllerToken(r.project)) }

func (r *idleWakeRig) controllerNoticeTopic() string {
	return "notifications.legion." + r.project + ".controller"
}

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

func (r *idleWakeRig) awaitControllerRoleFree() {
	r.t.Helper()
	lookup := notify.New(r.listener.url, "")
	var last string
	idleRigEventually(r.t, "the listener freeing the controller role's claim", func() bool {
		holder, err := lookup.RoleHolder(context.Background(), r.controllerRole())
		last = fmt.Sprintf("holder %q, state %q, error %v", holder.Session, holder.State, err)
		return err == nil && holder.Session == ""
	})
	r.t.Logf("the controller role is free (%s)", last)
}

type idleRigController struct {
	t       *testing.T
	rig     *idleWakeRig
	session string
	client  *http.Client
	bus     *nats.Conn
	epoch   string
	reads   bool

	mu       sync.Mutex
	recorded map[uint64]bool
	frames   []idleRigEnvelope
	stop     chan struct{}
	beating  sync.WaitGroup
}

func (r *idleWakeRig) startController(session string, reads bool) *idleRigController {
	r.t.Helper()
	c := &idleRigController{t: r.t, rig: r, session: session, reads: reads, recorded: map[uint64]bool{},
		client: &http.Client{Timeout: 10 * time.Second}, epoch: fmt.Sprintf("idle-rig-controller-%s-%d", session, time.Now().UnixNano())}
	name := "idle-rig-controller-" + session
	var bus *nats.Conn
	if r.service != nil {
		bus = r.service.hub.Admin(r.t, nats.Name(name))
	} else {
		var err error
		if bus, err = nats.Connect(r.natsURL, nats.Name(name), nats.MaxReconnects(-1)); err != nil {
			r.t.Fatalf("connect the controller %s to NATS: %v", session, err)
		}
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

func (r *idleWakeRig) controllerAsksForPodUpdate(session, secret string, issue idleRigIssue) {
	r.t.Helper()
	status, body := r.api.request(http.MethodPost, "/legion/v1/grants", api.GrantRequest{SessionID: session, Secret: secret}, false)
	var grant api.GrantResponse
	if err := json.Unmarshal(body, &grant); status != http.StatusOK || err != nil || grant.GrantID == "" {
		r.t.Fatalf("mint the controller's grant = %d (%v), want 200", status, err)
	}
	status, body = r.api.request(http.MethodPost, "/legion/v1/issues/pod-update", api.PodUpdateRequest{GrantID: grant.GrantID, Issue: issue.key}, false)
	var answer api.PodUpdateResponse
	if err := json.Unmarshal(body, &answer); status != http.StatusOK || err != nil || !answer.Opened {
		r.t.Fatalf("the controller's request for the pod of %s = %d %s (%v), want a round opened", issue.key, status, body, err)
	}
}

func (c *idleRigController) registerWithDaemon() string {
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
	var registered api.ControllerRegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil || registered.Secret == "" {
		c.t.Fatalf("decode the registration of the controller %s: %v", c.session, err)
	}
	return registered.Secret
}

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

func (c *idleRigController) framesOf(summary string) int {
	return len(c.eventsOf(summary))
}

func (c *idleRigController) eventsOf(summary string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var events []string
	for _, frame := range c.frames {
		if frame.PayloadSummary == summary {
			events = append(events, frame.EventID)
		}
	}
	return events
}

func (c *idleRigController) summaries() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var all []string
	for _, frame := range c.frames {
		all = append(all, fmt.Sprintf("%s (%s)", frame.PayloadSummary, frame.EventID))
	}
	return strings.Join(all, "; ")
}

func (c *idleRigController) awaitGivenOnce(issue idleRigIssue) {
	c.t.Helper()
	summary := "architect-escalation on " + issue.key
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
	ctx := testwait.Context(c.t)
	stream, err := c.rig.js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		c.t.Fatal(err)
	}
	role := c.rig.controllerRole()
	const kept = "notifications.envoy.kept."
	idleRigEventually(c.t, "the escalation's outbox row and kept copies to finish", func() bool {
		if outboxRowsOfKind(c.t, c.rig.pool, issue.key, record.OutboxKindControllerNotice) != 0 {
			return false
		}
		last, err := stream.GetLastMsgForSubject(ctx, kept+"role."+role)
		if errors.Is(err, jetstream.ErrMsgNotFound) {
			return true
		}
		if err != nil {
			c.t.Fatal(err)
		}
		cursor, err := stream.GetLastMsgForSubject(ctx, kept+"cursor."+role)
		if errors.Is(err, jetstream.ErrMsgNotFound) {
			return false
		}
		if err != nil {
			c.t.Fatal(err)
		}
		var position struct {
			Kept uint64 `json:"kept"`
		}
		if err := json.Unmarshal(cursor.Data, &position); err != nil {
			c.t.Fatal(err)
		}
		return position.Kept >= last.Sequence
	})
	const fence = "sent after the escalation's outbox and kept lane finished"
	status, body := c.rig.listener.send(map[string]any{
		"target_session": c.session, "message": fence,
		"source": "agent", "source_session": idleRigSender, "idempotency_key": "controller-hold-fence",
	})
	if status/100 != 2 {
		c.t.Fatalf("send the controller the fence after the notice = %d %s", status, body)
	}
	idleRigEventually(c.t, "the controller to consume through the fence after the escalation", func() bool {
		return c.given(fence) == 1
	})
	if n := c.given(summary); n != 1 {
		c.t.Fatalf("the controller %s was given %q %d times, want exactly once", c.session, summary, n)
	}
	c.t.Logf("the controller %s was given %q once, in %d relay frames", c.session, summary, c.framesOf(summary))
}
