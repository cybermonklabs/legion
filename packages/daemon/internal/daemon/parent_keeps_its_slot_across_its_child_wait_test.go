package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// parentWaitAhead is how far ahead the architect puts its deadline T. The outbox reads the wall
// clock for a due deadline, so the test waits it out in real time and reads again at T plus as much.
const parentWaitAhead = 5 * time.Second

// parentWaitHead is the default branch head the GitHub stand-in answers, and the commit of P1's
// passing check.
const parentWaitHead = "c0ffee0123456789abcdef0123456789abcdef01"

// TestAParentKeepsItsOnlySlotAndGrantAcrossItsArchitectsChildWait drives one daemon against a real
// Dispatch with two admission slots. P4 holds the first slot, and its own task keeps working while
// its child C4 stays open. P1 holds the last slot and has delivered its own work; its architect
// declares a wait for P1's open child C1 with a deadline T. Then C1 and a second parent P2 become
// eligible. Neither gets a slot or an admission grant, and P1 keeps its one slot row and its one
// grant at T and at 2T. The deadline goes to the architect's own session and to no controller, and
// the architect is not launched again.
func TestAParentKeepsItsOnlySlotAndGrantAcrossItsArchitectsChildWait(t *testing.T) {
	r := newParentWaitRig(t)
	s := r.start()

	wakeAt := time.Now().UTC().Truncate(time.Second).Add(parentWaitAhead)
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
	waitID := declared.Wait.ID
	s.architect.shim.send(shimwire.AgentEnd{})
	s.architect.shim.send(shimwire.PromptResult{ID: s.prompt.ID, AgentInvoked: true})
	r.waitStands(waitID, s.accept, s.architect.session)
	r.eligible()
	if !time.Now().Before(wakeAt) || len(r.messagesNaming(waitID)) != 0 {
		t.Fatalf("P1's deadline %s came before its child and the second parent were eligible; the test needs a later T", wakeAt)
	}
	r.mark("the wait declared and its child and a second parent eligible")
	r.lineUp()
	r.held(s, "while P1's architect waits and its child and a second parent are eligible")

	deadline := r.deadlineMessage(waitID, wakeAt)
	if deadline.request.TargetSession != s.architect.session {
		t.Fatalf("P1's deadline went to %q, want P1's architect's session %s directly", deadline.request.TargetSession, s.architect.session)
	}
	if deadline.request.Handoff == nil || *deadline.request.Handoff || deadline.request.SourceSession != dispatch.DaemonSession(r.cfg.Project) {
		t.Fatalf("P1's deadline message %+v, want a live-only message from the daemon's session %s", deadline.request, dispatch.DaemonSession(r.cfg.Project))
	}
	r.noControllerCopy(waitID, "at T")
	r.waitEnded(waitID)
	r.held(s, "at T, once the deadline reached P1's architect")
	r.sameArchitect(s.architect, s.launches, "at T")
	r.statuses("at T", map[string]string{r.p1: "in_progress", r.c1: "todo", r.p2: "todo", r.p4: "in_progress", r.c4: "triage"})
	r.mark("the readings at T")

	time.Sleep(time.Until(wakeAt.Add(parentWaitAhead)))
	if again := r.messagesNaming(waitID); len(again) != 1 {
		t.Fatalf("at 2T the deadline %s was sent %d times, want once: %+v", waitID, len(again), again)
	}
	r.noControllerCopy(waitID, "at 2T")
	r.waitEnded(waitID)
	r.held(s, "at 2T")
	r.sameArchitect(s.architect, s.launches, "at 2T")
	r.statuses("at 2T", map[string]string{r.p1: "in_progress", r.c1: "todo", r.p2: "todo", r.p4: "in_progress", r.c4: "triage"})
	r.p4Continues(s, "at 2T")
	r.mark("the readings at 2T")
}

// TestAParentClosesOnlyAfterItsChildAndThenFreesItsSlot starts as the wait test does: P4 holds the
// first slot with its own task working and its child C4 open, and P1 holds the last slot with its
// own work delivered and its architect on P1's owner task. C1 and a second parent P2 are eligible
// and get nothing while P1 holds its slot. With P1's check passing, Dispatch refuses the architect's
// close while C1 is open and keeps P1 open; once C1 is done it commits a verified close. Only then
// does P2 take the freed slot, while P4's own task still works.
func TestAParentClosesOnlyAfterItsChildAndThenFreesItsSlot(t *testing.T) {
	r := newParentWaitRig(t)
	s := r.start()
	r.eligible()
	r.lineUp()
	r.held(s, "while P1 holds its slot and its child and a second parent are eligible")

	r.passCheck(r.p1, "parent-done")
	r.onlyChildHolds(r.p1, r.c1)
	r.mark("P1's check pass stands")
	grant := sessionGrants(t, r.d, s.architect.session, s.architect.secret, r.p1)
	r.closeRoot(grant(), "P1's own work and checks are done")
	refused := r.closeAnswer(r.p1, "")
	if refused.Request.Code == nil || *refused.Request.Code != "CLOSE_CHILD_OPEN" || !strings.Contains(refused.Request.Reason, r.c1) {
		t.Fatalf("Dispatch answered P1's close while its child %s is open with %s, want CLOSE_CHILD_OPEN naming %s", r.c1, refused.raw, r.c1)
	}
	if refused.State != "open" || r.dispatchStatus(r.p1) != "in_progress" {
		t.Fatalf("P1 %s closed while its child %s is open: close state %s, status %s", r.p1, r.c1, refused.State, r.dispatchStatus(r.p1))
	}
	r.held(s, "after Dispatch refused P1's close while its child is open")
	r.mark("the close refused while P1's child is open")

	r.status(r.c1, "done")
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
	r.mark("the close committed once P1's child is done")

	testwait.Eventually(t, "the second parent "+r.p2+" to take the slot P1 freed", func() bool {
		return r.slotted(r.p2) && len(r.grants.distinct(r.p2)) == 1
	})
	r.sameSlot(r.p4, s.p4Slot, "after P1 closed and P2 took the freed slot")
	r.sameGrants(r.p4, s.p4Grants, "after P1 closed and P2 took the freed slot")
	r.p4Continues(s, "after P2 took the freed slot")
	r.mark("the second parent in the freed slot")
}

// parentWaitStart is where both tests begin. P4 holds the first slot with its own task working and
// its child C4 open. P1 holds the last slot, has delivered its own work, and its architect works on
// P1's owner task.
type parentWaitStart struct {
	side               parentWaitWorker
	architect          parentWaitArchitect
	accept             store.SavedTaskLaunch
	prompt             shimwire.Prompt
	p1Slot, p4Slot     parentWaitSlot
	p1Grants, p4Grants []string
	launches           int
}

func (r *parentWaitRig) start() parentWaitStart {
	r.t.Helper()
	var s parentWaitStart
	r.status(r.p4, "todo")
	r.answerArchitect(r.p4)
	s.side = r.startTask(r.p4, "side")
	s.p4Slot = r.slotOf(r.p4, "P4's first slot")
	if s.p4Grants = r.grants.distinct(r.p4); len(s.p4Grants) != 1 {
		r.t.Fatalf("P4 %s holds admission grants %v, want exactly one", r.p4, s.p4Grants)
	}
	r.mark("P4 in the first slot with its own task working")

	r.status(r.p1, "todo")
	s.architect = r.answerArchitect(r.p1)
	own := r.startTask(r.p1, "own")
	receipt, err := r.client.SubmitRunReport(r.t.Context(), r.p1, own.launch.Attempt, report.Submission{
		Launch: own.launch.Launch, BindingID: own.launch.BindingID, Session: own.launch.Session,
		Facts: report.Facts{Summary: "P1's own work is delivered.", Body: `{"note":"P1's own work is complete."}`},
	})
	if err != nil || !receipt.ForLaunch(r.p1, own.launch.Attempt, own.launch.Launch, own.launch.Session) {
		r.t.Fatalf("report P1's own work: receipt %+v, error %v", receipt, err)
	}
	own.shim.send(shimwire.AgentEnd{})
	own.shim.send(shimwire.PromptResult{ID: own.prompt.ID, AgentInvoked: true})

	s.accept = r.taskLaunch(r.p1, "accept")
	if s.accept.Claim != s.architect.token {
		r.t.Fatalf("P1's owner task runs on claim %s, want the architect's claim %s", s.accept.Claim, s.architect.token)
	}
	s.prompt = s.architect.shim.prompt()
	s.architect.shim.send(shimwire.Response{ID: s.prompt.ID, Command: shimwire.TypePrompt, Success: true})
	s.architect.shim.send(shimwire.AgentStart{DeliveryID: s.prompt.DeliveryID})
	r.claimIn(s.architect.token, supervise.StateWorking, "P1's architect working on its owner task")
	s.p1Slot = r.slotOf(r.p1, "P1's last slot")
	if s.p1Grants = r.grants.distinct(r.p1); len(s.p1Grants) != 1 {
		r.t.Fatalf("P1 %s holds admission grants %v, want exactly one", r.p1, s.p1Grants)
	}
	s.launches = len(launchesOf(r.rt, s.architect.token))
	r.mark("P1 in the last slot with its own work delivered and its architect on its owner task")
	return s
}

// eligible makes P1's child C1 and the second parent P2 todo, and reads P2 eligible in Dispatch.
func (r *parentWaitRig) eligible() {
	r.t.Helper()
	r.status(r.c1, "todo")
	r.status(r.p2, "todo")
	if view := readTypedPlan(r.t, r.client, r.p2); view.Status != "todo" || !view.Admission.Eligible {
		r.t.Fatalf("the second parent %s is not eligible for a slot: status %s, admission %+v", r.p2, view.Status, view.Admission)
	}
	if view := readTypedPlan(r.t, r.client, r.c1); view.Status != "todo" {
		r.t.Fatalf("P1's child %s stands %s, want todo", r.c1, view.Status)
	}
}

// lineUp waits until the daemon has taken the second parent into its admission line, so that a
// free slot would reach it.
func (r *parentWaitRig) lineUp() {
	r.t.Helper()
	testwait.Eventually(r.t, "the daemon to line up the second parent "+r.p2, r.d.stateMeets(func(s api.State) bool {
		return slices.Contains(s.Admission.Waiting, r.p2) || slices.Contains(s.Admission.Active, r.p2)
	}))
}

// held reads that the two slots are still P4's and P1's original rows, each with its one grant, and
// that C1 and P2 hold no slot and no grant.
func (r *parentWaitRig) held(s parentWaitStart, when string) {
	r.t.Helper()
	r.othersHoldNothing(when, r.c1, r.p2)
	r.sameSlot(r.p1, s.p1Slot, when)
	r.sameSlot(r.p4, s.p4Slot, when)
	r.sameGrants(r.p1, s.p1Grants, when)
	r.sameGrants(r.p4, s.p4Grants, when)
}

// p4Continues reads P4's own task still working on its first launch while its child C4 is open.
func (r *parentWaitRig) p4Continues(s parentWaitStart, when string) {
	r.t.Helper()
	r.claimIn(s.side.launch.Claim, supervise.StateWorking, when+" P4's own task still working")
	if latest, found, err := r.built.store.LatestTaskLaunch(r.t.Context(), r.p4, s.side.launch.Task, s.side.launch.Attempt); err != nil || !found ||
		latest.Launch != s.side.launch.Launch || latest.Session != s.side.launch.Session {
		r.t.Fatalf("%s P4's own task launch is %+v (found %t, %v), want the same launch %d in session %s", when, latest, found, err,
			s.side.launch.Launch, s.side.launch.Session)
	}
	r.statuses(when, map[string]string{r.p4: "in_progress", r.c4: "triage"})
}

func (r *parentWaitRig) mark(what string) {
	r.t.Logf("%s at +%.1fs", what, time.Since(r.began).Seconds())
}

type parentWaitRig struct {
	t      *testing.T
	cfg    config.Config
	board  *scratchDispatch
	client *dispatch.HTTPClient
	rt     *fake.Runtime
	built  *built
	d      *daemon
	grants *parentWaitGrants
	sent   *parentWaitSends
	listen *noticeListener
	began  time.Time

	p1, c1, p2, p4, c4 string
}

func newParentWaitRig(t *testing.T) *parentWaitRig {
	t.Helper()
	began := time.Now()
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
			r.sent.add(message)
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
	dispatchCall(t, board.base, http.MethodPost, "/api/v2/projects", map[string]string{"key": cfg.Project, "name": "Parent wait"}, nil)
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
	r.d = startDaemon(t, r.cfg, o)
	r.mark("Dispatch and the daemon started")
	return r
}

func (r *parentWaitRig) status(key, status string) {
	r.t.Helper()
	setDispatchStatus(r.t, r.board.base, key, status)
}

func (r *parentWaitRig) dispatchStatus(key string) string {
	r.t.Helper()
	return readTypedPlan(r.t, r.client, key).Status
}

func (r *parentWaitRig) statuses(when string, want map[string]string) {
	r.t.Helper()
	for key, status := range want {
		if got := r.dispatchStatus(key); got != status {
			r.t.Fatalf("%s Dispatch has %s %s, want %s", when, key, got, status)
		}
	}
}

func (r *parentWaitRig) plan(issue string, tasks ...dispatch.WorkflowTask) {
	r.t.Helper()
	if _, err := r.client.PutTaskPlan(r.t.Context(), issue, workflow.PlanID(issue, 1), dispatch.TaskPlanWrite{
		Generation: 1, Source: "default", Group: "owner", Tasks: tasks,
	}); err != nil {
		r.t.Fatalf("select the plan of %s: %v", issue, err)
	}
}

func (r *parentWaitRig) verification(issue, check string) {
	r.t.Helper()
	var uploaded struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	dispatchCallAs(r.t, r.board.base, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]any{
		"name": "verification.md", "content": ":::check{#" + check + " when=\"default_branch\"}\nThe parent's own work is on the default branch.\n:::\n",
	}, &uploaded, asSession)
	if uploaded.Artifact.ID == "" {
		r.t.Fatalf("Dispatch uploaded the verification of %s without an id", issue)
	}
	status, answer := dispatchAnswerWith(r.t, r.board.base, http.MethodPost, "/api/v1/artifacts/"+uploaded.Artifact.ID+"/reviews",
		map[string]any{"state": "approved"}, signedInAsThePerson)
	if status != http.StatusCreated {
		r.t.Fatalf("the person's approval of the verification of %s = %d %s", issue, status, answer)
	}
}

func (r *parentWaitRig) passCheck(issue, check string) {
	r.t.Helper()
	status, answer := dispatchAnswerAs(r.t, r.board.base, http.MethodPost, "/api/v1/issues/"+issue+"/results", map[string]any{
		"check": check, "verdict": "pass", "commit": parentWaitHead,
		"observed":         "The parent's own work is on the default branch head.",
		"negative_control": "The same read before the parent's work found none of it.",
	}, asPerson)
	if status != http.StatusCreated {
		r.t.Fatalf("publish the pass of %s on %s = %d %s", check, issue, status, answer)
	}
}

type parentWaitArchitect struct {
	token           claim.Token
	shim            *shim
	session, secret string
	generation      uint64
}

func (r *parentWaitRig) answerArchitect(issue string) parentWaitArchitect {
	r.t.Helper()
	call := testwait.Until(r.t, "the architect spawn of "+issue, func() (fake.Call, bool) {
		for _, call := range r.rt.CallsOf("Spawn") {
			if call.Spec.Issue == issue && call.Spec.Role == claim.RoleArchitect {
				return call, true
			}
		}
		return fake.Call{}, false
	})
	launch := lastLaunch(r.t, r.rt, call.Spec.Claim)
	sh := dialShim(r.t, r.built.address, launch.BootToken)
	session, secret := registerLaunch(r.t, r.d, launch)
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: launch.Claim, SessionID: session, Secret: secret, Generation: launch.Generation,
	}, false); status != http.StatusNoContent {
		r.t.Fatalf("ready the architect of %s = %d %s", issue, status, body)
	}
	first := sh.prompt()
	sh.send(shimwire.Response{ID: first.ID, Command: shimwire.TypePrompt, Success: true})
	sh.send(shimwire.AgentStart{DeliveryID: first.DeliveryID})
	sh.send(shimwire.AgentEnd{})
	sh.send(shimwire.PromptResult{ID: first.ID, AgentInvoked: true})
	return parentWaitArchitect{token: launch.Claim, shim: sh, session: session, secret: secret, generation: launch.Generation}
}

func (r *parentWaitRig) taskLaunch(issue, id string) store.SavedTaskLaunch {
	r.t.Helper()
	var saved store.SavedTaskLaunch
	testwait.Eventually(r.t, "the daemon to launch task "+id+" of "+issue, func() bool {
		slot := typedPlanSlot(r.t, readTypedPlan(r.t, r.client, issue), id)
		if slot.Attempt == "" {
			return false
		}
		launch, found, err := r.built.store.LatestTaskLaunch(r.t.Context(), issue, slot.Key, slot.Attempt)
		if err != nil {
			r.t.Fatal(err)
		}
		saved = launch
		return found && launch.ProcessGeneration != 0
	})
	return saved
}

type parentWaitWorker struct {
	launch store.SavedTaskLaunch
	shim   *shim
	prompt shimwire.Prompt
}

func (r *parentWaitRig) startTask(issue, id string) parentWaitWorker {
	r.t.Helper()
	saved := r.taskLaunch(issue, id)
	testwait.Eventually(r.t, "the spawn of task "+id+" of "+issue, func() bool {
		return slices.ContainsFunc(r.rt.CallsOf("Spawn"), func(call fake.Call) bool { return call.Spec.Claim == saved.Claim })
	})
	launch := lastLaunch(r.t, r.rt, saved.Claim)
	sh := dialShim(r.t, r.built.address, launch.BootToken)
	session, secret := registerLaunch(r.t, r.d, launch)
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: saved.Claim, SessionID: session, Secret: secret, Generation: launch.Generation,
	}, false); status != http.StatusNoContent {
		r.t.Fatalf("ready task %s of %s = %d %s", id, issue, status, body)
	}
	prompt := sh.prompt()
	sh.send(shimwire.Response{ID: prompt.ID, Command: shimwire.TypePrompt, Success: true})
	sh.send(shimwire.AgentStart{DeliveryID: prompt.DeliveryID})
	r.claimIn(saved.Claim, supervise.StateWorking, "task "+id+" of "+issue+" working")
	saved.Session = session
	return parentWaitWorker{launch: saved, shim: sh, prompt: prompt}
}

func (r *parentWaitRig) claimIn(token claim.Token, state supervise.ClaimState, what string) {
	r.t.Helper()
	testwait.Eventually(r.t, what, func() bool {
		c, found, err := r.built.store.ReadClaim(r.t.Context(), token)
		if err != nil {
			r.t.Fatal(err)
		}
		return found && c.State == state
	})
}

type parentWaitSlot struct {
	index    int
	admitted time.Time
	writer   string
	released bool
}

func (r *parentWaitRig) readSlot(issue string) (parentWaitSlot, bool) {
	r.t.Helper()
	slot, err := store.ReadOnly(r.t.Context(), r.built.store.Pool(), "read the admission slot", func(ctx context.Context, tx pgx.Tx) (parentWaitSlot, error) {
		var slot parentWaitSlot
		err := tx.QueryRow(ctx, `select s.index, s.admitted_at, s.xmin::text, i.released_for_wait_at is not null
			from slots s join issues i on i.key = s.issue where s.issue = $1`, issue).Scan(&slot.index, &slot.admitted, &slot.writer, &slot.released)
		return slot, err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return parentWaitSlot{}, false
	}
	if err != nil {
		r.t.Fatalf("read the slot of %s: %v", issue, err)
	}
	return slot, true
}

func (r *parentWaitRig) slotted(issue string) bool {
	r.t.Helper()
	_, found := r.readSlot(issue)
	return found
}

func (r *parentWaitRig) slotOf(issue, what string) parentWaitSlot {
	r.t.Helper()
	var slot parentWaitSlot
	testwait.Eventually(r.t, what, func() bool {
		var found bool
		slot, found = r.readSlot(issue)
		return found
	})
	if slot.released {
		r.t.Fatalf("%s: %s holds slot %d marked released for a wait", what, issue, slot.index)
	}
	return slot
}

func (r *parentWaitRig) sameSlot(issue string, want parentWaitSlot, when string) {
	r.t.Helper()
	got, found := r.readSlot(issue)
	if !found || got != want {
		r.t.Fatalf("%s %s holds slot %+v (held %t), want its original slot row %+v: one grant held across the wait", when, issue, got, found, want)
	}
}

func (r *parentWaitRig) sameGrants(issue string, want []string, when string) {
	r.t.Helper()
	if got := r.grants.distinct(issue); !slices.Equal(got, want) {
		r.t.Fatalf("%s %s holds admission grants %v, want only its first grant %v", when, issue, got, want)
	}
}

func (r *parentWaitRig) othersHoldNothing(when string, issues ...string) {
	r.t.Helper()
	state := r.d.state()
	for _, issue := range issues {
		slot, found := r.readSlot(issue)
		if found || len(r.grants.distinct(issue)) != 0 || slices.Contains(state.Admission.Active, issue) {
			r.t.Fatalf("%s %s holds slot %+v (held %t), admission grants %v, admission.active %v: want no slot and no grant while P1 waits",
				when, issue, slot, found, r.grants.distinct(issue), state.Admission.Active)
		}
	}
}

// onlyChildHolds waits for the published pass of the issue's check to stand, so that nothing but
// its open child holds its verified close.
func (r *parentWaitRig) onlyChildHolds(issue, child string) {
	r.t.Helper()
	var last string
	if !testwait.Holds(2*time.Minute, 200*time.Millisecond, func() bool {
		status, answer := dispatchAnswerWith(r.t, r.board.base, http.MethodGet, "/api/v2/issues/"+issue+"/close", nil, signedInAsThePerson)
		last = fmt.Sprintf("%d %s", status, answer)
		var state struct {
			State    string `json:"state"`
			Blockers []struct {
				Rule string   `json:"rule"`
				Keys []string `json:"keys"`
			} `json:"blockers"`
		}
		return status == http.StatusOK && json.Unmarshal(answer, &state) == nil && state.State == "open" &&
			!slices.ContainsFunc(state.Blockers, func(blocker struct {
				Rule string   `json:"rule"`
				Keys []string `json:"keys"`
			}) bool {
				return blocker.Rule != "CLOSE_CHILD_OPEN" || !slices.Equal(blocker.Keys, []string{child})
			})
	}) {
		r.t.Fatalf("the close of %s reads %s, want it open with no blocker but its child %s once its check's pass stands", issue, last, child)
	}
}

func (r *parentWaitRig) taskWait(id string) (report.TaskWait, int) {
	r.t.Helper()
	snapshot, err := r.client.WorkflowSnapshot(r.t.Context(), r.p1)
	if err != nil {
		r.t.Fatalf("read the workflow of %s: %v", r.p1, err)
	}
	var found report.TaskWait
	for _, wait := range snapshot.TaskWaits() {
		if wait.ID == id {
			found = wait
		}
	}
	return found, len(snapshot.TaskWaits())
}

func (r *parentWaitRig) waitStands(id string, launch store.SavedTaskLaunch, session string) {
	r.t.Helper()
	wait, _ := r.taskWait(id)
	if wait.ID != id || !wait.Current || wait.EndedAt != nil || wait.Attempt != launch.Attempt || wait.Launch != launch.Launch || wait.Session != session {
		r.t.Fatalf("Dispatch's record of P1's wait %s is %+v, want it current on attempt %s launch %d in session %s", id, wait, launch.Attempt, launch.Launch, session)
	}
}

func (r *parentWaitRig) waitEnded(id string) {
	r.t.Helper()
	var wait report.TaskWait
	var count int
	testwait.Eventually(r.t, "Dispatch to end P1's wait "+id, func() bool {
		wait, count = r.taskWait(id)
		return wait.ID == id && wait.EndedAt != nil && !wait.Current
	})
	if count != 1 {
		r.t.Fatalf("P1 has %d declared waits, want only %s", count, id)
	}
}

func (r *parentWaitRig) deadlineMessage(waitID string, wakeAt time.Time) parentWaitSend {
	r.t.Helper()
	var messages []parentWaitSend
	testwait.WithinPolling(r.t, time.Until(wakeAt)+30*time.Second, 100*time.Millisecond, "the deadline of P1's wait "+waitID, func() bool {
		messages = r.messagesNaming(waitID)
		return len(messages) > 0
	})
	if len(messages) != 1 || messages[0].at.Before(wakeAt) {
		r.t.Fatalf("the deadline of %s was sent as %+v, want one message at or after %s", waitID, messages, wakeAt)
	}
	return messages[0]
}

func (r *parentWaitRig) messagesNaming(waitID string) []parentWaitSend {
	return r.sent.naming(waitID)
}

func (r *parentWaitRig) noControllerCopy(waitID, when string) {
	r.t.Helper()
	controller := claim.ControllerToken(r.cfg.Project)
	for _, published := range r.listen.acceptedOn(notify.RoleTopicPrefix + string(controller)) {
		if strings.Contains(published.Message, waitID) || strings.Contains(published.Payload, waitID) {
			r.t.Fatalf("%s the controller's topic carried P1's deadline %s: %+v", when, waitID, published)
		}
	}
}

func (r *parentWaitRig) sameArchitect(architect parentWaitArchitect, launches int, when string) {
	r.t.Helper()
	c, found, err := r.built.store.ReadClaim(r.t.Context(), architect.token)
	if err != nil || !found || c.Session != architect.session || c.Generation != architect.generation {
		r.t.Fatalf("%s P1's architect claim is %+v (found %t, %v), want session %s at generation %d", when, c, found, err,
			architect.session, architect.generation)
	}
	if got := len(launchesOf(r.rt, architect.token)); got != launches {
		r.t.Fatalf("%s P1's architect was launched %d times, want %d: it wakes in the same session", when, got, launches)
	}
}

func (r *parentWaitRig) closeRoot(grant, reason string) {
	r.t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/roots/close",
		map[string]any{"grantId": grant, "issue": r.p1, "reason": reason}, false)
	if status != http.StatusOK {
		r.t.Fatalf("P1's architect asks to close %s = %d %s, want 200", r.p1, status, body)
	}
}

type parentWaitClose struct {
	raw         string
	State       string  `json:"state"`
	Disposition *string `json:"disposition"`
	Request     *struct {
		RequestID string  `json:"request_id"`
		Outcome   string  `json:"outcome"`
		Code      *string `json:"code"`
		Reason    string  `json:"reason"`
		Actor     struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		} `json:"actor"`
	} `json:"request"`
}

// closeAnswer waits for Dispatch to answer a close request of the issue other than the one named
// before, and returns its close state with that answer.
func (r *parentWaitRig) closeAnswer(issue, before string) parentWaitClose {
	r.t.Helper()
	var close parentWaitClose
	var last string
	testwait.Eventually(r.t, "Dispatch to answer a new close request of "+issue, func() bool {
		status, answer := dispatchAnswerWith(r.t, r.board.base, http.MethodGet, "/api/v2/issues/"+issue+"/close", nil, signedInAsThePerson)
		last = fmt.Sprintf("%d %s", status, answer)
		close = parentWaitClose{}
		return status == http.StatusOK && json.Unmarshal(answer, &close) == nil && close.Request != nil && close.Request.RequestID != before
	})
	r.t.Logf("Dispatch's close of %s: %s", issue, last)
	close.raw = last
	return close
}

type parentWaitSend struct {
	request listenerwire.SendRequest
	at      time.Time
}

type parentWaitSends struct {
	mu   sync.Mutex
	sent []parentWaitSend
}

func (s *parentWaitSends) add(message listenerwire.SendRequest) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, parentWaitSend{request: message, at: time.Now()})
}

func (s *parentWaitSends) naming(text string) []parentWaitSend {
	s.mu.Lock()
	defer s.mu.Unlock()
	var found []parentWaitSend
	for _, sent := range s.sent {
		if strings.Contains(sent.request.Message, text) {
			found = append(found, sent)
		}
	}
	return found
}

type parentWaitGrants struct {
	mu      sync.Mutex
	byIssue map[string][]string
}

// distinct is the issue's admission grants: one idempotency key per grant, however often the
// daemon retried the request that carries it.
func (g *parentWaitGrants) distinct(issue string) []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	var keys []string
	for _, key := range g.byIssue[issue] {
		if !slices.Contains(keys, key) {
			keys = append(keys, key)
		}
	}
	return keys
}

// observe records the idempotency key of each admission check the daemon asks Dispatch for.
func (g *parentWaitGrants) observe(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if issue, ok := strings.CutPrefix(r.URL.Path, "/api/v1/issues/"); ok && r.Method == http.MethodPatch && !strings.Contains(issue, "/") {
			body, err := io.ReadAll(r.Body)
			r.Body.Close()
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			var patch struct {
				CheckAdmission bool `json:"check_admission"`
			}
			if json.Unmarshal(body, &patch) == nil && patch.CheckAdmission {
				g.mu.Lock()
				g.byIssue[issue] = append(g.byIssue[issue], r.Header.Get(dispatch.IdempotencyKeyHeader))
				g.mu.Unlock()
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		next.ServeHTTP(w, r)
	})
}

// parentWaitGitHub answers the repository reads of the daemon and of Dispatch: the default branch
// head parentWaitHead, the commit itself, no pull requests of it, and a comparison that finds it on
// the default branch, which a default-branch check's pass needs.
func parentWaitGitHub(t *testing.T) string {
	t.Helper()
	return headGitHub(t, "parent-wait-app", parentWaitHead)
}

// headGitHub is a GitHub stand-in for scratch Dispatch whose repositories have main at head. It answers the
// app and installation reads, each repository, main's branch, ref and tree, a ref write, and the commit,
// commit-pulls and compare reads of head.
func headGitHub(t *testing.T, app, head string) string {
	t.Helper()
	return githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/installations/1":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "account": map[string]string{"login": "acme"}, "permissions": parentWaitReads})
			return
		case "/app":
			_, _ = io.WriteString(w, `{"id":1,"slug":"`+app+`"}`)
			return
		case "/app/hook/deliveries":
			_, _ = io.WriteString(w, `[]`)
			return
		case "/app/installations":
			_, _ = io.WriteString(w, `[{"id":1,"account":{"login":"acme"}}]`)
			return
		case "/installation/repositories":
			_, _ = io.WriteString(w, `{"total_count":1,"repositories":[{"full_name":"`+liveRepo+`"}]}`)
			return
		case "/app/installations/1/access_tokens":
			w.WriteHeader(http.StatusCreated)
			mintedToken(w, app+"-token", parentWaitReads)
			return
		}
		rest, isRepository := strings.CutPrefix(r.URL.Path, "/repos/")
		parts := strings.SplitN(rest, "/", 3)
		if !isRepository || len(parts) < 2 {
			t.Logf("the GitHub stand-in answered 404 to %s %s", r.Method, r.URL.Path)
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		owner, name := parts[0], parts[1]
		tail := ""
		if len(parts) == 3 {
			tail = parts[2]
		}
		switch {
		case r.Method == http.MethodGet && tail == "installation":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "account": map[string]string{"login": owner}, "permissions": parentWaitReads})
		case r.Method == http.MethodGet && tail == "branches/main":
			_, _ = io.WriteString(w, `{"name":"main","commit":{"sha":"`+head+`"}}`)
		case r.Method == http.MethodGet && tail == "":
			_, _ = io.WriteString(w, `{"full_name":"`+owner+"/"+name+`","default_branch":"main"}`)
		case r.Method == http.MethodGet && tail == "git/ref/heads/main":
			_, _ = io.WriteString(w, `{"ref":"refs/heads/main","object":{"sha":"`+head+`","type":"commit"}}`)
		case r.Method == http.MethodGet && tail == "git/trees/"+head:
			_, _ = io.WriteString(w, `{"sha":"`+head+`","tree":[],"truncated":false}`)
		case r.Method == http.MethodPost && tail == "git/refs":
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"ref":"refs/heads/legion","object":{"sha":"`+head+`"}}`)
		case r.Method == http.MethodGet && (tail == "commits/"+head || tail == "commits/main"):
			if r.Header.Get("Accept") == "application/vnd.github.sha" {
				_, _ = io.WriteString(w, head)
				return
			}
			_, _ = io.WriteString(w, `{"sha":"`+head+`"}`)
		case r.Method == http.MethodGet && tail == "commits/"+head+"/pulls":
			_, _ = io.WriteString(w, `[]`)
		case r.Method == http.MethodGet && strings.HasPrefix(tail, "compare/"):
			_, _ = io.WriteString(w, `{"status":"identical","ahead_by":0,"behind_by":0,"total_commits":0,"commits":[],`+
				`"base_commit":{"sha":"`+head+`"},"merge_base_commit":{"sha":"`+head+`"}}`)
		default:
			t.Logf("the GitHub stand-in answered 404 to %s %s", r.Method, r.URL.Path)
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
		}
	}})
}

var parentWaitReads = map[string]string{"contents": "read", "metadata": "read", "pull_requests": "read", "checks": "read"}
