package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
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

const idleRigControllerNoticeWait = 3 * time.Minute

const idleRigHeld = "issue escalated to the controller"

const idleRigSender = "idle-rig-sender"

func TestIdleRigAControllerAwayUntilItsClaimIsFreedIsGivenTheHoldOnceItClaimsItsRole(t *testing.T) {
	t.Parallel()
	rig := newIdleRigControllerRig(t)
	issue := rig.issue(idleRigHeld)
	controller := rig.startController("ses-idle-rig-controller-a", true)
	controller.registerWithDaemon()
	controller.holdRole()

	controller.leave()
	rig.awaitControllerRoleFree()
	rig.escalateIssue(issue)
	rig.awaitControllerNoticeTried(issue)

	controller.beat()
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

	old.leave()
	rig.awaitControllerRoleFree()
	rig.escalateIssue(issue)
	rig.awaitControllerNoticeTried(issue)
	old.end()

	successor := rig.startController("ses-idle-rig-controller-c-new", true)
	successor.registerWithDaemon()
	successor.holdRole()

	successor.awaitGivenOnce(issue)
	if n := old.given("architect-escalation on " + issue.key); n != 0 {
		t.Fatalf("the controller session that went away was given the escalation %d times, want none", n)
	}
}

func newIdleRigControllerRig(t *testing.T) *idleWakeRig {
	t.Helper()
	return newIdleWakeRigWith(t, idleRigOptions{Clock: supervise.RealClock{}}, map[string]idleRigPlan{
		idleRigHeld: {TakeTurn: true},
	}, idleRigHeld)
}

func (r *idleWakeRig) controllerRole() string { return string(claim.ControllerToken(r.project)) }

func (r *idleWakeRig) escalateIssue(issue idleRigIssue) {
	r.t.Helper()
	r.agents.setPlan(issue.key, string(claim.RoleArchitect), idleRigPlan{})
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
	reads   bool
	bus     *nats.Conn
	mail    *rigSession

	mu     sync.Mutex
	frames []idleRigEnvelope
}

func (r *idleWakeRig) startController(session string, reads bool) *idleRigController {
	r.t.Helper()
	c := &idleRigController{t: r.t, rig: r, session: session, reads: reads}
	bus, err := nats.Connect(r.natsURL, nats.Name("idle-rig-controller-"+session), nats.MaxReconnects(-1))
	if err != nil {
		r.t.Fatalf("connect the controller %s to NATS: %v", session, err)
	}
	c.bus = bus
	c.mail = newRigSession(bus, session, func(frame idleRigEnvelope) error {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.frames = append(c.frames, frame)
		return nil
	})
	r.t.Cleanup(c.end)
	if err := c.mail.open(reads); err != nil {
		r.t.Fatalf("open the mail of the controller %s: %v", session, err)
	}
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
	c.beat()
	c.hold(c.rig.controllerRole())
}

func (c *idleRigController) hold(role string) {
	c.t.Helper()
	if err := c.mail.claim(role); err != nil {
		c.t.Fatal(err)
	}
}

func (c *idleRigController) beat() {
	c.t.Helper()
	if err := c.mail.beat(); err != nil {
		c.t.Fatal(err)
	}
}

func (c *idleRigController) catchUp() {
	c.t.Helper()
	if !c.reads {
		return
	}
	idleRigEventually(c.t, "the controller "+c.session+" reading the mail of its roles", func() bool {
		return c.mail.readHeld() == nil
	})
}

func (c *idleRigController) release() {
	c.t.Helper()
	c.catchUp()
	if err := c.mail.release(); err != nil {
		c.t.Fatal(err)
	}
}

func (c *idleRigController) leave() {
	c.t.Helper()
	if err := c.mail.leave(); err != nil {
		c.t.Fatal(err)
	}
}

func (c *idleRigController) end() {
	if err := c.mail.end(); err != nil {
		c.t.Logf("end the controller %s: %v", c.session, err)
	}
	c.bus.Close()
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
		if c.t.Failed() {
			c.t.Logf("the controller %s was given: %s", c.session, c.summaries())
		}
	}()
	if !testwait.Holds(idleRigControllerNoticeWait, idleRigPoll, func() bool { return c.given(summary) != 0 }) {
		c.t.Fatalf("the controller %s was given %q 0 times in %s, want exactly once", c.session, summary, idleRigControllerNoticeWait)
	}
	idleRigEventually(c.t, "the escalation's outbox row to finish", func() bool {
		return outboxRowsOfKind(c.t, c.rig.pool, issue.key, record.OutboxKindControllerNotice) == 0
	})
	const fence = "sent after the escalation's outbox row finished"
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
	c.catchUp()
	if n := c.given(summary); n != 1 {
		c.t.Fatalf("the controller %s was given %q %d times, want exactly once", c.session, summary, n)
	}
	c.t.Logf("the controller %s was given %q once, in %d frames", c.session, summary, c.framesOf(summary))
}
