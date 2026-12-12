//go:build e2e

package daemon

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestARemovedRoleCannotTakeAFirstMessage changes a live plan before or after its wake is queued.
func TestARemovedRoleCannotTakeAFirstMessage(t *testing.T) {
	for _, afterQueue := range []bool{false, true} {
		name := "before"
		if afterQueue {
			name = "after"
		}
		t.Run(name, func(t *testing.T) {
			issuer, identity := firstMessageIdentity(t)
			r := startRig(t, rigOptions{script: "scripts/e2e/first-message-removed.sh", model: rigModelStandin, dispatch: true,
				listenerBinary: testbuild.EnvoyBinary(t, "./cmd/listener"), dispatchTokenFile: identity,
				listenerEnv: []string{"ENVOY_OIDC_ISSUER=" + issuer, "ENVOY_OIDC_AUDIENCE=" + firstMessageAudience,
					"ENVOY_OIDC_ACCOUNTS=" + firstMessageDispatchPrincipal, "ENVOY_DISPATCH_PRINCIPAL=" + firstMessageDispatchPrincipal}})
			r.cfg.Runtime = config.Runtime{Name: "kubernetes", Kubernetes: &config.Kubernetes{
				Namespace: "legion", Image: idleRigImage, StorageClass: "standard", IssueVolume: "1Gi",
				Kubeconfig: writeKubeconfig(t, "https://127.0.0.1:1", "test"), Resources: config.DefaultResources(),
				RepositoryCache: config.DefaultRepositoryCache(),
				IdleRelease:     config.IdleReleaseConfig{IdleMinutes: pauseRigIdleMinutes, BackstopMinutes: pauseRigBackstopMinutes},
			}}
			r.cfg.WorkerWakesPerMinute, r.cfg.WorkerWakeBurst = 8, 1
			if setting, unavailable := pause.Unavailable(r.cfg); unavailable {
				t.Fatalf("the proof's pause configuration is unavailable: %s", setting)
			}
			dispatchCall(t, r.scratch.base, http.MethodPost, "/api/v1/projects", map[string]string{"key": r.cfg.Project, "name": "Removed-role proof"}, nil)
			var created struct {
				Key string `json:"key"`
			}
			dispatchCall(t, r.scratch.base, http.MethodPost, "/api/v1/issues", map[string]any{"project": r.cfg.Project, "title": "Removed-role proof"}, &created)
			issue := created.Key
			if issue == "" || !claim.KeyOfProject(r.cfg.Project, issue) {
				t.Fatalf("issue %q is not in %s", issue, r.cfg.Project)
			}
			implementer, tester, reviewer := r.token(issue, claim.RoleImplementer), r.token(issue, claim.RoleTester), r.token(issue, claim.RoleReviewer)
			r.seed(rigSeed{issue: issue, phase: phase.Implementing, role: claim.RoleImplementer, task: "Implement the issue."})
			seedFirstMessagePlan(t, r, issue, implementer)
			assertFirstMessageClaimVisible(t, r, implementer)
			serveFirstMessageGitHub(t, r, issue, firstMessageLiveRepository)
			r.boot()
			r.awaitReady(implementer)
			if afterQueue {
				status, body := r.d.request(http.MethodPost, "/legion/v1/operator/project/pause", api.OperatorPauseRequest{Reason: "first-message role removal proof"}, true)
				if status != http.StatusOK {
					t.Fatalf("pause = %d %s", status, body)
				}
			} else {
				removeFirstMessageTester(t, r, issue)
			}
			if err := rigPublishKept(testwait.Context(t), r.front.url, r.listenerToken, "notifications.role."+string(tester), "REMOVED-FIRST-MESSAGE", nil, "removed-"+issue, rigLaunchSession); err != nil {
				t.Fatal(err)
			}
			firstMessageAwaitWakeAck(t, r, tester, true, 0)
			if afterQueue {
				id := firstMessageQueuedStart(t, r, issue, tester)
				assertNoFirstMessageClaim(t, r, tester)
				removeFirstMessageTester(t, r, issue)
				status, body := r.d.request(http.MethodPost, "/legion/v1/operator/project/resume", nil, true)
				if status != http.StatusOK {
					t.Fatalf("resume = %d %s", status, body)
				}
				r.await("the removed role's queued start to be decided", 3*time.Minute, func() bool {
					var exists bool
					if err := r.st.Pool().QueryRow(testwait.Context(t), "select exists(select 1 from outbox where id = $1)", id).Scan(&exists); err != nil {
						t.Fatal(err)
					}
					return !exists
				})
			} else {
				var queued int
				if err := r.st.Pool().QueryRow(testwait.Context(t), `select count(*) from outbox where kind = 'supervise'
					and payload->>'op' = 'start' and payload->>'wakeKind' = 'role_message' and payload->>'wakeDetail' = $1`, string(tester)).Scan(&queued); err != nil {
					t.Fatal(err)
				}
				if queued != 0 {
					t.Fatalf("removed role %s has %d queued starts, want none", tester, queued)
				}
			}
			assertNoFirstMessageClaim(t, r, tester)
			// The remaining role is the reviewer, which reviews only a recorded pull request
			// (INFRA-8837 R1).
			recordFirstMessagePullRequest(t, r, issue, firstMessageLiveRepository)
			text := "REMAINING-ROLE-" + issue
			if err := rigPublishKept(testwait.Context(t), r.front.url, r.listenerToken, "notifications.role."+string(reviewer), text, nil, "remaining-"+issue, rigLaunchSession); err != nil {
				t.Fatal(err)
			}
			firstMessageAwaitWakeAck(t, r, reviewer, true, 0)
			firstMessageAwaitInput(t, r, reviewer, text)
			waitFirstMessageStartSettled(t, r, issue, reviewer)
			assertOneFirstMessageProcess(t, r, reviewer)
		})
	}
}

func removeFirstMessageTester(t *testing.T, r *rig, issue string) {
	t.Helper()
	if err := store.Transact(testwait.Context(t), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		plan, err := r.records.Plan(ctx, tx, issue, 1)
		if err != nil {
			return err
		}
		if plan == nil || len(plan.Tasks) != 1 {
			t.Fatalf("the proof needs one stored task for %s, got %+v", issue, plan)
		}
		version := plan.Version
		version.Version++
		version.ArtifactID = "plan-without-tester"
		version.GivenAt = time.Now()
		tasks := plan.Tasks
		tasks[0].PlanVersion = version.Version
		var steps []record.PlanStep
		for _, step := range plan.Steps[tasks[0].Task] {
			if step.Role == string(claim.RoleTester) {
				continue
			}
			step.Position = len(steps) + 1
			steps = append(steps, step)
		}
		if len(steps) != 2 {
			t.Fatalf("the revised plan has %d steps, want implementer and reviewer", len(steps))
		}
		return r.records.PutPlan(ctx, tx, version, tasks, steps)
	}); err != nil {
		t.Fatalf("remove tester from %s's plan: %v", issue, err)
	}
}
