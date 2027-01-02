//go:build e2e

package daemon

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func firstMessageTaskClient(t *testing.T, r *rig, origin string) *dispatch.HTTPClient {
	t.Helper()
	identity := sharedScratchBroker().withDaemonIdentity(nil)
	for _, variable := range identity {
		key, value, _ := strings.Cut(variable, "=")
		t.Setenv(key, value)
	}
	r.scratch.acceptProofsAt(origin)
	r.cfg.DispatchURL = origin
	r.cfg.DispatchTokenBroker = true
	r.cfg.DispatchTokenFile = ""
	if r.cfg.Runtime.Name == "tmux" {
		r.cfg.DispatchTokenFile = r.rt.dispatchTokenFile
	}
	r.rt.dispatchURL = origin
	r.rt.dispatchTokenFile = ""
	r.rt.environment = append(r.rt.environment, identity...)
	r.rt.environment = append(r.rt.environment, "DISPATCH_TOKEN_BROKER=1")
	clientCfg := r.cfg
	clientCfg.DispatchURL = r.scratch.base
	transport, err := settledDispatch(t.Context(), clientCfg, func(key string) string {
		value, _ := envValue(identity, key)
		return value
	}, quietLogger())
	if err != nil {
		t.Fatalf("authorize the test daemon for task writes: %v", err)
	}
	return daemonDispatchClient(clientCfg, transport, "")
}

func seedFirstMessageTasks(t *testing.T, r *rig, client *dispatch.HTTPClient, issue string, repo firstMessageRepository, assignedReview bool) {
	t.Helper()
	dispatchCall(t, r.scratch.base, http.MethodPatch, "/api/v2/projects/"+r.cfg.Project, map[string]string{"default_repository": repo.name}, nil)
	dispatchCall(t, r.scratch.base, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": "in_progress", "labels": []string{"legion"}}, nil)
	tasks := firstMessageTaskDefinitions(repo, assignedReview, "implementer", "tester", "reviewer")
	if selected, err := client.PutTaskPlan(t.Context(), issue, workflow.PlanID(issue, 1), dispatch.TaskPlanWrite{
		Generation: 1, Source: "default", Group: "owner", Tasks: tasks,
	}); err != nil || len(selected.Tasks) != len(tasks) {
		t.Fatalf("select the implementation and its two checks for %s: plan %+v, error %v", issue, selected, err)
	}
	if err := store.Transact(t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.PutStanding(ctx, tx, record.Issue{
			Key: issue, Repo: repo.name, DefaultBranch: repo.branch, GitHubRepo: repo.name, Tree: issue, Project: r.cfg.Project,
			Title: "First-message task workflow", Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "U", HandedOver: true,
		}, record.PhaseCopy{Phase: phase.Admitted}); err != nil {
			return err
		}
		return r.admit(ctx, tx, issue)
	}); err != nil {
		t.Fatalf("seed the daemon's admitted issue %s: %v", issue, err)
	}
	if _, err := r.st.OpenTreeLifecycle(t.Context(), r.project, issue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open %s's runtime lifetime: %v", issue, err)
	}
}

func firstMessageTaskDefinitions(repo firstMessageRepository, assignedReview bool, ids ...string) []dispatch.WorkflowTask {
	roles := stepplan.BuiltinRoles()
	tasks := make([]dispatch.WorkflowTask, 0, len(ids))
	for _, role := range ids {
		task := dispatch.WorkflowTask{ID: role, Role: role, Type: string(roles[role].Type), Agent: role, Needs: []string{}, Merges: new(false)}
		if role != "implementer" {
			task.Needs = []string{"implementer"}
			task.Attests = []string{"implementer"}
		}
		if role == "reviewer" && assignedReview {
			task.Repository, task.PullRequest = repo.name, firstMessagePullRequest
		}
		tasks = append(tasks, task)
	}
	return tasks
}

func firstMessageTaskIssues(t *testing.T, r *rig, titles ...string) (*dispatch.HTTPClient, []string) {
	t.Helper()
	client := firstMessageTaskClient(t, r, r.scratch.base)
	issues := make([]string, 0, len(titles))
	for _, title := range titles {
		issue := firstMessageIssue(t, r, title, true)
		seedFirstMessageTasks(t, r, client, issue, firstMessageLiveRepository, false)
		issues = append(issues, issue)
	}
	serveFirstMessageGitHub(t, r, issues[len(issues)-1], firstMessageLiveRepository)
	return client, issues
}

func firstMessageBootTasks(t *testing.T, r *rig, client *dispatch.HTTPClient, issues ...string) {
	t.Helper()
	r.boot()
	for _, issue := range issues {
		implementer := r.token(issue, claim.RoleImplementer)
		r.awaitReady(implementer)
		assertFirstMessageClaimVisible(t, r, implementer)
		firstMessageTaskAttempt(t, r, client, issue, claim.RoleImplementer)
	}
}

func firstMessageTaskTakesFirstMessage(t *testing.T, r *rig, client *dispatch.HTTPClient, issue string, role claim.Role, text string) {
	t.Helper()
	token := r.token(issue, role)
	attempt, launch := firstMessageTaskAttempt(t, r, client, issue, role)
	firstMessageAwaitTaskText(t, r, token, attempt, role)
	firstMessageAwaitKeptTaskInput(t, r, token, text)
	if held := r.claim(token); held.Session != launch.Session {
		t.Fatalf("%s took the first message in session %s, want session %s, the launch Dispatch confirmed for its task", token, held.Session, launch.Session)
	}
	waitFirstMessageStartSettled(t, r, issue, token)
}

func firstMessageAwaitTaskText(t *testing.T, r *rig, token claim.Token, attempt dispatch.WorkflowAttempt, role claim.Role) {
	t.Helper()
	r.await("the "+string(role)+" task of attempt "+attempt.ID+" to reach "+string(token), 3*time.Minute, func() bool {
		held, found := r.heldClaim(token)
		if !found || held.SessionFile == "" {
			return false
		}
		body, err := os.ReadFile(held.SessionFile)
		return err == nil && slices.ContainsFunc(sessionsReadTranscript(body).inputs, func(input string) bool {
			return strings.Contains(input, attempt.ID) && strings.Contains(input, " as "+string(role)+".")
		})
	})
}

func firstMessageAssertNoRoleLaunch(t *testing.T, r *rig, client *dispatch.HTTPClient, issue string, role claim.Role) {
	t.Helper()
	assertNoFirstMessageClaim(t, r, r.token(issue, role))
	snapshot, err := client.WorkflowSnapshot(t.Context(), issue)
	if err != nil {
		t.Fatalf("read %s's task workflow: %v", issue, err)
	}
	for _, attempt := range snapshot.Attempts {
		if attempt.Definition.Role == string(role) && len(attempt.Launches) != 0 {
			t.Fatalf("Dispatch confirmed a launch of the %s of %s: %+v, want none", role, issue, attempt.Launches)
		}
	}
}

func firstMessageStopIssue(t *testing.T, r *rig, issue string) {
	t.Helper()
	dispatchCall(t, r.scratch.base, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": "backlog"}, nil)
	r.await("the daemon to stop "+issue+" after its move to Backlog", 3*time.Minute, func() bool {
		got, held := r.d.state().Issues[issue]
		return !held || got.Phase == phase.Done
	})
}

func firstMessageHeldTaskStart(t *testing.T, r *rig, client *dispatch.HTTPClient, issue, task string, want bool) {
	t.Helper()
	what := "the pause to hold the start of the " + task + " task of " + issue
	if !want {
		what = "the pause to let go of the start of the " + task + " task of " + issue
	}
	r.await(what, 3*time.Minute, func() bool {
		snapshot, err := client.WorkflowSnapshot(testwait.Context(t), issue)
		if err != nil {
			t.Fatalf("read %s's task workflow: %v", issue, err)
		}
		key := ""
		for _, slot := range snapshot.Tasks {
			if slot.ID == task {
				key = slot.Key
			}
		}
		if key == "" {
			return false
		}
		var held bool
		if err := r.st.Pool().QueryRow(testwait.Context(t), `select exists(select 1 from project_pause_task_starts
			where issue = $1 and task = $2)`, issue, key).Scan(&held); err != nil {
			t.Fatalf("read the task starts the pause holds: %v", err)
		}
		return held == want
	})
}

func removeFirstMessageTester(t *testing.T, r *rig, client *dispatch.HTTPClient, issue string) {
	t.Helper()
	var uploaded struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	dispatchCall(t, r.scratch.base, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]any{"name": "plan.md",
		"content": ":::plan_task{#implementer}\nImplement the issue.\n:::\n\n:::plan_task{#reviewer}\nReview the implementation.\n:::\n"}, &uploaded)
	tasks := firstMessageTaskDefinitions(firstMessageLiveRepository, false, "implementer", "reviewer")
	selected, err := client.PutTaskPlan(t.Context(), issue, workflow.PlanID(issue, 1), dispatch.TaskPlanWrite{
		Generation: 1, Source: "owner", Group: "owner", Tasks: tasks,
		PlanDocument:  &dispatch.PlanDocument{ArtifactID: uploaded.Artifact.ID, Version: 1},
		Cancellations: []report.PlanTaskCancellation{{Task: "tester", Reason: "First-message proof: the plan drops the tester."}},
	})
	if err != nil || len(selected.Tasks) != len(tasks) {
		t.Fatalf("remove the tester from %s's plan: plan %+v, error %v", issue, selected, err)
	}
	snapshot, err := client.WorkflowSnapshot(t.Context(), issue)
	if err != nil {
		t.Fatalf("read %s's plan after the tester's removal: %v", issue, err)
	}
	for _, slot := range snapshot.Tasks {
		if slot.ID == "tester" && !slot.Cancelled {
			t.Fatalf("Dispatch keeps the tester of %s in the plan: %+v", issue, snapshot.Tasks)
		}
	}
}

func firstMessageTaskAttempt(t *testing.T, r *rig, client *dispatch.HTTPClient, issue string, role claim.Role) (dispatch.WorkflowAttempt, dispatch.WorkflowLaunch) {
	t.Helper()
	var attempt dispatch.WorkflowAttempt
	var launch dispatch.WorkflowLaunch
	r.await("Dispatch to confirm the "+string(role)+" launch for "+issue, 3*time.Minute, func() bool {
		snapshot, err := client.WorkflowSnapshot(testwait.Context(t), issue)
		if err != nil {
			t.Fatalf("read %s's task workflow: %v", issue, err)
		}
		for _, a := range snapshot.Attempts {
			if a.Current && a.Definition.Role == string(role) && len(a.Launches) == 1 && a.Launches[0].Session != "" {
				attempt, launch = a, a.Launches[0]
				return true
			}
		}
		return false
	})
	return attempt, launch
}

func firstMessageImplementationReport(t *testing.T, r *rig, client *dispatch.HTTPClient, issue, head string) (dispatch.WorkflowAttempt, report.Submission) {
	t.Helper()
	attempt, launch := firstMessageTaskAttempt(t, r, client, issue, claim.RoleImplementer)
	var binding string
	r.await("the daemon to save the implementer's confirmed launch", time.Minute, func() bool {
		local, found, err := r.st.LatestTaskLaunch(testwait.Context(t), issue, attempt.TaskKey, attempt.ID)
		if err != nil {
			t.Fatalf("read the saved launch: %v", err)
		}
		if !found || local.Launch != launch.Number || local.Session != launch.Session {
			return false
		}
		binding = local.BindingID
		return binding != ""
	})
	return attempt, report.Submission{Launch: launch.Number, BindingID: binding, Session: launch.Session,
		Facts: report.Facts{Summary: "Implemented and ready for the checks.", Commit: head,
			Body: fmt.Sprintf(`{"head":%q,"note":"Check the work at this revision."}`, head)}}
}

func firstMessageMakeChecksReady(t *testing.T, r *rig, client *dispatch.HTTPClient, issue, head string) report.Receipt {
	t.Helper()
	attempt, input := firstMessageImplementationReport(t, r, client, issue, head)
	receipt, err := client.SubmitRunReport(t.Context(), issue, attempt.ID, input)
	if err != nil || !receipt.ForLaunch(issue, attempt.ID, input.Launch, input.Session) || receipt.Commit != head {
		t.Fatalf("record the original implementation report: %+v, error %v", receipt, err)
	}
	return receipt
}

func firstMessageAwaitKeptTaskInput(t *testing.T, r *rig, token claim.Token, message string) {
	t.Helper()
	r.await("the kept message to reach the authorized task process", 3*time.Minute, func() bool {
		held, found := r.heldClaim(token)
		if !found || held.SessionFile == "" {
			return false
		}
		body, err := os.ReadFile(held.SessionFile)
		return err == nil && slices.ContainsFunc(sessionsReadTranscript(body).inputs, func(input string) bool {
			return strings.Contains(input, message)
		})
	})
	if got := firstMessageInputCount(t, r, token, message); got != 1 {
		t.Fatalf("the task session received the kept message %d times, want once", got)
	}
	assertOneFirstMessageProcess(t, r, token)
}
