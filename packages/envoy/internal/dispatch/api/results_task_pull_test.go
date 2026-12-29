package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestOnlyATasksOwnAgentRecordsAtItsHiddenPullRequest(t *testing.T) {
	const (
		own, other, linked, also    = settlementPull, settlementPull + 1, settlementPull + 2, settlementPull + 3
		abroad                      = 5
		abroadRepo                  = "acme/gadgets"
		tester, colleague, outsider = "session-hidden-tester", "session-hidden-colleague", "session-hidden-outsider"
	)
	former, otherHead, linkedHead := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	abroadHead, alsoHead := strings.Repeat("e", 40), strings.Repeat("f", 40)
	f := newTaskSettlementFixture(t, graphTask("work"), graphTask("second"), graphTask("third"), graphTask("fourth"))
	bind := func(t *testing.T, repo string, number int, head, task string) {
		t.Helper()
		writeHead(t, f.database, repo, number, head, "open", f.issue.Key)
		if task != "" {
			seedExec(t, f.database, "bind a pull request to "+task, `insert into workflow_task_pull_requests
				(repo, number, issue_key, task_key) values ($1, $2, $3, $4)`, repo, number, f.issue.Key, "default/"+task)
		}
	}
	publish := func(t *testing.T, rig taskWorkflowRig, holders ...map[string]any) {
		t.Helper()
		wantStatus(t, "the daemon publishes the role holders of "+rig.issue.Key, rig.call(t, http.MethodPut, "/role-holder-session-set",
			rig.daemon, map[string]any{"holders": holders}), http.StatusOK)
	}
	holder := func(role, session string) map[string]any { return map[string]any{"role": role, "session": session} }
	launch := func(t *testing.T, daemon tourCaller, attempt, team, session, repo string, number int, head string) {
		t.Helper()
		wantStatus(t, "launch "+session, f.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+durableReportBind, daemon, map[string]any{
			"team_run": team, "session": session, "binding_id": uuid.NewString(), "agent_key": session, "readiness_revision": f.launchRevision(t, attempt),
		}), http.StatusOK)
		seedExec(t, f.database, "place "+session+" on its pull request", `update workflow_run_launches
			set placement = coalesce(placement, '{"workspace": "worktree", "place_key": "default"}'::jsonb) ||
				jsonb_build_object('repository', $3::text, 'pull_request', $4::int, 'revision', $5::text)
			where issue_key = $1 and run_id = $2`, f.issue.Key, attempt, repo, number, head)
	}

	launch(t, f.daemon, f.take(t, "work", f.team), f.team, tester, settlementRepo, own, taskWorkflowHead)
	launch(t, f.daemon, f.take(t, "fourth", f.team), f.team, tester, settlementRepo, also, alsoHead)
	launch(t, f.daemon, f.take(t, "third", f.team), f.team, colleague, abroadRepo, abroad, abroadHead)
	taker, team := activeTaskTeam(t, f.routeTour)
	grant := decodeBody[taskTakeResult](t, wantStatus(t, "another project's team takes the second task", f.call(t, http.MethodPost, "/tasks/second/take",
		taker.daemon, outsideTaskTakeBody(taker.issue.Key, team, f.revision(t, "second"), settlementRepo, "implementer")), http.StatusOK))
	launch(t, taker.daemon, grant.Attempt, team, outsider, settlementRepo, linked, linkedHead)
	seedExec(t, f.database, "put the outside task's pull request in its attempt", `update workflow_task_attempts
		set task = task || jsonb_build_object('repository', $3::text, 'pull_request', $4::int)
		where issue_key = $1 and id = $2`, f.issue.Key, grant.Attempt, settlementRepo, other)
	bind(t, settlementRepo, own, taskWorkflowHead, "work")
	bind(t, settlementRepo, other, otherHead, "second")
	bind(t, settlementRepo, linked, linkedHead, "")
	bind(t, abroadRepo, abroad, abroadHead, "third")
	bind(t, settlementRepo, also, alsoHead, "fourth")
	seedExec(t, f.database, "an earlier head of the first task's pull request", `insert into pull_request_former_heads
		(repo, number, head_sha, event_at) values ($1, $2, $3, now())`, settlementRepo, own, former)
	publish(t, f.taskWorkflowRig, holder("tester", tester), holder("implementer", colleague), holder("reviewer", "session-hidden-idle"))
	publish(t, taker, holder("architect", "session-architect"), holder("implementer", outsider))

	pull := func(number int) workflowstore.PullReference {
		return workflowstore.PullReference{Repository: settlementRepo, Number: number}
	}
	hidden := []workflowstore.PullReference{pull(own), pull(other), pull(linked), pull(also), {Repository: abroadRepo, Number: abroad}}
	sight := workflowPullSight{Hidden: hidden}
	f.served.workflowPullVisibility = func(context.Context, store.Queryer, model.Viewer, []workflowstore.PullReference) (workflowPullSight, error) {
		return sight, nil
	}
	t.Cleanup(func() { f.served.workflowPullVisibility = nil })

	proven := func(session string) model.Actor { return model.Actor{Kind: "session", ID: session, Proven: true} }
	want := func(t *testing.T, name string, agent model.Actor, repository string, commits ...string) {
		t.Helper()
		got, err := f.served.taskAgentPullRepository(t.Context(), f.database.Pool, f.issue.Key, agent, commits...)
		if err != nil || got != repository {
			t.Errorf("%s: taskAgentPullRepository = %q, %v, want %q", name, got, err, repository)
		}
	}
	want(t, "the task's tester at the head", proven(tester), settlementRepo, taskWorkflowHead)
	want(t, "the task's tester at an earlier head", proven(tester), settlementRepo, former)
	want(t, "the task's tester carries a result", proven(tester), settlementRepo, former, taskWorkflowHead)
	want(t, "the tester carries a result to another pull request", proven(tester), "", taskWorkflowHead, otherHead)
	want(t, "the tester at the head of the other task that it was launched for", proven(tester), settlementRepo, alsoHead)
	want(t, "the tester carries a result from one of its tasks to the other", proven(tester), "", taskWorkflowHead, alsoHead)
	want(t, "the tester at the head of a third task of the issue", proven(tester), "", abroadHead)
	want(t, "that task's agent at its head in another repository", proven(colleague), abroadRepo, abroadHead)
	want(t, "that task's agent at the head of the first task", proven(colleague), "", taskWorkflowHead)
	want(t, "an agent with a role on the issue and no launch", proven("session-hidden-idle"), "", taskWorkflowHead)
	want(t, "the tester at a commit that heads nothing", proven(tester), "", strings.Repeat("d", 40))
	want(t, "a call that only names the tester's session", model.Actor{Kind: "session", ID: tester}, "", taskWorkflowHead)
	want(t, "another session", proven("session-hidden-stranger"), "", taskWorkflowHead)
	want(t, "a person", model.Actor{Kind: "user", ID: "alice", Proven: true}, "", taskWorkflowHead)
	want(t, "the other team's agent at the head of its task", proven(outsider), settlementRepo, otherHead)
	want(t, "the other team's agent at the head of another task", proven(outsider), "", taskWorkflowHead)
	want(t, "the other team's agent at the head of a pull request that the issue only links", proven(outsider), "", linkedHead)
	want(t, "the other team's architect, whom it launched for no task here", proven("session-architect"), "", otherHead)

	sight = workflowPullSight{SourceHidden: []workflowstore.PullReference{pull(own)}}
	want(t, "the tester where the repository itself is closed", proven(tester), "", taskWorkflowHead)
	sight = workflowPullSight{Hidden: hidden}

	seedExec(t, f.database, "a role that no daemon's credential proves", `update issue_role_session_holders set daemon_proven = false
		where issue_key = $1`, f.issue.Key)
	want(t, "a tester whose role is not proven", proven(tester), "", taskWorkflowHead)
	publish(t, f.taskWorkflowRig, holder("tester", tester))
	want(t, "the tester published again", proven(tester), settlementRepo, taskWorkflowHead)
	publish(t, f.taskWorkflowRig, holder("reviewer", "session-hidden-reviewer"))
	want(t, "the tester after its role ended", proven(tester), "", taskWorkflowHead)

	publish(t, taker, holder("architect", "session-architect"))
	want(t, "the other team's agent after its role ended", proven(outsider), "", otherHead)
	publish(t, taker, holder("architect", "session-architect"), holder("implementer", outsider))
	want(t, "the other team's agent published again", proven(outsider), settlementRepo, otherHead)
	replacement := uuid.NewString()
	seedExec(t, f.database, "record an attempt of the issue's own team", `insert into workflow_task_attempts
		(issue_key, id, task_key, task_id, plan_id, plan_version, team_run, team_project, task, fix_check)
		select issue_key, $3::uuid, task_key, task_id, plan_id, plan_version, $4::uuid, $5, task - 'team_issue' - 'team_plan_attempt', fix_check
		from workflow_task_attempts where issue_key = $1 and id = $2::uuid`,
		f.issue.Key, grant.Attempt, replacement, uuid.NewString(), legionProjectOf(f.issue.Key))
	seedExec(t, f.database, "transfer the task to it", `update workflow_task_slots set attempt = $2::uuid
		where issue_key = $1 and task_key = 'default/second'`, f.issue.Key, replacement)
	want(t, "the other team's agent after its task was transferred", proven(outsider), "", otherHead)
}
