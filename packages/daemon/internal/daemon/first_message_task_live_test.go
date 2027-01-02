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
	roles := stepplan.BuiltinRoles()
	tasks := make([]dispatch.WorkflowTask, 0, 3)
	for _, role := range []string{"implementer", "tester", "reviewer"} {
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
	seedFirstMessageTaskPlan(t, r, client, issue, repo, tasks)
}

func seedFirstMessageTaskPlan(t *testing.T, r *rig, client *dispatch.HTTPClient, issue string, repo firstMessageRepository, tasks []dispatch.WorkflowTask) {
	t.Helper()
	dispatchCall(t, r.scratch.base, http.MethodPatch, "/api/v2/projects/"+r.cfg.Project, map[string]string{"default_repository": repo.name}, nil)
	dispatchCall(t, r.scratch.base, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": "in_progress", "labels": []string{"legion"}}, nil)
	if selected, err := client.PutTaskPlan(t.Context(), issue, workflow.PlanID(issue, 1), dispatch.TaskPlanWrite{
		Generation: 1, Source: "default", Group: "owner", Tasks: tasks,
	}); err != nil || len(selected.Tasks) != len(tasks) {
		t.Fatalf("select the fixture task plan for %s: plan %+v, error %v", issue, selected, err)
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
