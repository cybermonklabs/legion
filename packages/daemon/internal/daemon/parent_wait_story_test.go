package daemon

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	parentWaitStoryLength = 2 * time.Minute
	parentWaitStoryEarly  = 5 * time.Second
	parentWaitStoryWatch  = 2 * time.Second
)

// TestAParentsArchitectWaitsOnItsChildAndClosesItInOneSession tells one story on one daemon, one
// real Dispatch and one test clock for the daemon's outbox. P4 holds the first of two slots with
// its own task working and its child C4 open; P1 holds the second with its own work delivered and
// its architect on P1's owner task. The architect declares a wait for P1's open child C1 with a
// deadline T it picks, and C1 and a second parent P2 become eligible. The clock goes to just before
// T, to T and to 2T: nothing is told before T, the deadline goes once to the architect's own session
// and never to the controller, the wait ends at its time, and P1 stays open on its one slot and its
// one admission grant, with the same owner task launch and the same session, which wakes at T.
// P4's task keeps working on its first launch all along. With P1's pass standing, Dispatch refuses
// the architect's close while C1 is open. Then C1 closes, P1's pass is published, the same architect
// asks to close P1, and Dispatch commits a verified close. Only then does P2 take the freed slot.
func TestAParentsArchitectWaitsOnItsChildAndClosesItInOneSession(t *testing.T) {
	r, clock := newParentWaitStoryRig(t)
	s := r.start()
	if s.p1Slot.index == s.p4Slot.index {
		t.Fatalf("P1 and P4 share slot %d, want two separate admitted slots", s.p1Slot.index)
	}
	if s.accept.Claim != s.architect.token || s.accept.Session != s.architect.session {
		t.Fatalf("P1's owner task launch %+v, want it on the architect's claim %s in its session %s", s.accept, s.architect.token, s.architect.session)
	}
	story := &parentWaitStory{r: r, s: s}

	wakeAt := clock.Now().UTC().Truncate(time.Second).Add(parentWaitStoryLength)
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/wait", api.WaitRequest{
		ClaimToken: s.architect.token, SessionID: s.architect.session, Secret: s.architect.secret,
		WaitingOn: "child " + r.c1 + " to close", WakeAt: wakeAt.Format(time.RFC3339),
	}, false)
	var declared api.WaitResponse
	if err := json.Unmarshal(body, &declared); status != http.StatusOK || err != nil || declared.Wait == nil ||
		declared.Wait.TaskAttempt != s.accept.Attempt || declared.Wait.TaskLaunch != s.accept.Launch || !declared.Wait.WakeAt.Equal(wakeAt) {
		t.Fatalf("P1's architect declares its wait for %s = %d %s (%v), want 200 naming owner attempt %s launch %d at %s",
			r.c1, status, body, err, s.accept.Attempt, s.accept.Launch, wakeAt)
	}
	story.waitID = declared.Wait.ID
	s.architect.shim.send(shimwire.AgentEnd{})
	s.architect.shim.send(shimwire.PromptResult{ID: s.prompt.ID, AgentInvoked: true})
	r.claimIn(s.architect.token, supervise.StateIdle, "P1's architect idle in its session once it declared its wait")
	r.waitStands(story.waitID, s.accept, s.architect.session)
	r.eligible()
	r.lineUp()
	story.read("while P1's architect waits and its child and a second parent are eligible")
	r.mark("the wait declared and its child and a second parent eligible")

	clock.pass(wakeAt.Add(-parentWaitStoryEarly).Sub(clock.Now()))
	time.Sleep(parentWaitStoryWatch)
	if now := clock.Now(); !now.Before(wakeAt) {
		t.Fatalf("the test clock reads %s, past T %s, before the reading just before T", now, wakeAt)
	}
	if early := r.messagesNaming(story.waitID); len(early) != 0 {
		t.Fatalf("just before T the daemon sent %+v for P1's wait %s, want nothing before %s", early, story.waitID, wakeAt)
	}
	r.noControllerCopy(story.waitID, "just before T")
	r.waitStands(story.waitID, s.accept, s.architect.session)
	story.read("just before T")
	r.mark("the readings just before T")

	clock.pass(wakeAt.Sub(clock.Now()))
	deadline := story.deadline(wakeAt)
	if deadline.request.TargetSession != s.architect.session {
		t.Fatalf("P1's deadline went to %q, want P1's architect's session %s directly", deadline.request.TargetSession, s.architect.session)
	}
	if deadline.request.Handoff == nil || *deadline.request.Handoff || deadline.request.SourceSession != dispatch.DaemonSession(r.cfg.Project) {
		t.Fatalf("P1's deadline message %+v, want a live-only message from the daemon's session %s", deadline.request, dispatch.DaemonSession(r.cfg.Project))
	}
	r.noControllerCopy(story.waitID, "at T")
	story.endedAtItsTime("at T")
	story.read("at T, once the deadline reached P1's architect")
	r.mark("the readings at T")

	s.architect.shim.send(shimwire.AgentStart{})
	r.claimIn(s.architect.token, supervise.StateWorking, "P1's architect to wake in its own session at T")
	story.read("at T, with P1's architect awake in its session")
	s.architect.shim.send(shimwire.AgentEnd{})
	r.claimIn(s.architect.token, supervise.StateIdle, "P1's architect idle again in its session after its wake")
	r.mark("the wake in the architect's session")

	clock.pass(wakeAt.Add(parentWaitStoryLength).Sub(clock.Now()))
	time.Sleep(parentWaitStoryWatch)
	if again := r.messagesNaming(story.waitID); len(again) != 1 {
		t.Fatalf("at 2T the deadline %s was sent %d times, want once: %+v", story.waitID, len(again), again)
	}
	r.noControllerCopy(story.waitID, "at 2T")
	story.endedAtItsTime("at 2T")
	story.read("at 2T")
	r.mark("the readings at 2T")

	r.passCheck(r.p1, "parent-done")
	r.onlyChildHolds(r.p1, r.c1)
	grant := sessionGrants(t, r.d, s.architect.session, s.architect.secret, r.p1)
	r.closeRoot(grant(), "P1's own work and checks are done")
	refused := r.closeAnswer(r.p1, "")
	if refused.Request.Code == nil || *refused.Request.Code != "CLOSE_CHILD_OPEN" || !strings.Contains(refused.Request.Reason, r.c1) {
		t.Fatalf("Dispatch answered P1's close while its child %s is open with %s, want CLOSE_CHILD_OPEN naming %s", r.c1, refused.raw, r.c1)
	}
	if refused.State != "open" || r.dispatchStatus(r.p1) != "in_progress" {
		t.Fatalf("P1 %s closed while its child %s is open: close state %s, status %s", r.p1, r.c1, refused.State, r.dispatchStatus(r.p1))
	}
	story.held("after Dispatch refused P1's close while its child is open")
	r.mark("the close refused while P1's child is open")

	r.status(r.c1, "done")
	r.passCheck(r.p1, "parent-done")
	story.nothingHolds(refused.Request.RequestID)
	r.sameArchitect(s.architect, s.launches, "before P1's architect asks again")
	r.closeRoot(grant(), "P1's child is closed and its checks pass")
	closed := r.closeAnswer(r.p1, refused.Request.RequestID)
	if closed.Request.Outcome != "closed" || closed.State != "closed" || closed.Disposition == nil || *closed.Disposition != "verified" {
		t.Fatalf("Dispatch answered P1's close once its child %s was done with %s, want a committed verified close", r.c1, closed.raw)
	}
	if got := r.dispatchStatus(r.p1); got != "done" {
		t.Fatalf("Dispatch committed P1's close %s, but P1 stands %s, want done", closed.raw, got)
	}
	if closed.Request.Actor.Kind != "session" || closed.Request.Actor.ID != dispatch.DaemonSession(r.cfg.Project) {
		t.Fatalf("Dispatch recorded P1's close by %+v, want the daemon's session %s that carries the architect's request",
			closed.Request.Actor, dispatch.DaemonSession(r.cfg.Project))
	}
	r.sameGrants(r.p1, s.p1Grants, "after P1 closed")
	r.mark("the close committed once P1's child is closed and its pass published")

	testwait.Eventually(t, "the second parent "+r.p2+" to take the slot P1 freed", func() bool {
		return r.slotted(r.p2) && len(r.grants.distinct(r.p2)) == 1
	})
	r.sameSlot(r.p4, s.p4Slot, "after P1 closed and P2 took the freed slot")
	r.sameGrants(r.p4, s.p4Grants, "after P1 closed and P2 took the freed slot")
	story.sameLaunch(r.p4, s.side.launch, "after P2 took the freed slot, P4's own task")
	r.p4Continues(s, "after P2 took the freed slot")
	r.mark("the second parent in the freed slot")
}

type parentWaitStory struct {
	r      *parentWaitRig
	s      parentWaitStart
	waitID string
}

func (p *parentWaitStory) read(when string) {
	p.r.t.Helper()
	p.held(when)
	p.r.sameArchitect(p.s.architect, p.s.launches, when)
	p.openWhileItsChildIs(when)
	p.r.statuses(when, map[string]string{p.r.p1: "in_progress", p.r.c1: "todo", p.r.p2: "todo"})
}

func (p *parentWaitStory) held(when string) {
	r := p.r
	r.t.Helper()
	r.held(p.s, when)
	state := r.d.state()
	for _, issue := range []string{r.p1, r.p4} {
		if !slices.Contains(state.Admission.Active, issue) {
			r.t.Fatalf("%s the daemon's admission reads active %v, want %s among the admitted issues", when, state.Admission.Active, issue)
		}
	}
	p.sameLaunch(r.p1, p.s.accept, when+" P1's owner task")
	p.sameLaunch(r.p4, p.s.side.launch, when+" P4's own task")
	r.p4Continues(p.s, when)
}

type parentWaitStoryLaunch struct {
	launch  claim.TaskLaunch
	proof   claim.TaskLaunchProof
	claim   claim.Token
	session string
	process uint64
	ended   bool
}

func parentWaitStoryLaunchOf(l store.SavedTaskLaunch) parentWaitStoryLaunch {
	return parentWaitStoryLaunch{launch: l.TaskLaunch, proof: l.TaskLaunchProof, claim: l.Claim, session: l.Session,
		process: l.ProcessGeneration, ended: l.EndedAt != nil}
}

func (p *parentWaitStory) sameLaunch(issue string, want store.SavedTaskLaunch, when string) {
	r := p.r
	r.t.Helper()
	latest, found, err := r.built.store.LatestTaskLaunch(r.t.Context(), issue, want.Task, want.Attempt)
	if err != nil || !found || parentWaitStoryLaunchOf(latest) != parentWaitStoryLaunchOf(want) || latest.EndedAt != nil {
		r.t.Fatalf("%s launch is %+v (found %t, %v), want the same launch, team run and session %+v", when,
			parentWaitStoryLaunchOf(latest), found, err, parentWaitStoryLaunchOf(want))
	}
}

type parentWaitStoryClose struct {
	State    string `json:"state"`
	Blockers []struct {
		Rule string   `json:"rule"`
		Keys []string `json:"keys"`
	} `json:"blockers"`
	Request *struct {
		RequestID string `json:"request_id"`
	} `json:"request"`
}

func (p *parentWaitStory) closeState() (parentWaitStoryClose, string) {
	r := p.r
	r.t.Helper()
	status, answer := dispatchAnswerWith(r.t, r.board.base, http.MethodGet, "/api/v2/issues/"+r.p1+"/close", nil, signedInAsThePerson)
	var state parentWaitStoryClose
	if status != http.StatusOK || json.Unmarshal(answer, &state) != nil {
		r.t.Fatalf("read the close of P1 %s = %d %s", r.p1, status, answer)
	}
	return state, fmt.Sprintf("%d %s", status, answer)
}

func (p *parentWaitStory) openWhileItsChildIs(when string) {
	r := p.r
	r.t.Helper()
	state, raw := p.closeState()
	var pending, other bool
	for _, blocker := range state.Blockers {
		pending = pending || blocker.Rule == "CLOSE_CHECK_PENDING"
		other = other || blocker.Rule != "CLOSE_CHECK_PENDING" && (blocker.Rule != "CLOSE_CHILD_OPEN" || !slices.Equal(blocker.Keys, []string{r.c1}))
	}
	if state.State != "open" || state.Request != nil || !pending || other {
		r.t.Fatalf("%s the close of P1 %s reads %s, want it open with no close request, held by its check without a pass and by nothing but that and its open child %s",
			when, r.p1, raw, r.c1)
	}
}

func (p *parentWaitStory) nothingHolds(refused string) {
	r := p.r
	r.t.Helper()
	var raw string
	if !testwait.Holds(2*time.Minute, 200*time.Millisecond, func() bool {
		var state parentWaitStoryClose
		state, raw = p.closeState()
		return state.State == "open" && len(state.Blockers) == 0 && state.Request != nil && state.Request.RequestID == refused
	}) {
		r.t.Fatalf("once its child %s closed and its pass was published, the close of P1 %s reads %s, want it open with no blocker and only the refused request %s",
			r.c1, r.p1, raw, refused)
	}
}

func (p *parentWaitStory) deadline(wakeAt time.Time) parentWaitSend {
	r := p.r
	r.t.Helper()
	var messages []parentWaitSend
	testwait.WithinPolling(r.t, 30*time.Second, 100*time.Millisecond, "the deadline of P1's wait "+p.waitID, func() bool {
		messages = r.messagesNaming(p.waitID)
		return len(messages) > 0
	})
	if len(messages) != 1 || messages[0].at.Before(wakeAt) {
		r.t.Fatalf("the deadline of %s was sent as %+v, want one message at or after T %s on the test clock", p.waitID, messages, wakeAt)
	}
	return messages[0]
}

func (p *parentWaitStory) endedAtItsTime(when string) {
	r := p.r
	r.t.Helper()
	r.waitEnded(p.waitID)
	wait, _ := r.taskWait(p.waitID)
	if wait.EndReason != report.WaitEndDeadline || wait.Session != p.s.architect.session || wait.Attempt != p.s.accept.Attempt ||
		wait.Launch != p.s.accept.Launch {
		r.t.Fatalf("%s Dispatch's record of P1's wait is %+v, want it ended at its time on owner attempt %s launch %d in session %s",
			when, wait, p.s.accept.Attempt, p.s.accept.Launch, p.s.architect.session)
	}
}

func newParentWaitStoryRig(t *testing.T) (*parentWaitRig, *hourClock) {
	t.Helper()
	began := time.Now()
	clock := new(hourClock)
	natsURL := testnats.URL(t)
	github := parentWaitGitHub(t)
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, github: github})
	cfg := workflowConfigOn(t, natsURL, func(*testing.T, string) string { return board.base })
	cfg.AdmissionCap = 2
	cfg.Gates.Design = config.DesignGateOff.Steps()
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(board.token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := &parentWaitRig{t: t, cfg: cfg, board: board, grants: &parentWaitGrants{byIssue: map[string][]string{}},
		sent: &parentWaitSends{}, listen: newNoticeListener(), began: began}
	envoy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPost && req.URL.Path == "/v1/messages/send" {
			var message listenerwire.SendRequest
			if err := json.NewDecoder(req.Body).Decode(&message); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			r.sent.mu.Lock()
			r.sent.sent = append(r.sent.sent, parentWaitSend{request: message, at: clock.Now()})
			r.sent.mu.Unlock()
			_, _ = io.WriteString(w, `{}`)
			return
		}
		r.listen.ServeHTTP(w, req)
	}))
	t.Cleanup(envoy.Close)
	r.cfg.EnvoyURL = envoy.URL
	origin, err := url.Parse(board.base)
	if err != nil {
		t.Fatal(err)
	}
	front := httptest.NewServer(r.grants.observe(httputil.NewSingleHostReverseProxy(origin)))
	t.Cleanup(front.Close)
	board.acceptProofsAt(front.URL)
	r.cfg.DispatchURL = front.URL
	dispatchCall(t, board.base, http.MethodPost, "/api/v2/projects", map[string]string{"key": cfg.Project, "name": "Parent wait story"}, nil)
	dispatchCall(t, board.base, http.MethodPatch, "/api/v2/projects/"+cfg.Project, map[string]string{"default_repository": liveRepo}, nil)
	r.client = typedPlanDispatchClient(t, r.cfg)

	r.p4 = createBlockersIssue(t, board.base, cfg.Project, "Other parent with its own work", "", nil)
	r.c4 = createBlockersIssue(t, board.base, cfg.Project, "Other parent's open child", r.p4, nil)
	r.p1 = createBlockersIssue(t, board.base, cfg.Project, "First parent", "", nil)
	r.c1 = createBlockersIssue(t, board.base, cfg.Project, "First parent's child", r.p1, nil)
	r.p2 = createBlockersIssue(t, board.base, cfg.Project, "Second parent", "", nil)
	for _, key := range []string{r.c4, r.c1, r.p2} {
		r.status(key, "triage")
	}
	r.verification(r.p1, "parent-done")
	r.plan(r.p1,
		dispatch.WorkflowTask{ID: "own", Role: "planner", Type: "planning", Agent: "planner", Needs: []string{}, Merges: new(false)},
		dispatch.WorkflowTask{ID: "child", ChildIssue: r.c1, Role: "implementer", Type: "implementation", Needs: []string{}, Merges: new(false)},
		dispatch.WorkflowTask{ID: "accept", Role: "acceptance", Agent: "owner", Needs: []string{"own"}, Merges: new(false)})
	r.plan(r.p4,
		dispatch.WorkflowTask{ID: "side", Role: "planner", Type: "planning", Agent: "planner", Needs: []string{}, Merges: new(false)},
		dispatch.WorkflowTask{ID: "child", ChildIssue: r.c4, Role: "implementer", Type: "implementation", Needs: []string{}, Merges: new(false)})
	r.rt = fake.NewRuntime()
	r.rt.InPod = true
	r.built = &built{}
	o := fakeRuntime(r.rt, r.built)
	o.githubAPI, o.workflowTokens = github, &workflowTokenRecorder{}
	o.outboxSweep = 100 * time.Millisecond
	o.outboxNow = clock.Now
	r.d = startDaemon(t, r.cfg, o)
	r.mark("Dispatch and the daemon started")
	return r, clock
}
