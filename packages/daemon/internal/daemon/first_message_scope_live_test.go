//go:build e2e

package daemon

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestFirstMessageRejectsUnassignedAndUnknownLive waits for each real wake to be acknowledged.
func TestFirstMessageRejectsUnassignedAndUnknownLive(t *testing.T) {
	issuer, identity := firstMessageIdentity(t)
	r := startRig(t, rigOptions{script: "scripts/e2e/first-message-scope.sh", model: rigModelStandin, dispatch: true,
		listenerBinary: testbuild.EnvoyBinary(t, "./cmd/listener"), dispatchTokenFile: identity,
		listenerEnv: []string{"ENVOY_OIDC_ISSUER=" + issuer, "ENVOY_OIDC_AUDIENCE=" + firstMessageAudience,
			"ENVOY_OIDC_ACCOUNTS=" + firstMessageDispatchPrincipal, "ENVOY_DISPATCH_PRINCIPAL=" + firstMessageDispatchPrincipal}})
	dispatchCall(t, r.scratch.base, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": r.cfg.Project, "name": "First-message scope proof"}, nil)
	var created struct {
		Key string `json:"key"`
	}
	dispatchCall(t, r.scratch.base, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": r.cfg.Project, "title": "First-message scope proof"}, &created)
	issue := created.Key
	// The scratch issue's project must match the daemon for an unassigned role to exercise its guard.
	if !claim.KeyOfProject(r.cfg.Project, issue) {
		t.Fatalf("scratch issue %s is not in daemon project %s", issue, r.cfg.Project)
	}
	implementer, tester, merger := r.token(issue, claim.RoleImplementer), r.token(issue, claim.RoleTester), r.token(issue, claim.RoleMerger)
	r.seed(rigSeed{issue: issue, phase: phase.Implementing, role: claim.RoleImplementer, task: "Implement the issue."})
	seedFirstMessagePlan(t, r, issue, implementer)
	dispatchCall(t, r.scratch.base, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": "FOREIGN", "name": "Other project"}, nil)
	var foreignCreated struct {
		Key string `json:"key"`
	}
	dispatchCall(t, r.scratch.base, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "FOREIGN", "title": "Other project's live issue"}, &foreignCreated)
	if !claim.KeyOfProject("FOREIGN", foreignCreated.Key) {
		t.Fatalf("other project's scratch issue = %q", foreignCreated.Key)
	}
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutIssue(ctx, tx, record.Issue{
			Key: foreignCreated.Key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo,
			Tree: foreignCreated.Key, Project: "FOREIGN", Title: "Other project's live issue",
			Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
			Rank: "U", LastDispatchSeq: 1, HandedOver: true,
		})
	}); err != nil {
		t.Fatalf("seed other project's issue: %v", err)
	}
	foreignOwner, err := claim.NewToken("foreign", foreignCreated.Key, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	seedFirstMessagePlan(t, r, foreignCreated.Key, foreignOwner)
	var foreignTasks int
	if err := r.st.Pool().QueryRow(testwait.Context(t), `select count(*) from issues i join plan_tasks p on p.issue = i.key
		where i.key = $1 and i.project = 'FOREIGN' and p.state = 'running'`, foreignCreated.Key).Scan(&foreignTasks); err != nil {
		t.Fatalf("read the other project's issue and task: %v", err)
	}
	if foreignTasks != 1 {
		t.Fatalf("other project's running tasks = %d, want 1", foreignTasks)
	}
	assertFirstMessageClaimVisible(t, r, implementer)
	r.boot()
	r.awaitReady(implementer)

	missing, err := claim.NewToken(r.project, r.cfg.Project+"-999999", claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	foreignProject, err := claim.NewToken("foreign", issue, claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	foreignIssue, err := claim.NewToken(r.project, foreignCreated.Key, claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	foreignRole, err := claim.NewToken("foreign", foreignCreated.Key, claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	for _, token := range []claim.Token{merger, missing, foreignProject, foreignIssue, foreignRole} {
		text := "FIRST-SCOPE-" + string(token)
		if err := rigPublishKept(testwait.Context(t), r.front.url, r.listenerToken, "notifications.role."+string(token), text, nil, "scope-"+string(token)); err != nil {
			t.Fatal(err)
		}
		firstMessageAwaitWakeAck(t, r, token)
		if token == foreignRole {
			if _, err := r.st.Pool().Exec(testwait.Context(t), `insert into claims
				(token, project, tree, issue, role, generation, session, session_file, state, suspended_by,
				 serving_generation, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
				values ($1, 'foreign', $2, $2, 'tester', 1, 'planted', '', 'suspended', 'released', 1, 0, 0, 0, 0)`,
				string(token), foreignCreated.Key); err != nil {
				t.Fatalf("plant a foreign-project claim: %v", err)
			}
		}
		var queued int
		if err := r.st.Pool().QueryRow(testwait.Context(t), `select count(*) from outbox
			where kind = 'supervise' and payload->>'op' = 'start'
			and payload->>'wakeKind' = 'role_message' and payload->>'wakeDetail' = $1`, string(token)).Scan(&queued); err != nil {
			t.Fatalf("read queued starts for %s: %v", token, err)
		}
		if queued != 0 {
			t.Fatalf("%s has %d queued first-message starts, want none", token, queued)
		}
		assertNoFirstMessageClaim(t, r, token)
		var allClaims int
		if err := r.st.Pool().QueryRow(testwait.Context(t), `select count(*) from claims where token = $1`, string(token)).Scan(&allClaims); err != nil {
			t.Fatalf("read all projects' claims for %s: %v", token, err)
		}
		if allClaims != 0 {
			t.Fatalf("%s has %d claims across all projects, want none", token, allClaims)
		}
		assertNoFirstMessageClaim(t, r, tester)
	}

	// A valid future tester, published through the same listener and read by the same checks,
	// must start. This is the positive control for the no-start cases above.
	text := "FIRST-SCOPE-VALID-" + issue
	if err := rigPublishKept(testwait.Context(t), r.front.url, r.listenerToken, "notifications.role."+string(tester), text, nil, "scope-valid-"+issue); err != nil {
		t.Fatal(err)
	}
	firstMessageAwaitWakeAck(t, r, tester)
	firstMessageAwaitInput(t, r, tester, text)
	waitFirstMessageStartSettled(t, r, issue, tester)
	assertOneFirstMessageProcess(t, r, tester)
}
