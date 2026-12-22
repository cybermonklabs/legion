package daemon

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// factOutcome is what intake.ApplyFact answered for one fact.
type factOutcome struct {
	result intake.Result
	err    error
}

// refusal is the code of the outcome's refusal, "" for a fact that was taken.
func (o factOutcome) refusal() string {
	if o.result.Refusal == nil {
		return ""
	}
	return o.result.Refusal.Code
}

// applyingOutcome applies fact on pool with handlers, marked as source's id, on a goroutine of its
// own, and answers what ApplyFact answered.
func applyingOutcome(ctx context.Context, pool store.TxPool, source, id string, fact intake.Fact, handlers ...intake.Handler) <-chan factOutcome {
	done := make(chan factOutcome, 1)
	go func() {
		result, err := intake.ApplyFact(pg.InClass(ctx, pg.ClassFacts), pool, source, id, fact, handlers...)
		done <- factOutcome{result: result, err: err}
	}()
	return done
}

func receiveOutcome(t *testing.T, what string, done <-chan factOutcome) factOutcome {
	t.Helper()
	select {
	case outcome := <-done:
		return outcome
	case <-time.After(crossWait):
		t.Fatalf("%s did not end", what)
		return factOutcome{}
	}
}

// projectEngine is a workflow engine of project's daemon over the project's records, as a daemon of
// a database every project shares runs it.
func projectEngine(project string) *workflow.Engine {
	return workflow.New(projectRecords{Store: record.NewStore(), project: project}, workflow.Config{Project: project, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
}

// waitsOnAncestorOrBarrier says whether a backend of pool's database waits on the tree key of
// ancestor or on any project's barrier.
func waitsOnAncestorOrBarrier(t *testing.T, pool *store.Pool, ancestor string) bool {
	t.Helper()
	var waits bool
	if err := pool.QueryRow(context.Background(), `select exists (select 1 from pg_locks where not granted and locktype = 'advisory'
		and database = (select oid from pg_database where datname = current_database()) and objsubid = 2
		and (classid = 1208004 or (classid = 1208003 and objid::bigint = (hashtext('tree/' || $1)::bigint & 4294967295))))`,
		ancestor).Scan(&waits); err != nil {
		t.Fatalf("read the waits on %s's key and the barriers: %v", ancestor, err)
	}
	return waits
}

// restingVariant is one run of TestCrossTreeOperationsStayCorrect's resting subtest.
type restingVariant struct {
	name string
	// root is the registering root, of tree B, whose project its key names.
	root string
	// signOffExclusive runs the sign-off as an exclusive operation of A's project.
	signOffExclusive bool
	// registrationFallsBack plants, before the registration's handlers, a write of a tree it does
	// not hold, so its shared attempt is refused and it runs again exclusive, keeping A's project.
	registrationFallsBack bool
}

var restingVariants = []restingVariant{
	{name: "one project", root: "LEGION-2"},
	{name: "another project, the sign-off exclusive", root: "BET-2", signOffExclusive: true},
	{name: "another project, the registration exclusive", root: "BET-2", registrationFallsBack: true},
}

// restingAncestor is X, the issue of tree A whose approval the registration rests a step on, and
// restingOutside an issue of BET's own tree that the registration of the third run writes before
// its handlers, outside the trees it holds.
const restingAncestor, restingOutside = "LEGION-1", "BET-3"

// seedRestingAncestor records key, a root of LEGION in its own tree, in accepting on an open pull
// request at head, its implementer's and reviewer's phase rows as the review round left them: a
// sign-off of it moves it to retro, where Dispatch shows it accepted.
func seedRestingAncestor(t *testing.T, pool *store.Pool, key string) {
	t.Helper()
	records := record.NewStore()
	putOutboxIssue(t, pool, records, record.Issue{Key: key, Tree: key, Project: "LEGION", Title: "ancestor", Phase: phase.Accepting, Generation: 1,
		Status: "needs_review", DispatchStatus: "needs_review", Rank: "A", HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "acme/widgets", Number: 42,
			Branch: claim.IssueBranch(key), HeadSHA: "head", CheckedHead: "head", Failing: []string{}, Mergeability: record.MergeabilityMergeable,
			MergeState: record.MergeStateClean}, record.PullRequestWritePut); err != nil {
			return err
		}
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleImplementer, Claim: "implement-claim", HandoffCommit: "implement-1"}); err != nil {
			return err
		}
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleReviewer, Claim: "review-claim", HandoffRecord: "review-1",
			HandoffVersion: 1, Summary: "reviewed", Decision: &record.ReviewDecision{State: "approved", Head: "head"}})
	}); err != nil {
		t.Fatalf("seed the pull request and the phase rows of %s: %v", key, err)
	}
}

// restingRun is one run and one order of the resting subtest: a registration of a step of root, in
// tree B, whose basis is the approval of X in tree A (GateRegistered), and the sign-off of X
// (SignOff), each applied through intake.ApplyFact on a pool of its own project's, so the two meet
// only at PostgreSQL's locks. The first is held after its handlers and before its commit, and let go
// only once pg_locks shows the second waiting, on X's tree key or on a barrier. Exactly one of the
// two is refused, as one serial order refuses it: a registration that commits first makes the
// sign-off refuse (SIGNOFF_RESTING_ROOT_IN_WORKFLOW), and a sign-off that commits first makes the
// registration refuse (BASIS_ACCEPTED) and record nothing.
func restingRun(t *testing.T, v restingVariant, registrationFirst bool) {
	pool := isolatedOutboxPool(t)
	rootProject := projectOf(v.root)
	signing, registering := secondPool(t, pool, "LEGION"), secondPool(t, pool, rootProject)
	seedTreesCoreProjects(t, pool, "LEGION", rootProject)
	seedRestingAncestor(t, pool, restingAncestor)
	openTree(t, signing, "LEGION", restingAncestor)
	records := record.NewStore()
	putOutboxIssue(t, pool, records, record.Issue{Key: v.root, Tree: v.root, Project: rootProject, Title: "resting root", Phase: phase.Planning,
		Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "B", HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main",
		GitHubRepo: "acme/widgets"})
	openTree(t, registering, rootProject, v.root)
	if v.registrationFallsBack {
		putOutboxIssue(t, pool, records, record.Issue{Key: restingOutside, Tree: restingOutside, Project: "BET", Title: "outside", Phase: phase.Planning,
			Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "C", HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main",
			GitHubRepo: "acme/widgets"})
	}
	if v.signOffExclusive {
		t.Cleanup(intake.UseScopeOverride(func(fact intake.Fact) (treelock.Scope, bool) {
			if _, ok := fact.(intake.SignOff); ok {
				return treelock.Exclusive(), true
			}
			return treelock.Scope{}, false
		}))
	}
	fallbacks := fallbackLines(t)
	takes := &takeRecord{}
	foreignCovered := false
	useTakeHolds(t, func(ctx context.Context, scope treelock.Scope, roots []string) error {
		if marked("sign-off")(ctx, scope, roots) && scope.Kind == treelock.KindExclusive {
			foreignCovered = slices.Contains(treelock.HeldOf(ctx).Projects(), rootProject)
		}
		return takes.hook(ctx, scope, roots)
	})

	basis := record.GateBasis{Issue: restingAncestor, ArtifactID: "artifact-legion-1", Version: 3,
		Approval: record.EventMark{Seq: 40, At: time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)}, Approver: "user:alice",
		Serves: []string{"dispatch://LEGION-1/spec#b-r1@v3"}, Reason: v.root + " delivers r1 of LEGION-1.", Session: "session-architect"}
	registration := intake.GateRegistered{Issue: v.root, ArtifactID: "artifact-" + strings.ToLower(v.root), Version: 1, DispatchVersion: 1,
		Since: record.EventMark{Seq: 5}, Basis: &basis, ViewOf: restingAncestor}
	var entry record.StepEntry
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		entry, err = openStepNow(ctx, tx, records, restingAncestor)
		return err
	}); err != nil {
		t.Fatalf("read the sign-off's current entry: %v", err)
	}
	signOff := intake.SignOff{Issue: restingAncestor, By: architectTopicToken(t, restingAncestor), Generation: 1, Entry: entry}

	held := newTreesHold()
	t.Cleanup(held.let)
	registrationHandlers := []intake.Handler{projectEngine(rootProject)}
	if v.registrationFallsBack {
		registrationHandlers = slices.Concat([]intake.Handler{treesHeldWrite{key: restingOutside, title: "written outside the held trees"}}, registrationHandlers)
	}
	signOffHandlers := []intake.Handler{projectEngine("LEGION")}
	if registrationFirst {
		registrationHandlers = slices.Concat(registrationHandlers, []intake.Handler{treesHeldWrite{hold: held}})
	} else {
		signOffHandlers = slices.Concat(signOffHandlers, []intake.Handler{treesHeldWrite{hold: held}})
	}
	start := map[string]func() <-chan factOutcome{
		"registration": func() <-chan factOutcome {
			return applyingOutcome(markHold(t.Context(), "registration"), registering, "api", "gate:"+v.root, registration, registrationHandlers...)
		},
		"sign-off": func() <-chan factOutcome {
			return applyingOutcome(markHold(t.Context(), "sign-off"), signing, "api", "sign-off:"+restingAncestor, signOff, signOffHandlers...)
		},
	}
	first, second := "registration", "sign-off"
	if !registrationFirst {
		first, second = second, first
	}
	done := map[string]<-chan factOutcome{first: start[first]()}
	held.await(t, "the "+first)
	done[second] = start[second]()
	var early *factOutcome
	testwait.Eventually(t, "the "+second+" to wait on "+restingAncestor+"'s key or a barrier, or to end", func() bool {
		select {
		case outcome := <-done[second]:
			early = &outcome
			return true
		default:
		}
		return waitsOnAncestorOrBarrier(t, pool, restingAncestor)
	})
	held.let()
	outcomes := map[string]factOutcome{first: receiveOutcome(t, "the "+first, done[first])}
	if early != nil {
		outcomes[second] = *early
	} else {
		outcomes[second] = receiveOutcome(t, "the "+second, done[second])
	}
	for _, name := range []string{first, second} {
		if outcomes[name].err != nil {
			t.Fatalf("the %s: %v", name, outcomes[name].err)
		}
	}
	got := map[string]string{"registration": outcomes["registration"].refusal(), "sign-off": outcomes["sign-off"].refusal()}
	want := map[string]string{"registration": "", "sign-off": "SIGNOFF_RESTING_ROOT_IN_WORKFLOW"}
	if !registrationFirst {
		want = map[string]string{"registration": "BASIS_ACCEPTED", "sign-off": ""}
	}
	if early != nil {
		t.Errorf("the %s ended while the %s was held, before pg_locks showed it waiting on %s's key or a barrier", second, first, restingAncestor)
	}
	if !maps.Equal(got, want) {
		t.Fatalf("refusals by fact %v, want %v with the %s committed first: one serial order refuses exactly one; fallbacks %v", got, want, first, fallbacks())
	}
	if !registrationFirst {
		var gates int
		if err := pool.QueryRow(t.Context(), "select count(*) from design_gates where issue = $1", v.root).Scan(&gates); err != nil || gates != 0 {
			t.Fatalf("design gates of %s after its refused registration = %d, %v; want none", v.root, gates, err)
		}
	}
	// Every first attempt uses the intended mode. When registration goes first, the sign-off
	// learns of the new dependency only after its first take. It must roll back and hold the
	// new root's tree (or its project's exclusive barrier) before reading that root's phase.
	want = map[string]string{"registration": "trees", "sign-off": "trees"}
	if v.signOffExclusive {
		want["sign-off"] = "exclusive"
	}
	if registrationFirst {
		want["sign-off"] += " exclusive"
		if !v.signOffExclusive && rootProject != "LEGION" {
			// The shared take never resolved the foreign root. The first exclusive attempt
			// discovers its project and retries with that project's barrier too.
			want["sign-off"] += " exclusive"
		}
	}
	if v.registrationFallsBack {
		want["registration"] = "trees exclusive"
	}
	var wantFallbacks []string
	if v.registrationFallsBack {
		wantFallbacks = append(wantFallbacks, "intake.GateRegistered (fence)")
	}
	if registrationFirst {
		reason := "needs exclusive"
		if v.signOffExclusive {
			reason = "fence"
		}
		wantFallbacks = append(wantFallbacks, "intake.SignOff ("+reason+")")
		if !v.signOffExclusive && rootProject != "LEGION" {
			wantFallbacks = append(wantFallbacks, "intake.SignOff (fence)")
		}
	}
	if got := fallbacks(); !slices.Equal(got, wantFallbacks) {
		t.Errorf("fallbacks = %v, want %v", got, wantFallbacks)
	}
	if registrationFirst && rootProject != "LEGION" && !foreignCovered {
		t.Errorf("the sign-off's final exclusive take did not include the resting root's project %s", rootProject)
	}
	for name, kinds := range want {
		var took []string
		for _, take := range takes.of(name) {
			took = append(took, strings.Fields(take)[0])
		}
		if strings.Join(took, " ") != kinds {
			t.Errorf("the %s took %v, want scopes %q; fallbacks %v", name, takes.of(name), kinds, fallbacks())
		}
	}
}

// unnamedWriteRun is the unnamed-write subtest: projects INFRA and BET share the database, and BET
// records pull request #9 in a tree of its own. A shared fact of BET, a planted handler applied through
// intake.ApplyFact on a pool of BET's under #9's scope, reads #9's row, waits, and writes the row back
// whole. While it waits, holding BET's shared barrier and that tree's key, an exclusive operation of
// INFRA, a planted handler applied through intake.ApplyFact on a pool of INFRA's under the exclusive
// scope, names no tree of BET and writes base_moved on #9. The fence refuses that write (LGT04) and
// the operation runs again holding BET's barrier exclusive, which pg_locks shows waiting; only then
// is BET's fact let go. BET's fact writes its row back and commits, then INFRA's operation sets
// base_moved and commits, and #9 ends with base_moved set, as one serial order leaves it.
func unnamedWriteRun(t *testing.T) {
	pool := isolatedOutboxPool(t)
	bet, infra := secondPool(t, pool, "BET"), secondPool(t, pool, "INFRA")
	records := record.NewStore()
	putOutboxIssue(t, pool, records, record.Issue{Key: "BET-1", Tree: "BET-1", Project: "BET", Title: "BET's root", Phase: phase.Implementing,
		Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "A", HandedOver: true, Repo: liveRepo, DefaultBranch: "main",
		GitHubRepo: liveRepo})
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: "BET-1", Repo: liveRepo, Number: 9,
			Branch: "legion/BET-1", Base: "main", HeadSHA: strings.Repeat("9", 40), CheckedHead: strings.Repeat("9", 40), Failing: []string{},
			Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean}, record.PullRequestWritePut)
	}); err != nil {
		t.Fatalf("record #9: %v", err)
	}
	fallbacks := fallbackLines(t)

	writer := &stackedWriter{number: 9, read: make(chan struct{}), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(writer.release) })
	defer release()
	written := applyingOutcome(t.Context(), bet, "trees-test", "bet-writer", intake.PullRequestReviewRequests{Repo: liveRepo, Number: 9}, writer)
	select {
	case <-writer.read:
	case outcome := <-written:
		t.Fatalf("BET's fact ended before it read #9: %+v, %v", outcome.result, outcome.err)
	case <-time.After(crossWait):
		t.Fatal("BET's fact never read #9")
	}
	moved := strings.Repeat("8", 40)
	// INFRA's operation runs under the exclusive scope, whatever scope its fact's type gets.
	t.Cleanup(intake.UseScopeOverride(func(fact intake.Fact) (treelock.Scope, bool) {
		push, ok := fact.(intake.BasePush)
		return treelock.Exclusive(), ok && push.After == moved
	}))
	pushed := applyingOutcome(t.Context(), infra, "trees-test", "infra-base-push", intake.BasePush{Repo: liveRepo, Branch: "main", After: moved},
		baseMovedWrite{repo: liveRepo, number: 9, after: moved})
	var early *factOutcome
	testwait.Eventually(t, "INFRA's operation to wait on BET's barrier in exclusive mode, or to end", func() bool {
		select {
		case outcome := <-pushed:
			early = &outcome
			return true
		default:
		}
		return barrierWaiting(t, pool, "BET", "ExclusiveLock")
	})
	release()
	if outcome := receiveOutcome(t, "BET's fact", written); outcome.err != nil || outcome.result.Refusal != nil {
		t.Fatalf("BET's fact: %+v, %v", outcome.result, outcome.err)
	}
	outcome := early
	if outcome == nil {
		got := receiveOutcome(t, "INFRA's operation", pushed)
		outcome = &got
	}
	if outcome.err != nil || outcome.result.Refusal != nil {
		t.Fatalf("INFRA's operation: %+v, %v", outcome.result, outcome.err)
	}
	var baseMoved string
	if err := pool.QueryRow(t.Context(), `select coalesce(base_moved, '') from pull_requests where lower(repo) = lower($1) and number = 9`, liveRepo).Scan(&baseMoved); err != nil {
		t.Fatal(err)
	}
	if baseMoved != moved {
		t.Fatalf("#9 records its base moved to %q, want %q: INFRA's write was lost to BET's write-back (INFRA's operation ended while BET's fact was held: %t)",
			baseMoved, moved, early != nil)
	}
	if early != nil {
		t.Fatal("INFRA's operation ended while BET's fact held BET-1, before pg_locks showed it waiting on BET's barrier")
	}
	if got := fallbacks(); !slices.Equal(got, []string{"intake.BasePush (fence)"}) {
		t.Fatalf("fallbacks %v; want INFRA's operation's one, for the fence", got)
	}
}

// baseMovedWrite is an exclusive operation's one planted handler: it records pull request number of
// repo as having its base moved to after, as a base push writes it.
type baseMovedWrite struct {
	repo   string
	number int
	after  string
}

func (w baseMovedWrite) Apply(ctx context.Context, tx pgx.Tx, _ intake.Fact) (intake.Result, error) {
	tag, err := tx.Exec(ctx, `update pull_requests set base_moved = $3 where lower(repo) = lower($1) and number = $2`, w.repo, w.number, w.after)
	if err == nil && tag.RowsAffected() != 1 {
		err = fmt.Errorf("the write of base_moved on #%d changed %d rows, want 1", w.number, tag.RowsAffected())
	}
	return intake.Result{}, err
}
