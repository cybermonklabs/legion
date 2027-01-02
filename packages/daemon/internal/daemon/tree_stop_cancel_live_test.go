package daemon

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func (s *treeStopTree) heldStart(parent, title string) (string, claim.Token, int64) {
	r := s.r
	t := s.t
	t.Helper()
	var held createdIssue
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": r.cfg.Project, "title": title, "parent": parent}, http.StatusCreated, &held)
	r.heldOutbox.hold(held.Key, record.OutboxKindSupervise)
	r.person(http.MethodPatch, "/api/v1/issues/"+held.Key, map[string]any{"status": "todo", "labels": []string{"legion"}}, http.StatusOK, nil)
	var row int64
	testwait.Eventually(t, "the held start of "+held.Key+"'s architect", func() bool {
		return r.st.Pool().QueryRow(t.Context(), `select id from outbox where issue = $1 and kind = $2
			and payload->>'op' = 'start' and payload->>'role' = 'architect' order by id limit 1`, held.Key, string(record.OutboxKindSupervise)).Scan(&row) == nil
	})
	return held.Key, r.tokenOf(held.Key, claim.RoleArchitect), row
}

func (s *treeStopTree) releaseHeld(issue string, token claim.Token, row int64, when string) {
	r := s.r
	t := s.t
	t.Helper()
	from := len(r.rt.Calls())
	r.heldOutbox.releaseRow(row)
	testwait.Eventually(t, "the held start row of "+issue+" to run", func() bool {
		var left bool
		return r.st.Pool().QueryRow(t.Context(), `select exists (select 1 from outbox where id = $1)`, row).Scan(&left) == nil && !left
	})
	if testwait.Holds(2*time.Second, 100*time.Millisecond, func() bool { return len(launchesSince(r.rt, token, from)) != 0 }) {
		t.Errorf("%s the held start of %s launched %+v, want nothing started", when, issue, launchesSince(r.rt, token, from))
	}
}

func TestAReasonedChildCloseEndsOnlyTheChildsSubtree(t *testing.T) {
	t.Parallel()
	began := time.Now()
	s := newTreeStopTree(t, treeStopShape{childTasks: []string{"a"}, noGrandchild: true})
	r := s.r
	member, memberArchitect := r.childAtWork(s.child, "A member of the child that finishes")
	open, openArchitect := r.childAtWork(member, "An open issue beneath the finished member")
	heldIssue, heldToken, heldRow := s.heldStart(member, "A second issue beneath the member whose start waits")
	s.status(r, member, "done")
	testwait.Eventually(t, "the release of the finished member's architect", func() bool { return s.released(memberArchitect, 0) })

	childWorkers := s.local[2:]
	var before struct {
		LastSeq int64 `json:"last_seq"`
	}
	if err := r.personRead("/api/v1/issues/"+s.child, &before); err != nil {
		t.Fatal(err)
	}
	reason := "The child's work is no longer wanted."
	var closed struct {
		Outcome string `json:"outcome"`
		Reason  string `json:"reason"`
	}
	r.person(http.MethodPost, "/api/v2/issues/"+s.child+"/close", map[string]any{"request_id": uuid.NewString(),
		"expected_revision": before.LastSeq, "reason": reason}, http.StatusOK, &closed)
	if closed.Outcome != "closed" || closed.Reason != reason {
		t.Fatalf("the reasoned close of %s answered %+v, want closed with the reason %q", s.child, closed, reason)
	}
	var after struct {
		Status            string `json:"status"`
		CancelledCloseSeq int64  `json:"cancelled_close_seq"`
	}
	if err := r.personRead("/api/v1/issues/"+s.child, &after); err != nil || after.Status != "done" || after.CancelledCloseSeq == 0 {
		t.Fatalf("%s reads %+v (%v) after the reasoned close, want done and closed as cancelled", s.child, after, err)
	}
	if slot := typedPlanSlot(t, readTypedPlan(t, s.client, s.child), "a"); slot.Cancelled {
		t.Fatalf("premise: %s's running task was taken off its plan: %+v", s.child, slot)
	}
	s.requireLocalReleases("the child's reasoned close", append(childWorkers, openArchitect), nil)
	testwait.Eventually(t, "the stop of the close at "+heldIssue, func() bool {
		by, err := r.st.IssueStopSource(t.Context(), heldIssue)
		return err == nil && by != ""
	})
	s.releaseHeld(heldIssue, heldToken, heldRow, "after the child's reasoned close")
	if testwait.Holds(3*time.Second, 100*time.Millisecond, func() bool { return s.released(s.architect, 0) }) {
		t.Errorf("the root's architect %s was released after its child's reasoned close, want it still running", s.architect.token)
	}
	if held := r.d.claim(s.architect.token); held.State != "running" {
		t.Errorf("the root's architect reads %s after its child's reasoned close, want running", held.State)
	}
	t.Logf("done after %s with %s open beneath", time.Since(began), open)
}

func TestATaskTakenOffThePlanEndsOnlyItsAssignment(t *testing.T) {
	t.Parallel()
	began := time.Now()
	s := newTreeStopTree(t, treeStopShape{tasks: []string{"a", "b"}, noGrandchild: true})
	r := s.r
	from, before := s.removeTask("a", "b")
	for _, call := range callsSince(r.rt, from) {
		if call.Method == "Stop" || call.Method == "Release" {
			t.Errorf("the runtime got %s %+v before the assignments were read, want no shutdown request yet", call.Method, call)
		}
	}
	s.requireOnlyRemoved("a", before)
	if testwait.Holds(3*time.Second, 100*time.Millisecond, func() bool {
		return s.released(s.workers["b"], from) || s.released(s.architect, from)
	}) {
		t.Errorf("the removal of task a ended the kept worker or the architect: %+v", callsSince(r.rt, from))
	}
	t.Logf("done after %s", time.Since(began))
}

func TestAnExplicitStopOfTheRemovedTasksWorkerEndsOnlyItsProcess(t *testing.T) {
	t.Parallel()
	began := time.Now()
	s := newTreeStopTree(t, treeStopShape{tasks: []string{"a", "b"}, noGrandchild: true})
	r := s.r
	target := s.workers["a"]
	_, before := s.removeTask("a", "b")
	var grant api.GrantResponse
	status, body := r.d.request(http.MethodPost, "/legion/v1/grants", map[string]any{}, true)
	if status != http.StatusOK || json.Unmarshal(body, &grant) != nil {
		t.Fatalf("the controller's grant = %d %s", status, body)
	}
	from := len(r.rt.Calls())
	if status, body := r.d.request(http.MethodPost, "/legion/v1/agents/stop", map[string]string{"grantId": grant.GrantID, "claim": string(target.token)}, false); status != http.StatusOK {
		t.Fatalf("the explicit stop of %s = %d %s, want 200", target.token, status, body)
	}
	testwait.Eventually(t, "the release of the named worker", func() bool { return s.released(target, from) })
	if testwait.Holds(2*time.Second, 100*time.Millisecond, func() bool {
		for _, call := range callsSince(r.rt, from) {
			if (call.Method == "Release" && call.Released.Claim != target.token) || (call.Method == "Stop" && call.Locator.Claim != target.token) {
				return true
			}
		}
		return false
	}) {
		t.Errorf("the explicit stop of %s ended other processes: %+v", target.token, callsSince(r.rt, from))
	}
	s.requireOnlyRemoved("a", before)
	for _, agent := range []*stepClaimant{s.workers["b"], s.architect} {
		if held := r.d.claim(agent.token); held.State != "running" {
			t.Errorf("%s reads %s after the explicit stop of %s, want running", agent.token, held.State, target.token)
		}
	}
	t.Logf("done after %s", time.Since(began))
}

func (s *treeStopTree) removeTask(removed string, kept ...string) (int, map[string]string) {
	r := s.r
	t := s.t
	t.Helper()
	plan := readTypedPlan(t, s.client, s.root)
	before := map[string]string{}
	for _, id := range append([]string{removed}, kept...) {
		before[id] = typedPlanSlot(t, plan, id).Attempt
	}
	var second struct {
		Version struct {
			Number int `json:"number"`
		} `json:"version"`
	}
	r.person(http.MethodPost, "/api/v1/issues/"+s.root+"/artifacts", map[string]any{"name": "plan.md", "content": treeStopPlan(false, kept...),
		"precondition": map[string]string{"document": r.live(s.plan).Token}}, http.StatusCreated, &second)
	if second.Version.Number != 2 {
		t.Fatalf("the plan without task %s was stored as version %d of %s, want version 2", removed, second.Version.Number, s.plan)
	}
	from := len(r.rt.Calls())
	if status, body := r.d.request(http.MethodPost, "/legion/v1/plans/register", api.PlanRegisterRequest{GrantID: s.architect.grant(), Issue: s.root,
		ArtifactID: s.plan, Version: 2,
		Cancellations: []report.PlanTaskCancellation{{Task: removed, Reason: "This part of the change is no longer wanted."}}}, false); status != http.StatusOK {
		t.Fatalf("register_plan version 2 of %s = %d %s, want 200", s.root, status, body)
	}
	return from, before
}

func (s *treeStopTree) requireOnlyRemoved(removed string, before map[string]string) {
	t := s.t
	t.Helper()
	view := readTypedPlan(t, s.client, s.root)
	for id, attempt := range before {
		slot := typedPlanSlot(t, view, id)
		if slot.Cancelled != (id == removed) || slot.Attempt != attempt {
			t.Errorf("Dispatch holds task %s of %s as cancelled %t at attempt %q, want cancelled %t at its attempt %s",
				id, s.root, slot.Cancelled, slot.Attempt, id == removed, attempt)
		}
	}
}
