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
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestAStoppedTaskCannotTakeAFirstMessageQueuedDuringPause changes the task after the wake is queued.
func TestAStoppedTaskCannotTakeAFirstMessageQueuedDuringPause(t *testing.T) {
	issuer, identity := firstMessageIdentity(t)
	r := startRig(t, rigOptions{script: "scripts/e2e/first-message-revalidate.sh", model: rigModelStandin, dispatch: true,
		listenerBinary: testbuild.EnvoyBinary(t, "./cmd/listener"), dispatchTokenFile: identity,
		listenerEnv: []string{"ENVOY_OIDC_ISSUER=" + issuer, "ENVOY_OIDC_AUDIENCE=" + firstMessageAudience,
			"ENVOY_OIDC_ACCOUNTS=" + firstMessageDispatchPrincipal, "ENVOY_DISPATCH_PRINCIPAL=" + firstMessageDispatchPrincipal}})
	// The operator pause is available under Kubernetes; the rig still runs local worker processes.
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
	dispatchCall(t, r.scratch.base, http.MethodPost, "/api/v1/projects", map[string]string{"key": r.cfg.Project, "name": "First-message revalidation proof"}, nil)
	newIssue := func(title string) string {
		var result struct {
			Key string `json:"key"`
		}
		dispatchCall(t, r.scratch.base, http.MethodPost, "/api/v1/issues", map[string]any{"project": r.cfg.Project, "title": title}, &result)
		if result.Key == "" || !claim.KeyOfProject(r.cfg.Project, result.Key) {
			t.Fatalf("issue %q is not in %s", result.Key, r.cfg.Project)
		}
		return result.Key
	}
	stopped, live := newIssue("stop after wake"), newIssue("stay live after wake")
	r.seed(rigSeed{issue: stopped, phase: phase.Implementing, role: claim.RoleImplementer, task: "Implement the stopped issue."},
		rigSeed{issue: live, phase: phase.Implementing, role: claim.RoleImplementer, task: "Implement the live issue."})
	for _, issue := range []string{stopped, live} {
		implementer := r.token(issue, claim.RoleImplementer)
		seedFirstMessagePlan(t, r, issue, implementer)
		assertFirstMessageClaimVisible(t, r, implementer)
	}
	r.boot()
	for _, issue := range []string{stopped, live} {
		r.awaitReady(r.token(issue, claim.RoleImplementer))
	}
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/project/pause", api.OperatorPauseRequest{Reason: "first-message proof"}, true)
	if status != http.StatusOK {
		t.Fatalf("pause = %d %s", status, body)
	}

	rows := map[string]int64{}
	for _, issue := range []string{stopped, live} {
		token := r.token(issue, claim.RoleTester)
		text := "FIRST-PAUSED-" + issue
		if err := rigPublishKept(testwait.Context(t), r.front.url, r.listenerToken, "notifications.role."+string(token), text, nil, "paused-"+issue, rigLaunchSession); err != nil {
			t.Fatal(err)
		}
		firstMessageAwaitWakeAck(t, r, token, true, 0)
		rows[issue] = firstMessageQueuedStart(t, r, issue, token)
		assertNoFirstMessageClaim(t, r, token)
	}
	if err := store.Transact(testwait.Context(t), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		due, err := r.records.DueRows(ctx, tx, r.cfg.Project, "", nil, time.Now().Add(time.Hour))
		if err != nil {
			return err
		}
		for _, row := range due {
			if row.ID == rows[stopped] || row.ID == rows[live] {
				t.Fatalf("paused first-message row %d is due", row.ID)
			}
		}
		return r.records.StopTask(ctx, tx, stopped, 1, "p", "stopped during the proof")
	}); err != nil {
		t.Fatal(err)
	}
	status, body = r.d.request(http.MethodPost, "/legion/v1/operator/project/resume", nil, true)
	if status != http.StatusOK {
		t.Fatalf("resume = %d %s", status, body)
	}

	r.await("the stopped task's queued start to be decided", 3*time.Minute, func() bool {
		var exists bool
		if err := r.st.Pool().QueryRow(testwait.Context(t), "select exists(select 1 from outbox where id = $1)", rows[stopped]).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		return !exists
	})
	assertNoFirstMessageClaim(t, r, r.token(stopped, claim.RoleTester))
	liveTester := r.token(live, claim.RoleTester)
	firstMessageAwaitInput(t, r, liveTester, "FIRST-PAUSED-"+live)
	waitFirstMessageStartSettled(t, r, live, liveTester)
	assertOneFirstMessageProcess(t, r, liveTester)
}

func firstMessageQueuedStart(t *testing.T, r *rig, issue string, token claim.Token) int64 {
	t.Helper()
	var id int64
	r.await("the first-message start for "+string(token)+" to be queued", 3*time.Minute, func() bool {
		err := r.st.Pool().QueryRow(testwait.Context(t), `select id from outbox where issue = $1 and kind = 'supervise'
			and payload->>'op' = 'start' and payload->>'wakeKind' = 'role_message' and payload->>'wakeDetail' = $2`, issue, string(token)).Scan(&id)
		if err == pgx.ErrNoRows {
			return false
		}
		if err != nil {
			t.Fatal(err)
		}
		return true
	})
	return id
}
