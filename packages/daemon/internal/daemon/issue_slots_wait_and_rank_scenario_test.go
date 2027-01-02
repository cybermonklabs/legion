package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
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

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestIssueSlotsStayWithWaitingParentsAndFollowTheCommittedRank drives one daemon against a real Dispatch in each
// part, with the controlled runtime, a test front that sees and can hold each admission check the daemon sends
// Dispatch, and triggers that count each slot and reservation the daemon writes.
//
// In the first part the project has one slot. The first parent takes it with one reservation and one grant, and its
// architect declares a wait on the parent's owner task. Then the parent's child and another parent enter the line
// and get nothing; the wait's time comes and reaches the same architect session, and the parent still holds the same
// slot row and its one grant. The parent closes once its child is done, and only then does the second parent get a
// grant and the slot.
//
// In the second part the project has two slots, held by two parents whose tasks run in separate sessions. Both
// declare waits and wake one after the other; each keeps its own slot row and grant. Then slots free one at a time
// for unrelated issues that Dispatch created before both parents and the first parent's child: with no rank the
// oldest wins. Then the test front answers the daemon's reads of the order at Dispatch's current revision with the
// child first, and holds the admission checks. Once the daemon has read that made-up order, the test edits the reserved
// issue, Dispatch refuses its held grant, and the slot goes to the next issue by creation order, not to the child. That
// reserved issue keeps the slot while its grant is unanswered and Dispatch commits the child first; at the next free
// slot the child, now first in Dispatch's committed order, wins over an older unrelated issue.
func TestIssueSlotsStayWithWaitingParentsAndFollowTheCommittedRank(t *testing.T) {
	t.Parallel()
	t.Run("one slot stays with a parent across its architect's wait until the parent closes", func(t *testing.T) {
		t.Parallel()
		islotOneSlot(t)
	})
	t.Run("two waking parents keep their slots and each freed slot follows only the committed rank", func(t *testing.T) {
		t.Parallel()
		islotTwoParentsAndRank(t)
	})
}

func islotOneSlot(t *testing.T) {
	r := newIslotRig(t, 1, "One slot and a waiting parent")
	p1 := createBlockersIssue(t, r.board.base, r.cfg.Project, "Parent in the only slot", "", nil)
	c1 := createBlockersIssue(t, r.board.base, r.cfg.Project, "Child the parent waits for", p1, nil)
	p2 := createBlockersIssue(t, r.board.base, r.cfg.Project, "Second parent in the line", "", nil)
	r.p1, r.c1, r.p2 = p1, c1, p2
	r.status(c1, "triage")
	r.status(p2, "triage")
	r.verification(p1, "parent-done")
	r.plan(p1,
		dispatch.WorkflowTask{ID: "own", Role: "planner", Type: "planning", Agent: "planner", Needs: []string{}, Merges: new(false)},
		dispatch.WorkflowTask{ID: "child", ChildIssue: c1, Role: "implementer", Type: "implementation", Needs: []string{}, Merges: new(false)},
		dispatch.WorkflowTask{ID: "accept", Role: "acceptance", Agent: "owner", Needs: []string{"own"}, Merges: new(false)})
	r.boot()

	r.status(p1, "todo")
	architect := r.answerArchitect(p1)
	own := r.startTask(p1, "own")
	receipt, err := r.client.SubmitRunReport(t.Context(), p1, own.launch.Attempt, report.Submission{
		Launch: own.launch.Launch, BindingID: own.launch.BindingID, Session: own.launch.Session,
		Facts: report.Facts{Summary: "The parent's own work is delivered.", Body: `{"note":"The parent's own work is complete."}`},
	})
	if err != nil || !receipt.ForLaunch(p1, own.launch.Attempt, own.launch.Launch, own.launch.Session) {
		t.Fatalf("report the parent's own work: receipt %+v, error %v", receipt, err)
	}
	own.shim.send(shimwire.AgentEnd{})
	own.shim.send(shimwire.PromptResult{ID: own.prompt.ID, AgentInvoked: true})
	accept := r.taskLaunch(p1, "accept")
	if accept.Claim != architect.token {
		t.Fatalf("the parent's owner task runs on claim %s, want its architect's claim %s", accept.Claim, architect.token)
	}
	prompt := architect.shim.prompt()
	architect.shim.send(shimwire.Response{ID: prompt.ID, Command: shimwire.TypePrompt, Success: true})
	architect.shim.send(shimwire.AgentStart{DeliveryID: prompt.DeliveryID})
	r.claimIn(architect.token, supervise.StateWorking, "the parent's architect working on the owner task")
	slot := r.slotOf(p1, "the parent's slot")
	grants := r.grants.distinct(p1)
	if len(grants) != 1 || len(r.slotRows()) != 1 {
		t.Fatalf("the parent %s holds slot %+v with admission grants %v beside slots %+v, want the only slot with exactly one grant",
			p1, slot, grants, r.slotRows())
	}
	if got := r.writesOf(p1); got != (islotWrites{slots: 1, reservations: 1}) {
		t.Fatalf("the daemon wrote %+v for the parent %s, want one reservation that became one slot row", got, p1)
	}
	launches := len(launchesOf(r.rt, architect.token))
	r.mark("the parent in the only slot with one reservation and one grant")

	r.timers.hold(p1, record.OutboxKindWaitDue)
	wakeAt := time.Now().UTC().Truncate(time.Second)
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/wait", api.WaitRequest{
		ClaimToken: architect.token, SessionID: architect.session, Secret: architect.secret,
		WaitingOn: "child " + c1 + " to close", WakeAt: wakeAt.Format(time.RFC3339),
	}, false)
	var declared api.WaitResponse
	if err := json.Unmarshal(body, &declared); status != http.StatusOK || err != nil || declared.Wait == nil ||
		declared.Wait.TaskAttempt != accept.Attempt || declared.Wait.TaskLaunch != accept.Launch || !declared.Wait.WakeAt.Equal(wakeAt) {
		t.Fatalf("the architect declares its wait for %s = %d %s (%v), want 200 naming the owner task's attempt %s and launch %d",
			c1, status, body, err, accept.Attempt, accept.Launch)
	}
	waitID := declared.Wait.ID
	architect.shim.send(shimwire.AgentEnd{})
	architect.shim.send(shimwire.PromptResult{ID: prompt.ID, AgentInvoked: true})
	r.waitStands(waitID, accept, architect.session)
	r.eligible()
	r.lineUp()
	keeps := func(when string) {
		t.Helper()
		r.sameSlot(p1, slot, when)
		r.sameGrants(p1, grants, when)
		if got := r.writesOf(p1); got != (islotWrites{slots: 1, reservations: 1}) {
			t.Fatalf("%s the daemon wrote %+v for the parent %s, want only its first reservation and slot row: a second grant", when, got, p1)
		}
		r.othersHoldNothing(when, c1, p2)
		for _, other := range []string{c1, p2} {
			if got := r.writesOf(other); got != (islotWrites{}) {
				t.Fatalf("%s the daemon wrote %+v for %s while the parent holds the only slot, want no reservation and no slot", when, got, other)
			}
		}
	}
	keeps("while the architect waits with the parent's child and another parent in the line")
	if len(r.messagesNaming(waitID)) != 0 {
		t.Fatalf("the time of wait %s reached the architect while the test still held it", waitID)
	}
	r.mark("the wait declared with the parent's child and another parent in the line")

	r.timers.releaseKind(p1, record.OutboxKindWaitDue)
	deadline := r.deadlineMessage(waitID, wakeAt)
	if deadline.request.TargetSession != architect.session || deadline.request.Handoff == nil || *deadline.request.Handoff {
		t.Fatalf("the time of wait %s went to %+v, want a live-only message to the architect's session %s", waitID, deadline.request, architect.session)
	}
	r.noControllerCopy(waitID, "after the wake")
	r.waitEnded(waitID)
	r.sameArchitect(architect, launches, "after the wake")
	keeps("after the parent's architect woke")
	r.statuses("after the wake", map[string]string{p1: "in_progress", c1: "todo", p2: "todo"})
	r.mark("the parent woke in its slot")

	r.passCheck(p1, "parent-done")
	r.onlyChildHolds(p1, c1)
	keeps("once only the open child holds the parent's close")
	r.status(c1, "done")
	grant := sessionGrants(t, r.d, architect.session, architect.secret, p1)
	r.closeRoot(grant(), "the parent's child is closed and its check passes")
	closed := r.closeAnswer(p1, "")
	if closed.Request.Outcome != "closed" || closed.State != "closed" {
		t.Fatalf("Dispatch answered the parent's close once its child %s was done with %s, want a committed close", c1, closed.raw)
	}
	testwait.Eventually(t, "the second parent "+p2+" to take the slot the closed parent freed", func() bool {
		return r.slotted(p2) && len(r.grants.distinct(p2)) == 1
	})
	if got := r.writesOf(p2); got.reservations != 1 || got.slots != 1 {
		t.Fatalf("the second parent %s reached the freed slot with %+v, want one reservation and one slot row", p2, got)
	}
	r.sameGrants(p1, grants, "after the parent closed")
	r.mark("the second parent in the slot the parent's close freed")
}

func islotTwoParentsAndRank(t *testing.T) {
	r := newIslotRig(t, 2, "Two waiting parents and a ranked slot")
	create := func(title, parent string) string {
		t.Helper()
		return createBlockersIssue(t, r.board.base, r.cfg.Project, title, parent, nil)
	}
	unrelated := []string{create("Oldest unrelated issue", ""), create("Middle unrelated issue", ""), create("Newest unrelated issue", "")}
	first := create("First parent in a slot", "")
	second := create("Second parent in a slot", "")
	child := create("The first parent's ranked child", first)
	secondChild := create("The second parent's child", second)
	for _, key := range append([]string{child, secondChild}, unrelated...) {
		r.status(key, "triage")
	}
	check := dispatch.WorkflowTask{ID: "check", Role: "tester", Type: "testing", Agent: "tester", Needs: []string{}, Merges: new(false)}
	r.plan(first, check, dispatch.WorkflowTask{ID: "child", ChildIssue: child, Role: "implementer", Type: "implementation",
		Needs: []string{}, Merges: new(false)})
	r.plan(second, check, dispatch.WorkflowTask{ID: "child", ChildIssue: secondChild, Role: "implementer", Type: "implementation",
		Needs: []string{"check"}, Merges: new(false)})
	for _, key := range append([]string{child}, unrelated...) {
		r.plan(key, check)
	}
	r.boot()

	parents := [2]*islotParent{{issue: first, reason: "the first parent's check result"}, {issue: second, reason: "the second parent's check result"}}
	for _, p := range parents {
		r.status(p.issue, "todo")
	}
	for _, p := range parents {
		worker, sh, prompt := startWaitingParentWorker(t, r.client, r.d, r.built, r.rt, p.issue, "check")
		p.waits = &acceptedTaskWaits{t: t, d: r.d, client: r.client, pool: r.pool, issue: p.issue, workers: map[string]waitWorker{"check": worker}}
		p.shim, p.promptID = sh, prompt.ID
	}
	a, b := parents[0].waits.workers["check"].launch, parents[1].waits.workers["check"].launch
	if a.Session == b.Session || a.Claim == b.Claim || a.TaskLaunch == b.TaskLaunch {
		t.Fatalf("the two parents' tasks are not held by separate workers: %+v and %+v", a, b)
	}
	original := r.slotRows()
	if len(original) != 2 || original[first].index == original[second].index {
		t.Fatalf("the two parents hold slots %+v, want one slot each", original)
	}
	grants := map[string][]string{}
	for _, p := range parents {
		if grants[p.issue] = r.grants.distinct(p.issue); len(grants[p.issue]) != 1 {
			t.Fatalf("the parent %s holds admission grants %v, want exactly one", p.issue, grants[p.issue])
		}
		if got := r.writesOf(p.issue); got != (islotWrites{slots: 1, reservations: 1}) {
			t.Fatalf("the daemon wrote %+v for the parent %s, want one reservation that became one slot row", got, p.issue)
		}
	}
	waiting := unrelated[0]
	r.todo(waiting)
	retained := func(when string, others ...string) {
		t.Helper()
		if got := r.slotRows(); !maps.Equal(got, original) {
			t.Fatalf("%s the slots are %+v, want its original slot row for each parent in %+v: one grant held across the wait", when, got, original)
		}
		for _, p := range parents {
			r.sameGrants(p.issue, grants[p.issue], when)
			if got := r.writesOf(p.issue); got != (islotWrites{slots: 1, reservations: 1}) {
				t.Fatalf("%s the daemon wrote %+v for the parent %s, want only its first reservation and slot row: a second grant", when, got, p.issue)
			}
		}
		r.nothingFor(when, others...)
	}
	retained("before either parent declared its wait", waiting)
	r.mark("two parents in the two slots and an unrelated issue in the line")

	past := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Minute)
	for _, p := range parents {
		r.timers.hold(p.issue, record.OutboxKindWaitDue)
		p.wait = p.waits.declare("check", p.reason, past)
		p.shim.send(shimwire.AgentEnd{})
		p.shim.send(shimwire.PromptResult{ID: p.promptID, AgentInvoked: true})
	}
	for _, p := range parents {
		bound := p.waits.workers["check"].launch
		testwait.Eventually(t, "the session of "+p.issue+" to wait between turns", func() bool {
			worker, found, err := r.built.store.ReadClaim(t.Context(), bound.Claim)
			if err != nil {
				t.Fatal(err)
			}
			return found && worker.Session == bound.Session && worker.Generation == bound.ProcessGeneration && worker.State == supervise.StateIdle
		})
		p.waits.standing(p.wait)
	}
	retained("while both waits stand", waiting)
	for i, p := range parents {
		r.timers.releaseKind(p.issue, record.OutboxKindWaitDue)
		message := r.wakeOf(p.wait.ID)
		if message.request.TargetSession != p.wait.Session || !strings.Contains(message.request.Message, p.reason) ||
			message.request.Handoff == nil || *message.request.Handoff {
			t.Fatalf("the wake of %s was %+v, want wait %s delivered to its own session %s", p.issue, message.request, p.wait.ID, p.wait.Session)
		}
		p.waits.ended(p.wait, "deadline")
		p.waits.timerFinished(p.wait)
		if i == 0 {
			parents[1].waits.standing(parents[1].wait)
		}
		bound := p.waits.workers["check"].launch
		view := readTypedPlan(t, r.client, p.issue)
		var attempts []dispatch.WorkflowAttempt
		for _, attempt := range view.Attempts {
			if attempt.TaskKey == bound.Task {
				attempts = append(attempts, attempt)
			}
		}
		if len(attempts) != 1 || attempts[0].ID != bound.Attempt || !attempts[0].Current || len(attempts[0].Launches) != 1 ||
			attempts[0].Launches[0].Number != bound.Launch || attempts[0].Launches[0].Session != bound.Session || attempts[0].Launches[0].Retired {
			t.Fatalf("the wake of %s left attempts %+v, want attempt %s with launch %d in session %s", p.issue, attempts, bound.Attempt,
				bound.Launch, bound.Session)
		}
		held, err := store.TaskDeliveryHeld(t.Context(), r.built.store.Pool(), bound.TaskLaunch, bound.TaskLaunchProof,
			bound.Claim, bound.ProcessGeneration, bound.Session)
		if err != nil || !held {
			t.Fatalf("the launch of %s lost its live session when it woke: held %t, error %v", p.issue, held, err)
		}
		retained("after "+p.issue+" woke", waiting)
		r.mark("the parent " + p.issue + " woke in its own slot")
	}

	candidates := append(slices.Clone(unrelated), child)
	for _, key := range candidates[1:] {
		r.todo(key)
	}
	retained("with the unrelated issues and the child in the line", candidates...)
	order := r.realOrder()
	if !islotBefore(order.Keys, unrelated[0], child) || !islotBefore(order.Keys, unrelated[1], child) || !islotBefore(order.Keys, unrelated[2], child) {
		t.Fatalf("Dispatch's committed order with no rank is %v, want each unrelated issue before the newer child %s", order.Keys, child)
	}

	freed := original[second].index
	r.status(second, "backlog")
	r.takes(unrelated[0], freed, "with no rank, where creation order puts the oldest unrelated issue first", candidates[1:]...)
	r.mark("with no rank the oldest unrelated issue took the freed slot")

	uncommitted := "with an order Dispatch did not commit that puts the child first"
	for _, key := range []string{unrelated[1], unrelated[2], child} {
		r.front.holdCheck(key)
	}
	r.front.distort(child)
	freed = r.slotRows()[unrelated[0]].index
	r.status(unrelated[0], "backlog")
	r.reservedAlone(unrelated[1], uncommitted, child, unrelated[2])
	r.front.awaitHeld(t, unrelated[1])
	nudges := 0
	served := r.front.awaitDistorted(t, func() {
		nudges++
		dispatchCall(t, r.board.base, http.MethodPatch, "/api/v1/issues/"+unrelated[2],
			map[string]any{"title": fmt.Sprintf("Newest unrelated issue, read %d", nudges)}, nil)
	})
	t.Logf("the test front answered %d reads of the committed order with %v before the slot was decided again", r.front.servedCount(), served.sent)
	dispatchCall(t, r.board.base, http.MethodPatch, "/api/v1/issues/"+unrelated[1], map[string]any{"title": "Middle unrelated issue, changed"}, nil)
	r.front.releaseCheck(unrelated[1])
	var decided []islotReservation
	testwait.Eventually(t, "the daemon to reserve the slot again once Dispatch refused the held grant of "+unrelated[1], func() bool {
		decided = r.reservations()
		return len(decided) != 0 && !slices.ContainsFunc(decided, func(got islotReservation) bool { return got.issue == unrelated[1] })
	})
	if len(decided) != 1 || decided[0].issue != unrelated[2] {
		t.Fatalf("%s the one free slot was reserved for %+v, want %s alone", uncommitted, decided, unrelated[2])
	}
	reserved := decided[0]
	r.front.awaitHeld(t, unrelated[2])
	r.nothingFor(uncommitted, child)
	if r.slotted(unrelated[1]) {
		t.Fatalf("%s %s holds a slot after Dispatch refused its grant, want none", uncommitted, unrelated[1])
	}
	r.storedKeeps(served, 2*time.Second)
	r.front.distort("")
	r.mark("an order Dispatch did not commit changed nothing and the reserved issue's grant is held")

	dispatchCall(t, r.board.base, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"rank": map[string]string{"before": unrelated[1]}}, nil)
	testwait.Eventually(t, "the daemon to take Dispatch's committed order that puts the child "+child+" first", func() bool {
		_, keys, _ := r.storedOrder(t.Context())
		return islotBefore(keys, child, unrelated[1]) && islotBefore(keys, child, unrelated[2])
	})
	if testwait.Holds(1500*time.Millisecond, 100*time.Millisecond, func() bool {
		got := r.reservations()
		return len(got) != 1 || got[0] != reserved || r.slotted(unrelated[2]) || r.slotted(child) || len(r.grants.distinct(child)) != 0
	}) {
		t.Fatalf("while Dispatch had not answered the grant of %s, its reservation %+v did not hold the slot: reservations %+v, %s slotted %t, %s slotted %t with grants %v",
			unrelated[2], reserved, r.reservations(), unrelated[2], r.slotted(unrelated[2]), child, r.slotted(child), r.grants.distinct(child))
	}
	r.front.releaseCheck(unrelated[2])
	r.takes(unrelated[2], freed, "once Dispatch answered the held grant", child)
	r.mark("the reserved issue kept the slot until Dispatch answered its grant")

	freed = r.slotRows()[unrelated[2]].index
	r.front.releaseCheck(child)
	r.status(unrelated[2], "backlog")
	r.takes(child, freed, "with Dispatch's committed rank that puts the newer child first")
	if got := r.writesOf(unrelated[1]); r.slotted(unrelated[1]) || got.slots != 0 {
		t.Fatalf("with Dispatch's committed rank that puts the newer child first the older %s took a slot (writes %+v), want the child alone", unrelated[1], got)
	}
	if got := r.slotRows()[first]; got != original[first] {
		t.Fatalf("the first parent %s holds slot %+v after the ranked slots, want its original slot row %+v: one grant held across the wait",
			first, got, original[first])
	}
	r.mark("with the committed rank the child took the freed slot")
}

type islotParent struct {
	issue, reason string
	waits         *acceptedTaskWaits
	shim          *shim
	promptID      string
	wait          report.TaskWait
}

type islotRig struct {
	*parentWaitRig
	github string
	direct *dispatch.HTTPClient
	pool   *store.Pool
	timers *outboxHold
	front  *islotFront
}

func newIslotRig(t *testing.T, capacity int, name string) *islotRig {
	t.Helper()
	began := time.Now()
	natsURL := testnats.URL(t)
	github := parentWaitGitHub(t)
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, github: github})
	cfg := workflowConfigOn(t, natsURL, func(*testing.T, string) string { return board.base })
	cfg.AdmissionCap = capacity
	cfg.Gates.Design = config.DesignGateOff.Steps()
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(board.token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := &islotRig{
		parentWaitRig: &parentWaitRig{t: t, cfg: cfg, board: board, grants: &parentWaitGrants{byIssue: map[string][]string{}},
			sent: &parentWaitSends{}, listen: newNoticeListener(), began: began},
		github: github, timers: &outboxHold{}, front: &islotFront{},
	}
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
	front := httptest.NewServer(r.grants.observe(r.front.handler(httputil.NewSingleHostReverseProxy(origin))))
	t.Cleanup(front.Close)
	t.Cleanup(r.front.releaseAll)
	board.acceptProofsAt(front.URL)
	r.cfg.DispatchURL = front.URL
	dispatchCall(t, board.base, http.MethodPost, "/api/v2/projects", map[string]string{"key": cfg.Project, "name": name}, nil)
	dispatchCall(t, board.base, http.MethodPatch, "/api/v2/projects/"+cfg.Project, map[string]string{"default_repository": liveRepo}, nil)
	r.client = typedPlanDispatchClient(t, r.cfg)
	direct := r.cfg
	direct.DispatchURL = board.base
	r.direct = typedPlanDispatchClient(t, direct)
	return r
}

func (r *islotRig) boot() {
	t := r.t
	t.Helper()
	r.rt = fake.NewRuntime()
	r.rt.InPod = true
	r.built = &built{}
	o := fakeRuntime(r.rt, r.built)
	o.githubAPI, o.workflowTokens = r.github, &workflowTokenRecorder{}
	o.holdOutbox, o.outboxSweep = r.timers.holds, 100*time.Millisecond
	r.d = startDaemon(t, r.cfg, o)
	r.pool = observerPool(t, r.built.store.Pool())
	recordOutboxWrites(t, r.pool)
	if _, err := r.pool.Exec(t.Context(), `
		create table islot_writes (source text not null, issue text not null);
		create function islot_record_write() returns trigger language plpgsql as $$
		begin
			insert into islot_writes values (tg_table_name, new.issue);
			return null;
		end $$;
		create trigger islot_slot_write after insert or update on slots
			for each row execute function islot_record_write();
		create trigger islot_reservation_write after insert on admission_slot_reservations
			for each row execute function islot_record_write()`); err != nil {
		t.Fatalf("count the daemon's slot and reservation writes: %v", err)
	}
	r.front.readStored(r.storedOrder)
	r.mark("Dispatch and the daemon started")
}

type islotWrites struct{ slots, reservations int }

func (r *islotRig) writesOf(issue string) islotWrites {
	r.t.Helper()
	var got islotWrites
	if err := r.pool.QueryRow(r.t.Context(), `select count(*) filter (where source = 'slots'),
		count(*) filter (where source = 'admission_slot_reservations') from islot_writes where issue = $1`, issue).
		Scan(&got.slots, &got.reservations); err != nil {
		r.t.Fatal(err)
	}
	return got
}

type islotSlot struct {
	index    int
	admitted time.Time
	writer   string
	tuple    string
}

func (r *islotRig) slotRows() map[string]islotSlot {
	r.t.Helper()
	rows, err := r.pool.Query(r.t.Context(), `select issue, index, admitted_at, xmin::text, ctid::text from slots`)
	if err != nil {
		r.t.Fatal(err)
	}
	defer rows.Close()
	got := map[string]islotSlot{}
	for rows.Next() {
		var issue string
		var slot islotSlot
		if err := rows.Scan(&issue, &slot.index, &slot.admitted, &slot.writer, &slot.tuple); err != nil {
			r.t.Fatal(err)
		}
		slot.admitted = slot.admitted.UTC()
		got[issue] = slot
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return got
}

type islotReservation struct {
	issue string
	index int
}

func (r *islotRig) reservations() []islotReservation {
	r.t.Helper()
	rows, err := r.pool.Query(r.t.Context(), `select issue, slot_index from admission_slot_reservations order by slot_index, issue`)
	if err != nil {
		r.t.Fatal(err)
	}
	defer rows.Close()
	var got []islotReservation
	for rows.Next() {
		var reservation islotReservation
		if err := rows.Scan(&reservation.issue, &reservation.index); err != nil {
			r.t.Fatal(err)
		}
		got = append(got, reservation)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return got
}

func (r *islotRig) todo(key string) {
	r.t.Helper()
	r.status(key, "todo")
	view := readTypedPlan(r.t, r.client, key)
	if view.Status != "todo" || !view.Admission.Eligible {
		r.t.Fatalf("%s did not become eligible for a slot: status %s, admission %+v", key, view.Status, view.Admission)
	}
	testwait.Eventually(r.t, "the daemon to line up "+key, r.d.stateMeets(func(s api.State) bool {
		return slices.Contains(s.Admission.Waiting, key) || slices.Contains(s.Admission.Active, key)
	}))
}

func (r *islotRig) nothingFor(when string, issues ...string) {
	r.t.Helper()
	for _, issue := range issues {
		if got := r.writesOf(issue); got != (islotWrites{}) || len(r.grants.distinct(issue)) != 0 ||
			slices.ContainsFunc(r.rt.CallsOf("Spawn"), func(call fake.Call) bool { return call.Spec.Issue == issue }) {
			r.t.Fatalf("%s %s got a slot or reservation (%+v), admission grants %v, or a launch, want nothing until a slot is free for it",
				when, issue, got, r.grants.distinct(issue))
		}
	}
}

func (r *islotRig) takes(issue string, index int, when string, others ...string) {
	r.t.Helper()
	var last map[string]islotSlot
	if !testwait.Holds(30*time.Second, 100*time.Millisecond, func() bool {
		last = r.slotRows()
		slot, found := last[issue]
		return found && slot.index == index && len(r.grants.distinct(issue)) == 1 && len(r.reservations()) == 0 ||
			slices.ContainsFunc(others, func(other string) bool {
				return len(r.grants.distinct(other)) != 0 || r.writesOf(other) != (islotWrites{})
			})
	}) {
		r.t.Fatalf("%s %s did not take the freed slot %d: slots %+v, reservations %+v, grants %v", when, issue, index, last, r.reservations(), r.grants.distinct(issue))
	}
	for _, other := range others {
		if got := r.writesOf(other); got != (islotWrites{}) || len(r.grants.distinct(other)) != 0 {
			r.t.Fatalf("%s the one free slot went to %s (writes %+v, grants %v), want %s alone; slots %+v", when, other, got,
				r.grants.distinct(other), issue, r.slotRows())
		}
	}
	if got := r.writesOf(issue); got != (islotWrites{slots: 1, reservations: 1}) {
		r.t.Fatalf("%s %s took the freed slot with %+v, want one reservation and one slot row", when, issue, got)
	}
}

func (r *islotRig) reservedAlone(issue, when string, others ...string) islotReservation {
	r.t.Helper()
	var got []islotReservation
	testwait.Eventually(r.t, "the daemon to reserve the freed slot "+when, func() bool {
		got = r.reservations()
		return len(got) != 0
	})
	if len(got) != 1 || got[0].issue != issue {
		r.t.Fatalf("%s the one free slot was reserved for %+v, want %s alone", when, got, issue)
	}
	r.nothingFor(when, others...)
	return got[0]
}

func (r *islotRig) wakeOf(waitID string) parentWaitSend {
	r.t.Helper()
	testwait.Eventually(r.t, "the time of wait "+waitID+" to reach its session", func() bool { return len(r.messagesNaming(waitID)) > 0 })
	messages := r.messagesNaming(waitID)
	if len(messages) != 1 {
		r.t.Fatalf("the time of wait %s was sent %d times, want once: %+v", waitID, len(messages), messages)
	}
	return messages[0]
}

func (r *islotRig) realOrder() dispatch.RankOrder {
	r.t.Helper()
	order, err := r.direct.RankOrder(r.t.Context(), r.cfg.Project)
	if err != nil {
		r.t.Fatalf("read Dispatch's committed order: %v", err)
	}
	return order
}

func (r *islotRig) storedOrder(ctx context.Context) (int64, []string, bool) {
	var revision *int64
	var keys []string
	err := r.pool.QueryRow(ctx, `select (decision->'committed'->>'revision')::bigint,
		coalesce(array(select jsonb_array_elements_text(decision->'committed'->'keys')), '{}')
		from admission_rank where project = $1`, r.cfg.Project).Scan(&revision, &keys)
	if err != nil || revision == nil {
		return 0, nil, false
	}
	return *revision, keys, true
}

func (r *islotRig) storedKeeps(served islotServed, within time.Duration) {
	r.t.Helper()
	var revision int64
	var keys []string
	if testwait.Holds(within, 50*time.Millisecond, func() bool {
		var ok bool
		revision, keys, ok = r.storedOrder(r.t.Context())
		return ok && (revision == served.revision && !slices.Equal(keys, served.real) || slices.Equal(keys, served.sent))
	}) {
		r.t.Fatalf("the daemon took an order Dispatch did not commit: it holds %v at revision %d, want Dispatch's committed %v; the test front sent %v",
			keys, revision, served.real, served.sent)
	}
}

func islotBefore(keys []string, first, second string) bool {
	i, j := slices.Index(keys, first), slices.Index(keys, second)
	return i >= 0 && j >= 0 && i < j
}

type islotFront struct {
	mu     sync.Mutex
	holds  map[string]chan struct{}
	seen   map[string]int
	child  string
	stored func(context.Context) (int64, []string, bool)
	sticky *islotServed
	served []islotServed
}

type islotServed struct {
	revision   int64
	real, sent []string
}

func (f *islotFront) handler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/api/v2/projects/") && strings.HasSuffix(req.URL.Path, "/rank-order") {
			f.rankOrder(w, req, next)
			return
		}
		if issue, ok := strings.CutPrefix(req.URL.Path, "/api/v2/issues/"); ok && req.Method == http.MethodPatch && !strings.Contains(issue, "/") {
			f.mu.Lock()
			released, held := f.holds[issue]
			f.mu.Unlock()
			if held && islotChecksAdmission(req) {
				f.mu.Lock()
				if f.seen == nil {
					f.seen = map[string]int{}
				}
				f.seen[issue]++
				f.mu.Unlock()
				select {
				case <-released:
				case <-req.Context().Done():
					http.Error(w, "the test front held this admission check", http.StatusServiceUnavailable)
					return
				}
			}
		}
		next.ServeHTTP(w, req)
	})
}

func islotChecksAdmission(req *http.Request) bool {
	body, err := io.ReadAll(req.Body)
	req.Body.Close()
	req.Body = io.NopCloser(strings.NewReader(string(body)))
	var patch struct {
		CheckAdmission bool `json:"check_admission"`
	}
	return err == nil && json.Unmarshal(body, &patch) == nil && patch.CheckAdmission
}

func (f *islotFront) rankOrder(w http.ResponseWriter, req *http.Request, next http.Handler) {
	recorded := httptest.NewRecorder()
	next.ServeHTTP(recorded, req)
	answer := recorded.Body.Bytes()
	f.mu.Lock()
	child, stored, sticky := f.child, f.stored, f.sticky
	f.mu.Unlock()
	if child != "" && stored != nil && recorded.Code == http.StatusOK {
		var order map[string]any
		if json.Unmarshal(answer, &order) == nil {
			at, _ := order["revision"].(float64)
			revision := int64(at)
			var keys []string
			if listed, ok := order["keys"].([]any); ok {
				for _, key := range listed {
					if key, ok := key.(string); ok {
						keys = append(keys, key)
					}
				}
			}
			var sent []string
			if sticky != nil && sticky.revision == revision && slices.Equal(sticky.real, keys) {
				sent = sticky.sent
			} else if held, holds, ok := stored(req.Context()); ok && held == revision && slices.Equal(holds, keys) && len(keys) > 1 &&
				keys[0] != child && slices.Contains(keys, child) {
				sent = append([]string{child}, slices.DeleteFunc(slices.Clone(keys), func(key string) bool { return key == child })...)
			}
			if sent != nil {
				order["keys"] = sent
				if encoded, err := json.Marshal(order); err == nil {
					answer = encoded
					served := islotServed{revision: revision, real: keys, sent: sent}
					f.mu.Lock()
					if f.child == child {
						f.sticky = &served
					}
					f.served = append(f.served, served)
					f.mu.Unlock()
				}
			}
		}
	}
	for name, values := range recorded.Header() {
		if name != "Content-Length" {
			w.Header()[name] = values
		}
	}
	w.WriteHeader(recorded.Code)
	_, _ = w.Write(answer)
}

func (f *islotFront) readStored(stored func(context.Context) (int64, []string, bool)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stored = stored
}

func (f *islotFront) distort(child string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.child, f.sticky = child, nil
}

func (f *islotFront) servedCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.served)
}

func (f *islotFront) awaitDistorted(t *testing.T, nudge func()) islotServed {
	t.Helper()
	var served islotServed
	nudged := time.Now()
	testwait.Eventually(t, "the daemon to read an order Dispatch did not commit from the test front", func() bool {
		f.mu.Lock()
		found := len(f.served) != 0
		if found {
			served = f.served[len(f.served)-1]
		}
		f.mu.Unlock()
		if !found && time.Since(nudged) > 2*time.Second {
			nudge()
			nudged = time.Now()
		}
		return found
	})
	return served
}

func (f *islotFront) holdCheck(issue string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.holds == nil {
		f.holds = map[string]chan struct{}{}
	}
	if _, held := f.holds[issue]; !held {
		f.holds[issue] = make(chan struct{})
	}
}

func (f *islotFront) awaitHeld(t *testing.T, issue string) {
	t.Helper()
	testwait.Eventually(t, "the daemon to ask Dispatch for the grant of "+issue, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.seen[issue] > 0
	})
}

func (f *islotFront) releaseCheck(issue string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if released, held := f.holds[issue]; held {
		close(released)
		delete(f.holds, issue)
	}
}

func (f *islotFront) releaseAll() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for issue, released := range f.holds {
		close(released)
		delete(f.holds, issue)
	}
}
