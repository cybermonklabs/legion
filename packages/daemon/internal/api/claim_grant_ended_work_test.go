package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// Dispatch's verified close can pass while a child's done has not reached the daemon's record, so
// the child's old run is still live when its root closes done. The root's leave queues the end of
// each member's session, and until that row runs, the old run could mint a grant. claimGrant refuses
// one for a member whose root closed done and lingers, and for a member whose own record has left
// the workflow. The control: a member of a running tree gets its grant.
func TestAChildsOldRunGetsNoGrantOnceItsRootClosedDoneOrItLeftTheWorkflow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		key     string
		set     string
		refused bool
	}{
		{name: "its root closed done and lingers", key: statusRoot,
			set: "phase = 'done', status = 'done', dispatch_status = 'done', linger_until = $2", refused: true},
		{name: "its own record left the workflow", key: statusChild,
			set: "phase = 'done', status = 'done', dispatch_status = 'done', moved_at = $2", refused: true},
		{name: "control: its tree runs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, _, _ := statusHarness(t)
			planner := newLiveClaimIn(t, h, statusRoot, statusChild, claim.RolePlanner)
			planner.grant(t)
			if tc.set != "" {
				setIssueColumns(t, h, tc.key, tc.set, time.Now().Add(time.Hour))
			}
			minted := h.request(http.MethodPost, "/legion/v1/grants", GrantRequest{
				SessionID: planner.session, Secret: planner.secret, Tree: planner.tree, Issue: planner.issue,
			}, nil)
			if !tc.refused {
				if minted.Code != http.StatusOK {
					t.Fatalf("the grant of %s's planner = %d %s, want 200: its work goes on", statusChild, minted.Code, minted.Body)
				}
				return
			}
			if message := refused(t, minted, http.StatusForbidden, "INVALID_SESSION_SECRET"); !strings.Contains(message, statusChild) {
				t.Fatalf("the refused grant says %q, want it naming %s", message, statusChild)
			}
		})
	}
}

func bindTask(t *testing.T, h *harness, worker liveClaim, task string) {
	t.Helper()
	const attempt = "209db86a-35ed-4f17-a283-25dc38cccd76"
	take, err := h.store.ReserveTaskTake(t.Context(), worker.issue, task, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.RecordTaskTake(t.Context(), take, attempt); err != nil {
		t.Fatal(err)
	}
	launch, err := h.store.ReserveTaskLaunch(t.Context(), claim.TaskLaunch{Issue: worker.issue, Task: task, Attempt: attempt, Launch: 1},
		take.TeamRun, worker.token)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.RecordTaskSession(t.Context(), launch, worker.session); err != nil {
		t.Fatal(err)
	}
	if err := h.store.BindTaskProcess(t.Context(), launch, machineOf(t, worker).Claim().Generation); err != nil {
		t.Fatal(err)
	}
}

// The architect of an issue that left its tree keeps its claim in the old tree while it works a task of the issue.
// Its grant is of the issue's own tree: it gives a plan for an issue under its own, none for one under the old root,
// and it registers the gate of its own tree. Each plan's document is on the issue the plan is for (childOn), so a
// refusal is the tree's, not the document's.
func TestTheArchitectOfAnIssueThatLeftItsTreeActsInTheTreeTheIssueIsIn(t *testing.T) {
	t.Parallel()
	const design = "d2f1c6b4-8e07-4a53-9c1d-6b8f2e5a7093"
	old, own := "LEGION-208", "LEGION-209"
	for _, tc := range []struct {
		name    string
		childOn string
		act     func(h *harness, grant string) *httptest.ResponseRecorder
		refusal string
	}{
		{name: "a plan for an unreleased child of its own root", childOn: "LEGION-214", act: func(h *harness, grant string) *httptest.ResponseRecorder {
			return registerPlan(h, grant, "LEGION-214", childDoc, 1)
		}},
		{name: "a plan for an unreleased child of the old root", childOn: "LEGION-215", act: func(h *harness, grant string) *httptest.ResponseRecorder {
			return registerPlan(h, grant, "LEGION-215", childDoc, 1)
		}, refusal: "ISSUE_OUTSIDE_TREE"},
		{name: "the design gate of its own root", childOn: "LEGION-214", act: func(h *harness, grant string) *httptest.ResponseRecorder {
			return h.request(http.MethodPost, "/legion/v1/gates/register", map[string]any{"grantId": grant, "issue": own, "artifactId": design, "version": 1}, nil)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, _, statuses := authoredPlanHarness(t)
			seedMember(t, h, own, old)
			architect := newLiveClaimIn(t, h, old, own, claim.RoleArchitect)
			bindTask(t, h, architect, "own")
			setIssueColumns(t, h, own, "tree = key, parent = null")
			statuses.issues = map[string]dispatch.Issue{
				old:          {Key: old, Status: "in_progress"},
				own:          {Key: own, Status: "in_progress"},
				"LEGION-214": {Key: "LEGION-214", Status: "backlog", Parent: &own},
				"LEGION-215": {Key: "LEGION-215", Status: "backlog", Parent: &old},
			}
			statuses.documents[childDoc], statuses.documents[design] = tc.childOn, own
			statuses.giveAuthoredPlan(childDoc, 1, authoredPlanBlock("a", "implementer"))
			answer := tc.act(h, architect.grant(t))
			if tc.refusal != "" {
				refused(t, answer, http.StatusForbidden, tc.refusal)
			} else if answer.Code != http.StatusOK {
				t.Fatalf("the act of the architect of %s = %d %s, want 200: its issue is the root of its own tree", own, answer.Code, answer.Body)
			}
		})
	}
}

func TestTheRetroOfAClosedIssueGetsItsGrant(t *testing.T) {
	t.Parallel()
	const retro, closed, lingers = "generated/retro/1/default/build", "phase = 'done', status = 'done', dispatch_status = 'done'", ", linger_until = now() + interval '1 hour'"
	execute := func(statement string) func(*testing.T, *harness, liveClaim) {
		return func(t *testing.T, h *harness, worker liveClaim) {
			t.Helper()
			if _, err := h.store.Pool().Exec(t.Context(), statement, worker.issue); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, tc := range []struct {
		name, issue, task string
		root, child       string
		then              func(*testing.T, *harness, liveClaim)
		refused           bool
	}{
		{name: "a closed root", issue: statusRoot, task: retro, root: closed + lingers},
		{name: "a closed child", issue: statusChild, task: retro, child: closed},
		{name: "a closed child whose root closed after it", issue: statusChild, task: retro, child: closed, root: closed + lingers},
		{name: "a closed child whose root was parked after it", issue: statusChild, task: retro, child: closed,
			root: "phase = 'done', status = 'backlog', dispatch_status = 'backlog'" + lingers},
		{name: "a worker of the closed issue with no task", issue: statusChild, child: closed, refused: true},
		{name: "a worker of the closed issue with another task", issue: statusChild, task: "build", child: closed, refused: true},
		{name: "a retro whose launch ended", issue: statusChild, task: retro, child: closed, refused: true,
			then: execute(`update task_agent_launches set ended_at = now() where issue = $1`)},
		{name: "a process that an earlier launch of the retro ran", issue: statusChild, task: retro, child: closed, refused: true,
			then: execute(`update task_agent_launches set process_generation = process_generation + 1 where issue = $1`)},
		{name: "a retro that another issue's team started there", issue: statusChild, task: retro, child: closed, refused: true,
			then: execute(`with other as (insert into task_issue_custody (issue) values ('` + statusRoot + `') returning team_run)
				update task_agent_launches l set team_run = other.team_run from other where l.issue = $1`)},
		{name: "the retro of an issue that a person stopped", issue: statusChild, task: retro, child: closed + ", stopped_by = 'a person'", refused: true},
		{name: "the retro of an issue in the backlog", issue: statusChild, task: retro,
			child: "phase = 'done', status = 'backlog', dispatch_status = 'backlog'", refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, _, _ := statusHarness(t)
			worker := newLiveClaimIn(t, h, tc.issue, tc.issue, claim.RoleRetro)
			worker.grant(t)
			if tc.task != "" {
				bindTask(t, h, worker, tc.task)
			}
			for key, set := range map[string]string{statusRoot: tc.root, statusChild: tc.child} {
				if set != "" {
					setIssueColumns(t, h, key, set)
				}
			}
			if tc.then != nil {
				tc.then(t, h, worker)
			}
			minted := h.request(http.MethodPost, "/legion/v1/grants", GrantRequest{
				SessionID: worker.session, Secret: worker.secret, Tree: worker.tree, Issue: worker.issue}, nil)
			if tc.refused {
				refused(t, minted, http.StatusForbidden, "INVALID_SESSION_SECRET")
			} else if minted.Code != http.StatusOK {
				t.Fatalf("the grant of the retro = %d %s, want 200: it goes on after the close", minted.Code, minted.Body)
			}
		})
	}
}

// A worker on a task of an issue that left its tree keeps its claim in the old tree until its turn ends. Its grant
// follows the tree that the issue is in: what ends the old tree ends nothing of it.
func TestAWorkerOnATaskOfAnIssueThatLeftItsTreeKeepsItsGrant(t *testing.T) {
	t.Parallel()
	const lingers = ", linger_until = now() + interval '1 hour'"
	const done, stopped = "phase = 'done', status = 'done', dispatch_status = 'done'" + lingers,
		"phase = 'done', status = 'backlog', dispatch_status = 'backlog', stopped_by = '" + statusRoot + "'" + lingers
	for _, tc := range []struct {
		name, root, launch string
		stays, refused     bool
	}{
		{name: "the old root closed done", root: done},
		{name: "the old root was stopped", root: stopped},
		{name: "the issue is still in the tree whose root closed done", root: done, stays: true, refused: true},
		{name: "the task's launch ended", root: done, launch: "ended_at = now()", refused: true},
		{name: "an earlier process of the worker ran the task", root: done, launch: "process_generation = process_generation - 1", refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, _, _ := statusHarness(t)
			worker := newLiveClaimIn(t, h, statusRoot, statusChild, claim.RoleImplementer)
			bindTask(t, h, worker, "build")
			setIssueColumns(t, h, statusRoot, tc.root)
			if !tc.stays {
				setIssueColumns(t, h, statusChild, "tree = key, parent = null")
			}
			if tc.launch != "" {
				if _, err := h.store.Pool().Exec(t.Context(), "update task_agent_launches set "+tc.launch+" where issue = $1", statusChild); err != nil {
					t.Fatal(err)
				}
			}
			minted := h.request(http.MethodPost, "/legion/v1/grants", GrantRequest{
				SessionID: worker.session, Secret: worker.secret, Tree: worker.tree, Issue: worker.issue}, nil)
			if tc.refused {
				refused(t, minted, http.StatusForbidden, "INVALID_SESSION_SECRET")
			} else if minted.Code != http.StatusOK {
				t.Fatalf("the grant of the worker = %d %s, want 200: its issue runs in its own tree", minted.Code, minted.Body)
			}
		})
	}
}
