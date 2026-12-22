package daemon

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	coredaemon "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/sqlcheck"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// everyFactType is one zero value of every fact type of package intake: the types the guard of
// fact scopes applies (TestNoTreeScopedFactTypeFallsBack). A type intake adds is missing here until
// someone adds it, and the guard's walk of intake's source fails naming it.
var everyFactType = []intake.Fact{
	intake.PullRequestOpened{}, intake.PullRequestSynchronized{}, intake.PullRequestReview{}, intake.PullRequestChecks{},
	intake.PullRequestMergeability{}, intake.PullRequestMergeStateUnread{}, intake.PullRequestReviewRequests{}, intake.PullRequestDraft{},
	intake.PullRequestMerged{}, intake.PullRequestClosed{}, intake.PullRequestDequeued{},
	intake.PullRequestConflictSeen{}, intake.PullRequestUnwatched{}, intake.PullRequestStreamRead{}, intake.Push{}, intake.ListenerWake{},
	intake.DefectReport{}, intake.DefectWithdrawal{}, intake.Handover{}, intake.DispatchIssue{}, intake.DispatchArtifact{},
	intake.GateAboveDispatch{}, intake.PendingBasisRead{}, intake.BasisChangesRead{}, intake.ReparentRead{},
	intake.DispatchAskOpened{}, intake.DispatchAskRestored{}, intake.DispatchAskClosed{}, intake.DispatchAskReply{},
	intake.DispatchApprovalMoved{}, intake.DispatchClaim{}, intake.DispatchCheckState{}, intake.DispatchResultChanged{}, intake.MergeQueueReadDone{},
	intake.CloseChecksRead{}, intake.MergeSnapshotRead{}, intake.ForwardMergeComputed{}, intake.MergeRead{}, intake.MergeUnread{},
	intake.ConflictConfirmDone{}, intake.PullRequestLinkReadDone{}, intake.PullRequestBranchReadDone{},
	intake.StackedCarryReadDone{},
	intake.PullRequestMissing{}, intake.HandoffComplete{}, intake.BackwardMove{}, intake.RetryOrEscalate{},
	intake.RestartPhase{}, intake.SignOff{}, intake.GateRegistered{}, intake.PlanGiven{}, intake.TaskStopped{}, intake.TaskJoined{},
	intake.CloseRoot{}, intake.ClaimFailed{}, intake.RecoveryRefused{}, intake.SessionLost{}, intake.SessionStoreFault{}, intake.ClaimWriteRefused{},
	intake.MemoryGuardKill{}, intake.VolumeNearFull{}, intake.ClaimLaunched{}, intake.ClaimReady{}, intake.TaskConfirmed{},
	intake.GateRequestFound{}, intake.CatchUpApplied{}, intake.LingerExpired{}, intake.CheckReport{}, intake.CheckWakeDue{},
	intake.CheckLookEnded{}, intake.CheckBound{}, intake.RetroReport{}, intake.RetroBoundEnded{},
	intake.WorkerSilent{}, intake.WorkerBackgroundStalled{}, intake.ChildAdoption{}, intake.DispatchConsumerPosition{},
	intake.ControllerTick{}, intake.EntrySweep{}, intake.LingerDeadline{}, intake.OwedPass{}, intake.ProjectResumed{},
	intake.SignalDeadline{}, intake.P0BoundChanged{}, intake.ControllerMemoryGuardKill{}, intake.DaemonBooted{},
	intake.OwnersAcceptanceRepair{}, intake.ProjectUpdated{}, intake.ForeignIssue{},
	intake.RankDecisionRead{}, intake.RankExpired{}, intake.BasePush{}, intake.WaitDeclared{}, intake.WaitNews{}, intake.WaitDue{},
}

// intakeFactTypeNames is every type of package intake's production files with a namedIssue
// method, the method every fact has.
func intakeFactTypeNames(t *testing.T) []string {
	t.Helper()
	dir, err := testcheckout.Path(filepath.Join("..", "intake"))
	if err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var names []string
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		source, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		file, err := parser.ParseFile(fset, name, source, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, decl := range file.Decls {
			function, ok := decl.(*ast.FuncDecl)
			if !ok || function.Recv == nil || function.Name.Name != "namedIssue" || len(function.Recv.List) != 1 {
				continue
			}
			receiver := function.Recv.List[0].Type
			if star, ok := receiver.(*ast.StarExpr); ok {
				receiver = star.X
			}
			if ident, ok := receiver.(*ast.Ident); ok {
				names = append(names, ident.Name)
			}
		}
	}
	slices.Sort(names)
	return names
}

// representative is fact's zero value with the fields it names its subject by set to the guard's
// seeded tree: an issue or its key (inside a gate's read too), a pull request's repository,
// number, branch and head, a claim, its role and generation, a listener wake's role claim. A
// Dispatch issue event is the common one, of a handed-over issue at work, and an ask's close an
// answer: the rare events that end other roots' waits (an issue leaving, a request closed
// unanswered) read other trees' steps by design and run exclusive by falling back. A fact so
// named takes that tree's key under intake.ScopeOf.
func representative(fact intake.Fact, issue, repo string, number int, branch, head string, role claim.Token, run record.StepRef) intake.Fact {
	value := reflect.New(reflect.TypeOf(fact)).Elem()
	set := func(name string, to any) {
		if field := value.FieldByName(name); field.IsValid() && field.CanSet() && field.Type() == reflect.TypeOf(to) {
			field.Set(reflect.ValueOf(to))
		}
	}
	set("Issue", issue)
	set("Key", issue)
	set("Repo", repo)
	set("Number", number)
	set("Branch", branch)
	set("HeadSHA", head)
	set("Head", head)
	set("Claim", role)
	set("Token", role)
	set("Role", claim.RoleImplementer)
	set("Generation", uint64(1))
	set("PodUID", "pod-1")
	set("Read", intake.DispatchArtifact{Key: issue})
	switch fact.(type) {
	case intake.ListenerWake:
		set("Kind", intake.ListenerWakeRole)
		set("Role", string(role))
		set("At", time.Now().UTC())
	case intake.RecoveryRefused:
		set("Failed", intake.ClaimFailed{Issue: issue, Claim: role, Role: claim.RoleImplementer, Launch: 1})
		set("Tree", issue)
	case intake.DispatchIssue:
		set("Status", "in_progress")
		set("HandedOver", true)
		set("Seq", int64(2))
	case intake.DispatchCheckState:
		set("Seq", int64(2))
	case intake.DispatchAskClosed:
		set("State", "answered")
	case intake.WaitDeclared:
		set("Run", run)
	}
	return value.Interface().(intake.Fact)
}

// guardRuntime is copyRuntime's workflow runtime with a Dispatch that answers the boot's calls and
// 404 to every other request, so a fact whose read asks Dispatch reads nothing and fails no test.
func guardRuntime(t *testing.T, pool *store.Pool) *workflowRuntime {
	t.Helper()
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	registerProjectController(t, pool, "CAPTURE")
	board := func(w http.ResponseWriter, r *http.Request) {
		if servedBootCall(t, w, r, "CAPTURE") {
			return
		}
		http.Error(w, "not served", http.StatusNotFound)
	}
	cfg := config.Config{Project: "CAPTURE", DispatchURL: dispatchBoard(t, board), AdmissionCap: 2,
		Projects: map[string]config.Project{"CAPTURE": {}}}
	// As copyRuntime: the pool takes its daemon's own project's barrier, as the boot gives it.
	st.Pool().UseProject(cfg.Project)
	tokens := loginTokens{appauth.Implement: "legion-implementer[bot]", appauth.Review: "legion-reviewer[bot]"}
	w, err := openWorkflow(ctx, cfg, st, stateTestRun, "project-id", sharedScratchBroker().daemonTransport(cfg.Project, nil), nil, newRepositories(cfg.Project, cfg.RepositoryRenames),
		appauth.NewInstalled(), quietLogger(), tokens, repositoriesGitHub(t), nil, "", time.Now, nil, nil, ownActs{}, coredaemon.Limits{}, record.RecoveryStops{})
	if err != nil {
		t.Fatalf("open the workflow: %v", err)
	}
	w.bootID = "test-boot"
	return w
}

// Every fact type that intake.ScopeOf gives a tree scope applies under it: one fact of each type,
// named for a seeded live tree (its root in planning with a slot, an open pull request on its
// branch and a claim of its implementer), applied through intake.ApplyFact with the daemon's own
// handlers, falls back for no reason: not the write fence, not a project read under the tree
// scope (treelock.ErrNeedsExclusive), not a scope naming nothing recorded. A type whose own
// transaction runs admission's promotion pass, or reads tree state across the project, belongs in
// ScopeOf's exclusive rows; one that falls back here wastes a transaction on every fact in
// production, and the test names it. Nor may any of them send a read of tree state across the
// project under its tree scope that no guard refused (sqlcheck.Process, which traces the store's
// pool). The walk of intake's source holds everyFactType to every fact type, so a type added later
// is checked too. Errors a fact's handlers answer the representative fact are logged, not judged:
// the guard judges the scope, not the handlers. The controls: removing CatchUpApplied's exclusive
// row makes the test fail naming it, and the trace must see statements sent under a tree scope.
func TestNoTreeScopedFactTypeFallsBack(t *testing.T) {
	// Not parallel: the default logger, where the runner writes each fallback, is the process's.
	// The facts name the seeded tree's root, which is its own tree.
	const tree, member = "CAPTURE-1", "CAPTURE-1"
	var listed []string
	for _, fact := range everyFactType {
		listed = append(listed, reflect.TypeOf(fact).Name())
	}
	slices.Sort(listed)
	if walked := intakeFactTypeNames(t); !slices.Equal(walked, listed) {
		t.Fatalf("everyFactType lists %v, intake's facts are %v: add or drop a row", listed, walked)
	}
	pool := isolatedOutboxPool(t)
	w := guardRuntime(t, pool)
	seedTreesCoreProjects(t, pool, "CAPTURE")
	seedLiveTree(t, pool, tree)
	seedTickMirror(t, pool, tree, "in_progress", 1)
	head := strings.Repeat("a", 40)
	if _, err := pool.Exec(context.Background(), `insert into pull_requests (issue, repo, number, branch, base, head_sha, head_updated_at,
		failing, fix_attempts, blocked_attempts, check_runs, generation, snapshot, head_counted, state, mergeability, merge_sha)
		values ($1, 'acme/widgets', 42, $2, 'main', $3, now() - interval '1 hour', '[]', 0, 0, '[]', 1, '', '', 'open', 'MERGEABLE', '')`,
		tree, claim.IssueBranch(tree), head); err != nil {
		t.Fatalf("record the pull request: %v", err)
	}
	token, err := claim.ProjectToken("CAPTURE")
	if err != nil {
		t.Fatal(err)
	}
	role := claim.Token("legion-" + token + "-capture-1-implementer")
	if _, err := pool.Exec(context.Background(), `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak) values ($1, $2, $3, $4, 'implementer', 1, '', '', 'ready', 0, 0, 0, 0)`,
		string(role), token, tree, member); err != nil {
		t.Fatalf("record the claim: %v", err)
	}
	// A declared wait names a stored worker run, not the architect's planning entry.
	const waitIssue = "CAPTURE-2"
	seedTickIssue(t, pool, record.Issue{Key: waitIssue, Tree: waitIssue, Project: "CAPTURE", Repo: "acme/widgets",
		DefaultBranch: "main", GitHubRepo: "acme/widgets", Title: "worker wait", Phase: phase.Implementing,
		Status: "in_progress", Generation: 1})
	run := seedEntryRun(t, pool, waitIssue, claim.RoleImplementer, record.RunEntry{Entry: 1}, time.Time{}).Ref
	fallbacks := fallbackLines(t)
	// Not parallel, so the trace's records from here on are this test's.
	mark, scopedBefore := sqlcheck.Process.Mark(), sqlcheck.Process.Scoped()
	var scoped, failed []string
	for i, zero := range everyFactType {
		fact := representative(zero, member, "acme/widgets", 42, claim.IssueBranch(tree), head, role, run)
		if intake.ScopeOf(fact).Kind == treelock.KindExclusive {
			continue
		}
		name := reflect.TypeOf(fact).Name()
		scoped = append(scoped, name)
		if _, err := intake.ApplyFact(context.Background(), w.pool, "guard", fmt.Sprintf("guard-%d-%s", i, name), fact, w.handlers...); err != nil {
			failed = append(failed, fmt.Sprintf("%s: %v", name, err))
		}
	}
	var violations []string
	for _, line := range fallbacks() {
		violations = append(violations, line)
	}
	for _, read := range sqlcheck.Process.Since(mark) {
		if read.Refused {
			violations = append(violations, fmt.Sprintf("a read of tree state across the project under a tree scope that no guard refused: %s", read))
		}
	}
	if sent := sqlcheck.Process.Scoped() - scopedBefore; sent == 0 {
		t.Fatalf("the trace saw no statement sent under a tree scope while %d fact types applied under one: it cannot see their reads", len(scoped))
	}
	t.Logf("%d fact types took a tree scope: %v", len(scoped), scoped)
	if len(failed) != 0 {
		t.Logf("handlers answered errors for %d representative facts (not judged): %v", len(failed), failed)
	}
	if len(scoped) < 40 {
		t.Fatalf("only %d fact types took a tree scope, want the issue-named and pull request types: the guard named nothing recorded", len(scoped))
	}
	if len(violations) != 0 {
		t.Fatalf("fact types fell back from their tree scope, or read across trees under it, so ScopeOf owes them an exclusive row or their handlers a fix:\n%s",
			strings.Join(violations, "\n"))
	}
}
