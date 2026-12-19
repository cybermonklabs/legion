package api

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// The trees of the cases below: followOld is the parked tree an architect claim of followMember
// still names, and followNew the live tree followMember's record stands in, as INFRA-7055's
// architect named INFRA-6725 while its record stood in INFRA-6722.
const (
	followOld     = "LEGION-725"
	followNew     = "LEGION-722"
	followMember  = "LEGION-755"
	followSession = "ses_architect_755"
)

// followHarness is the API over the harness's supervisor with the grants it mints in hand, so a
// case reads the tree a grant carries. The live tree's root runs with its lifecycle open, the
// parked tree's root is in backlog with its linger run out, and followMember is recorded in
// recorded. Its architect claim is launched in followOld and ready on followSession.
func followHarness(t *testing.T, recorded record.Issue) (*harness, *credential.Grants, claim.Token) {
	t.Helper()
	h := newHarness(t)
	grants := credential.New(nil)
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken, Controller: h.store,
		Pool: h.store.Pool(), Record: record.NewStore(), Releaser: h.runtime, Trees: h.store, Grants: grants,
		Handlers: []intake.Handler{&phaseRestarter{}},
	}).Handler
	lingered := time.Now().Add(-time.Hour)
	h.recordIssue(record.Issue{Key: followNew, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: followNew,
		Project: testDispatchProject, Title: followNew, Phase: phase.Planning, Generation: 1, Status: "in_progress", HandedOver: true, Rank: "A"})
	h.openTree(t, testDispatchProject, followNew)
	h.recordIssue(record.Issue{Key: followOld, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: followOld,
		Project: testDispatchProject, Title: followOld, Phase: phase.Done, Generation: 3, Status: "backlog", HandedOver: true, Rank: "C",
		LingerUntil: &lingered})
	h.recordIssue(recorded)
	token, _ := h.launchIn(followOld, followMember, claim.RoleArchitect)
	h.ready(token, followSession, 1)
	return h, grants, token
}

// adoptedMember is followMember's record in tree under parent, admitted at its fourth run, as a
// release's adoption out of a parked tree leaves it while it waits on what holds it.
func adoptedMember(tree, parent string) record.Issue {
	return record.Issue{Key: followMember, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: tree,
		Project: testDispatchProject, Title: followMember, Parent: record.ParentOf(parent), Phase: phase.Admitted, Generation: 4,
		Status: "todo", Rank: "B"}
}

// suspendedByDaemon suspends token's claim as the daemon does when the old tree's suspend stops it,
// keeping its session.
func suspendedByDaemon(t *testing.T, h *harness, token claim.Token) {
	t.Helper()
	m, _ := h.supervisor.Machine(token)
	if err := m.Handle(h.ctx, supervise.RequestSuspend{Claim: token, Reason: followMember + " left tree " + followOld, By: supervise.SuspendedByDaemon}); err != nil {
		t.Fatalf("suspend %s as the daemon: %v", token, err)
	}
	if got := h.stored(token); got.State != supervise.StateSuspended || got.Tree != followOld || got.Session != followSession {
		t.Fatalf("the architect after the daemon's suspend = %s in %s on %q, want suspended in %s on %s", got.State, got.Tree, got.Session, followOld, followSession)
	}
}

// stoppedByOperator stops token's claim through the operator's route, which retires it with its
// session kept.
func stoppedByOperator(t *testing.T, h *harness, token claim.Token) {
	t.Helper()
	if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/stop", nil); recorder.Code != http.StatusOK {
		t.Fatalf("the operator's stop = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	if got := h.stored(token); got.State != supervise.StateRetired || got.Tree != followOld || got.Session != followSession {
		t.Fatalf("the architect after the operator's stop = %s in %s on %q, want retired in %s on %s", got.State, got.Tree, got.Session, followOld, followSession)
	}
}

// lastLaunchTree is the tree of the latest launch the runtime was asked to make of token, with the
// session file a resume of it named ("" for a launch in a new session).
func lastLaunchTree(t *testing.T, h *harness, token claim.Token) (tree, resumed string) {
	t.Helper()
	calls := h.runtime.Calls()
	for i := len(calls) - 1; i >= 0; i-- {
		if (calls[i].Method == "Spawn" || calls[i].Method == "Resume") && calls[i].Spec.Claim == token {
			return calls[i].Spec.Tree, calls[i].Spec.ResumeSessionFile
		}
	}
	t.Fatalf("no launch of %s was made", token)
	return "", ""
}

// grantTree registers session on token's latest launch, mints a grant through the grants route as
// the agent does, naming tree, and answers the tree the grant carries.
func grantTree(t *testing.T, h *harness, grants *credential.Grants, token claim.Token, session, tree string) string {
	t.Helper()
	registered := h.registered(h.bootToken(token), session)
	recorder := h.request(http.MethodPost, "/legion/v1/grants", GrantRequest{SessionID: session, Secret: registered.Secret, Tree: tree, Issue: followMember}, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("mint a grant of %s in tree %s = %d, want 200; body %s", token, tree, recorder.Code, recorder.Body)
	}
	var response GrantResponse
	decodeInto(t, recorder, &response)
	grant, err := grants.Redeem(response.GrantID)
	if err != nil {
		t.Fatalf("redeem the grant of %s: %v", token, err)
	}
	return grant.Tree
}

// followStart is one request that starts a claim that runs nothing, from the state start leaves the
// claim in; fresh is whether it starts the claim in a new session.
type followStart struct {
	name  string
	start func(t *testing.T, h *harness, token claim.Token)
	ask   func(t *testing.T, h *harness, token claim.Token) int
	fresh bool
}

func followStarts() []followStart {
	controller := func(route string) func(t *testing.T, h *harness, token claim.Token) int {
		return func(t *testing.T, h *harness, _ claim.Token) int {
			return askAgentAction(t, h, route, followMember, claim.RoleArchitect).Code
		}
	}
	operator := func(path string, body any) func(t *testing.T, h *harness, token claim.Token) int {
		return func(t *testing.T, h *harness, token claim.Token) int {
			return h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/"+path, body).Code
		}
	}
	return []followStart{
		{"the controller's resume_agent", suspendedByDaemon, controller("/legion/v1/agents/resume"), false},
		{"the operator's resume", suspendedByDaemon, operator("resume", nil), false},
		{"the controller's retry of a retired architect", stoppedByOperator, controller("/legion/v1/agents/retry"), false},
		{"the operator's retry of a retired architect", stoppedByOperator, operator("retry", RetryRequest{}), false},
		{"the controller's fresh_session", suspendedByDaemon, controller("/legion/v1/claims/fresh-session"), true},
		{"the operator's retry --fresh-session", suspendedByDaemon, operator("retry", RetryRequest{FreshSession: true}), true},
	}
}

// An architect claim that runs nothing and still names the tree its issue left — suspended by the
// old tree's stop, or retired — while its issue's record stands in a live tree is re-pointed to
// that tree by every request that starts it: the controller's resume_agent, retry and fresh_session,
// and the operator's resume, retry and retry --fresh-session. It launches there, its resume or
// retry in the session it recorded, and a grant minted for its agent carries the live tree, which
// the routes that scope by the grant's tree (release_children, sign_off) read (INFRA-7055,
// INFRA-7180).
//
// The control is each route as it stood at legion-v30.21.1: the claim starts again in the old
// tree, and its grant carries the old tree.
func TestEveryStartOfAClaimThatRunsNothingFollowsItsIssuesTree(t *testing.T) {
	for _, tc := range followStarts() {
		t.Run(tc.name, func(t *testing.T) {
			h, grants, token := followHarness(t, adoptedMember(followNew, followNew))
			tc.start(t, h, token)

			if code := tc.ask(t, h, token); code != http.StatusOK && code != http.StatusAccepted {
				t.Fatalf("the start = %d, want it run", code)
			}
			got := startEnded(h, token)
			if got.Tree != followNew || got.Issue != followMember {
				t.Fatalf("the architect after the start names tree %s of %s, want tree %s of %s", got.Tree, got.Issue, followNew, followMember)
			}
			tree, resumed := lastLaunchTree(t, h, token)
			if tree != followNew {
				t.Fatalf("the start launched the architect in tree %s, want %s", tree, followNew)
			}
			session := followSession
			switch {
			case tc.fresh && (got.Session == followSession || resumed != ""):
				t.Fatalf("the fresh session launched on session %q resuming %q, want a new session", got.Session, resumed)
			case tc.fresh:
				session = "ses_architect_755_fresh"
			case got.Session != followSession || resumed != "/sessions/"+followSession+".jsonl":
				t.Fatalf("the start launched the architect on session %q resuming %q, want its own session %s resumed", got.Session, resumed, followSession)
			}
			if tree := grantTree(t, h, grants, token, session, followNew); tree != followNew {
				t.Fatalf("a grant of the started architect carries tree %s, want %s", tree, followNew)
			}
		})
	}
}

// The re-point is no move of its own. A claim whose issue stands in the tree it names keeps that
// tree: the controller's resume starts it where it stood.
func TestAResumeKeepsTheTreeOfAClaimWhoseIssueDidNotMove(t *testing.T) {
	h, grants, token := followHarness(t, adoptedMember(followOld, followOld))
	suspendedByDaemon(t, h, token)

	if code := askAgentAction(t, h, "/legion/v1/agents/resume", followMember, claim.RoleArchitect).Code; code != http.StatusAccepted {
		t.Fatalf("the controller's resume = %d, want 202", code)
	}
	if got := startEnded(h, token); got.Tree != followOld {
		t.Fatalf("the architect after the resume names tree %s, want %s, its issue's", got.Tree, followOld)
	}
	if tree, _ := lastLaunchTree(t, h, token); tree != followOld {
		t.Fatalf("the resume launched the architect in tree %s, want %s", tree, followOld)
	}
	if tree := grantTree(t, h, grants, token, followSession, followOld); tree != followOld {
		t.Fatalf("a grant of the resumed architect carries tree %s, want %s", tree, followOld)
	}
}

// A claim that still runs a process is not re-pointed by a request that reaches it: only a claim
// that runs nothing moves (supervise.Machine.Retree), so the operator's task for a ready architect
// is sent where it runs, in the old tree, and the claim keeps naming it until something stops it.
func TestARunningClaimIsNotRePointedByARequestThatReachesIt(t *testing.T) {
	h, _, token := followHarness(t, adoptedMember(followNew, followNew))

	if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/deliver", DeliverRequest{Task: "Carry on."}); recorder.Code != http.StatusOK {
		t.Fatalf("the operator's deliver = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	if got := startEnded(h, token); got.Tree != followOld || got.RunsNothing() {
		t.Fatalf("the running architect after the deliver = %s in tree %s, want it still running in %s", got.State, got.Tree, followOld)
	}
	m, _ := h.supervisor.Machine(token)
	if err := m.Retree(h.ctx, followNew); err == nil {
		t.Fatalf("Retree of the running architect to %s took it, want a wait while its process runs", followNew)
	}
	if got := h.stored(token); got.Tree != followOld {
		t.Fatalf("the running architect is stored in tree %s, want %s", got.Tree, followOld)
	}
}

// A claim is re-pointed only into a tree that runs (record.TreeRunning). A child handed over as a
// root of its own that admission has not promoted yet is a live tree (record.TreeLive counts a root
// waiting in the line), but its tree has no lifecycle until the promotion opens one, and a launch
// binds the lifecycle of the tree its claim names (store.Store.AdmitClaim): re-pointed there, the
// resume would be refused ErrLifecycleAbsent. So the controller's resume starts the claim where it
// stands, and the promotion's own start re-points it (the daemon outbox's start).
func TestAClaimIsNotRePointedIntoATreeThatDoesNotRunYet(t *testing.T) {
	handedOver := record.Issue{Key: followMember, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: followMember,
		Project: testDispatchProject, Title: followMember, Phase: phase.Admitted, Generation: 4, Status: "todo", HandedOver: true,
		HandedOverFrom: followOld, Rank: "B"}
	h, _, token := followHarness(t, handedOver)
	suspendedByDaemon(t, h, token)
	var live, running bool
	if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if live, err = record.TreeLive(ctx, record.NewStore(), tx, handedOver, config.DesignGateRootIssues.Steps()); err != nil {
			return err
		}
		running, err = record.TreeRunning(ctx, record.NewStore(), tx, handedOver, config.DesignGateRootIssues.Steps())
		return err
	}); err != nil || !live || running {
		t.Fatalf("the handed-over root's tree is live %t and running %t, %v; want live and not running: this case is of that tree", live, running, err)
	}
	probe := h.stored(token)
	probe.Tree = followMember
	if _, err := h.store.AdmitClaim(h.ctx, probe); !errors.Is(err, treelifecycle.ErrLifecycleAbsent) {
		t.Fatalf("a launch's admission of the claim in tree %s = %v, want ErrLifecycleAbsent: a re-point there strands the launch", followMember, err)
	}

	if code := askAgentAction(t, h, "/legion/v1/agents/resume", followMember, claim.RoleArchitect).Code; code != http.StatusAccepted {
		t.Fatalf("the controller's resume = %d, want 202", code)
	}
	if got := startEnded(h, token); got.Tree != followOld || got.Session != followSession {
		t.Fatalf("the architect after the resume names tree %s on session %q, want %s on %s", got.Tree, got.Session, followOld, followSession)
	}
	if tree, _ := lastLaunchTree(t, h, token); tree != followOld {
		t.Fatalf("the resume launched the architect in tree %s, want %s", tree, followOld)
	}
}
