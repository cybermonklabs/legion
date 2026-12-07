package daemon

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A daemon with no workflow sends a pending task that names a phase, as it sends every delivery:
// it has no answer to whether the task's phase still holds. Its answer to supervise's
// Deps.PhaseHolds is a function it leaves nil, which the field, an any, holds as no nil any, so
// the machine reads a nil function as no answer. Here a suspended implementer keeps the task a
// daemon with a workflow queued it for its phase; the operator resumes it, its shim connects, its
// agent is ready, and the shim's first prompt is that task. Read as an answer, the nil function
// was called there, and the panic ended the daemon.
func TestADaemonWithNoWorkflowSendsAPendingTaskThatNamesAPhase(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	issue := cfg.Project + "-7"
	token, err := claim.NewToken(project, issue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	putClaim(t, cfg, supervise.Claim{
		Token: token, Project: project, Tree: issue, Issue: issue, Role: claim.RoleImplementer, Generation: 1,
		State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByOperator,
		Session: "ses_" + string(token), SessionFile: "/sessions/" + string(token) + ".jsonl", PluginContract: api.DaemonAPIVersion(),
	})
	const task = "Implement the change."
	kept := supervise.Delivery{ID: "outbox:7", Task: task, Generation: 1, Phase: phase.Implementing, QueuedAt: time.Now().UTC()}
	ctx := context.Background()
	st, err := store.Open(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	if err := st.PutDelivery(ctx, token, kept); err != nil {
		st.Close()
		t.Fatalf("keep the implementer's task: %v", err)
	}
	st.Close()
	writePrompt(t, cfg, token)

	rt, daemonBuilt := fake.NewRuntime(), &built{}
	d := startDaemon(t, cfg, fakeRuntime(rt, daemonBuilt))
	if status, body := d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/resume", nil, true); status != http.StatusAccepted {
		t.Fatalf("the operator's resume = %d, want 202; body %s", status, body)
	}
	testwait.Eventually(t, "the resume to launch the implementer", func() bool {
		for _, call := range rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token {
				return true
			}
		}
		return false
	})
	launch := lastLaunch(t, rt, token)
	sh := dialShim(t, daemonBuilt.address, launch.BootToken)
	registerReady(t, d, launch)

	prompt := sh.prompt()
	if prompt.DeliveryID != kept.ID || !strings.Contains(prompt.Message, task) {
		t.Fatalf("the implementer's first prompt = %+v, want the kept task %s, %q", prompt, kept.ID, task)
	}
}
