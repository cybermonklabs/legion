//go:build e2e

package daemon

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestAFutureRoleCannotCompleteTheCurrentPhase drives both roles through their real Legion tool.
func TestAFutureRoleCannotCompleteTheCurrentPhase(t *testing.T) {
	issuer, identity := firstMessageIdentity(t)
	r := startRig(t, rigOptions{script: "scripts/e2e/first-message-completion.sh", model: rigModelStandin, dispatch: true,
		listenerBinary: testbuild.EnvoyBinary(t, "./cmd/listener"), dispatchTokenFile: identity,
		listenerEnv: []string{"ENVOY_OIDC_ISSUER=" + issuer, "ENVOY_OIDC_AUDIENCE=" + firstMessageAudience,
			"ENVOY_OIDC_ACCOUNTS=" + firstMessageDispatchPrincipal, "ENVOY_DISPATCH_PRINCIPAL=" + firstMessageDispatchPrincipal}})
	dispatchCall(t, r.scratch.base, http.MethodPost, "/api/v1/projects", map[string]string{"key": r.cfg.Project, "name": "First-message completion proof"}, nil)
	dispatchCall(t, r.scratch.base, http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository", map[string]any{"repo": liveRepo}, nil)
	var created struct {
		Key string `json:"key"`
	}
	dispatchCall(t, r.scratch.base, http.MethodPost, "/api/v1/issues", map[string]any{"project": r.cfg.Project, "title": "Completion proof"}, &created)
	issue := created.Key
	if issue == "" || !claim.KeyOfProject(r.cfg.Project, issue) {
		t.Fatalf("issue %q is not in %s", issue, r.cfg.Project)
	}
	dispatchCall(t, r.scratch.base, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": "in_progress", "labels": []string{"legion"}}, nil)
	r.cfg.DispatchURL, r.cfg.DispatchTokenFile = r.scratch.base, r.rt.dispatchTokenFile
	completion := &lateCompletionLive{liveAgentProof: r.liveAgentProof, key: issue, title: "Completion proof", number: 123,
		home: r.home, profile: r.profile, dispatch: &handoffDispatch{scratchDispatch: r.scratch, client: &http.Client{Timeout: 10 * time.Second}}}
	completion.initWorkspace(t.TempDir())
	completion.serveGitHub()
	r.githubAPI = completion.github.url
	model := newCompletionStandin(t, rigModelProvider, runtime.BackendOmp)
	models := filepath.Join(r.home, ".omp", "profiles", r.profile, "agent", "models.yml")
	body, err := os.ReadFile(models)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(body), r.standin.url) != 1 {
		t.Fatalf("profile does not name the rig model once: %s", body)
	}
	writeProofFile(t, models, strings.Replace(string(body), r.standin.url, model.url, 1))
	ownerCall := model.arm("Prove the first message.", map[string]any{"op": "handoff_complete", "summary": "Implemented and pushed the change."}, true)
	defer ownerCall.release()
	message := "UNASSIGNED-COMPLETION-" + issue
	testerCall := model.arm(message, map[string]any{"op": "handoff_complete", "summary": "Testing is complete.", "verdict": "pass"}, true)
	defer testerCall.release()
	implementer, tester := r.token(issue, claim.RoleImplementer), r.token(issue, claim.RoleTester)
	r.seed(rigSeed{issue: issue, phase: phase.Implementing, role: claim.RoleImplementer, task: "Prove the first message."})
	seedFirstMessagePlan(t, r, issue, implementer)
	if err := r.st.PutDelivery(context.Background(), implementer, supervise.Delivery{ID: "first-message-owner", Task: "Prove the first message.", PlanTask: "p",
		Generation: 1, Phase: phase.Implementing, QueuedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: issue, Repo: liveRepo,
			Number: completion.number, Branch: "legion/" + issue, HeadSHA: completion.head, Base: "main", Failing: []string{},
			Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean})
	}); err != nil {
		t.Fatal(err)
	}
	assertFirstMessageClaimVisible(t, r, implementer)
	assertNoFirstMessageClaim(t, r, tester)
	r.boot()
	ownerCall.awaitReached(t, 3*time.Minute)
	owner, found := r.heldClaim(implementer)
	if !found || owner.Session == "" {
		t.Fatal("the implementer has no session")
	}
	if err := rigPublishKept(testwait.Context(t), r.front.url, r.listenerToken, "notifications.role."+string(tester), message, nil, "completion-"+issue); err != nil {
		t.Fatal(err)
	}
	firstMessageAwaitInput(t, r, tester, message)
	testerCall.awaitReached(t, 3*time.Minute)
	future, found := r.heldClaim(tester)
	if !found || future.Session == "" {
		t.Fatal("the tester has no session")
	}
	beforeFacts := firstMessageCompletionFacts(t, r, issue)
	if beforeFacts != 0 {
		t.Fatalf("the fixture already has %d completion facts, want none", beforeFacts)
	}
	completion.writeRecord(future.Session, "test")
	testerCall.release()
	answer := testerCall.awaitResult(t, 3*time.Minute)
	if !answer.isError || !strings.Contains(answer.text, "HANDOFF_NO_RUN") {
		t.Fatalf("future tester's completion = error %t, %s; want HANDOFF_NO_RUN", answer.isError, answer.text)
	}
	if got := r.issue(issue).Phase; got != phase.Implementing {
		t.Fatalf("future tester advanced %s to %s", issue, got)
	}
	if _, err := r.st.Pool().Exec(testwait.Context(t), `insert into processed_events (source, event_id) values ('api', $1)`, "handoff:"+issue+":planted"); err != nil {
		t.Fatalf("plant a forbidden completion fact: %v", err)
	}
	if got := firstMessageCompletionFacts(t, r, issue); got != beforeFacts {
		t.Fatalf("future tester changed completion facts from %d to %d; want no fact", beforeFacts, got)
	}
	completion.writeRecord(owner.Session, "implement")
	ownerCall.release()
	answer = ownerCall.awaitResult(t, 3*time.Minute)
	if answer.isError {
		t.Fatalf("the implementer's completion was refused: %s", answer.text)
	}
	r.await("the real implementer completion to open testing", 3*time.Minute, func() bool { return r.issue(issue).Phase == phase.Testing })
	if got := firstMessageCompletionFacts(t, r, issue); got != beforeFacts+1 {
		t.Fatalf("the implementer's accepted completion left %d facts, want %d", got, beforeFacts+1)
	}
}

func firstMessageCompletionFacts(t *testing.T, r *rig, issue string) int {
	t.Helper()
	var count int
	if err := r.st.Pool().QueryRow(testwait.Context(t),
		"select count(*) from processed_events where source = 'api' and event_id like $1", "handoff:"+issue+":%").Scan(&count); err != nil {
		t.Fatalf("read completion facts for %s: %v", issue, err)
	}
	return count
}
