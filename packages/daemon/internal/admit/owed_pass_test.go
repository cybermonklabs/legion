package admit

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"log/slog"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

type owedTimer struct {
	mu     sync.Mutex
	owes   []uint64
	passes []PassReport
}

func (t *owedTimer) Owe(owed uint64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.owes = append(t.owes, owed)
}

func (t *owedTimer) Passed(report PassReport) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.passes = append(t.passes, report)
}

func (t *owedTimer) told() ([]uint64, []PassReport) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.owes), slices.Clone(t.passes)
}

func timed(admission *Admission) *owedTimer {
	timer := &owedTimer{}
	admission.UseOwedPassTimer(timer)
	return timer
}

func seedNoRankRoute(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutRankState(context.Background(), tx, testProject,
			record.RankState{Unread: &record.RankUnread{Reason: record.RankReasonNoRoute, Since: fixedNow}}); err != nil {
			t.Fatalf("seed the unread rank state of no route: %v", err)
		}
	})
}

func owedCounts(a *Admission) (owed, paid uint64) {
	owed, paid, _ = a.OwedPasses()
	return owed, paid
}

type rewriteIssue struct{ key string }

func (r rewriteIssue) Apply(ctx context.Context, tx pgx.Tx, _ intake.Fact) (intake.Result, error) {
	records := record.NewStore()
	stored, err := records.Issue(ctx, tx, r.key)
	if err != nil {
		return intake.Result{}, err
	}
	if stored == nil {
		return intake.Result{}, fmt.Errorf("no record of %s to rewrite", r.key)
	}
	return intake.Result{}, recordtest.WriteIssue(ctx, tx, records, *stored)
}

const rewritten = "LEGION-990"

func seedRewritten(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	putIssue(t, pool, record.Issue{Key: rewritten, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: rewritten, Tree: rewritten, Phase: phase.Done, Generation: 1, Status: "done", DispatchStatus: "done"})
}

func oweOnePass(t *testing.T, pool *pgxpool.Pool, a *Admission) {
	t.Helper()
	applyUnsettled(t, pool, "github", "the-push-before", intake.Push{Repo: "acme/widgets", Branch: "main", Before: "1111111", After: "2222222"},
		rewriteIssue{rewritten}, a)
}

type settleOwer struct{ a *Admission }

func (settleOwer) Apply(context.Context, pgx.Tx, intake.Fact) (intake.Result, error) {
	return intake.Result{}, nil
}

func (settleOwer) OpenFact(ctx context.Context) context.Context { return ctx }

func (s settleOwer) SettleFact(ctx context.Context, _ pgx.Tx) error {
	s.a.oweOnce(ctx, true)
	return nil
}

func TestAFactWhoseApplyAndSettleEachOweAPassOwesOne(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedRewritten(t, pool)
	a := quiet(t, 2)
	before, paid := owedCounts(a)

	applyUnsettled(t, pool, "github", "the-push-owed-twice", intake.Push{Repo: "acme/widgets", Branch: "main", Before: "1111111", After: "2222222"},
		rewriteIssue{rewritten}, settleOwer{a}, a)
	if owed, nowPaid := owedCounts(a); owed != before+1 || nowPaid != paid {
		t.Fatalf("after a fact whose apply and settle each owe a pass, owed %d and paid %d; want owed %d and paid %d", owed, nowPaid, before+1, paid)
	}
	if applied := settleOwedPasses(t, pool, a); applied != 1 {
		t.Fatalf("the owed passes the fact left = %d, want one", applied)
	}
}

var thePush = intake.Push{Repo: "acme/widgets", Branch: "main", Before: "1111111", After: "2222222"}

var errRolledBack = errors.New("rolled back on purpose")

func TestAFactRolledBackAndCommittedOnItsCtxAgainOwesOne(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedRewritten(t, pool)
	a := quiet(t, 2)
	before, _ := owedCounts(a)
	ctx, settle := intake.OpenSettlers(context.Background(), a)
	attempt := func(rollBack bool) error {
		return store.TransactScoped(ctx, testpg.ForProject(pool), "apply the push", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
			if _, err := intake.ApplyHandlers(ctx, tx, thePush, []intake.Handler{rewriteIssue{rewritten}, a}); err != nil {
				return err
			}
			if err := settle(ctx, tx); err != nil {
				return err
			}
			if rollBack {
				return errRolledBack
			}
			return nil
		})
	}
	if err := attempt(true); !errors.Is(err, errRolledBack) {
		t.Fatalf("the first attempt = %v, want it rolled back", err)
	}
	if owed, _ := owedCounts(a); owed != before {
		t.Fatalf("after the rolled-back attempt, owed %d; want %d", owed, before)
	}
	if err := attempt(false); err != nil {
		t.Fatalf("the second attempt: %v", err)
	}
	if owed, _ := owedCounts(a); owed != before+1 {
		t.Fatalf("after the committed attempt on the same ctx, owed %d; want %d", owed, before+1)
	}
}

type nestedFact struct {
	pool store.TxPool
	a    *Admission
}

func (n nestedFact) Apply(ctx context.Context, _ pgx.Tx, _ intake.Fact) (intake.Result, error) {
	if _, err := intake.ApplyFact(ctx, n.pool, "github", "the-joined-push", thePush, rewriteIssue{rewritten}, n.a, failingSettle{}); !errors.Is(err, errRolledBack) {
		return intake.Result{}, fmt.Errorf("the joined fact = %v, want it rolled back", err)
	}
	return intake.Result{}, nil
}

type failingSettle struct{}

func (failingSettle) Apply(context.Context, pgx.Tx, intake.Fact) (intake.Result, error) {
	return intake.Result{}, nil
}

func (failingSettle) OpenFact(ctx context.Context) context.Context { return ctx }

func (failingSettle) SettleFact(context.Context, pgx.Tx) error { return errRolledBack }

func TestAFactAroundARolledBackJoinedFactOwesOne(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedRewritten(t, pool)
	a := quiet(t, 2)
	before, _ := owedCounts(a)
	counted := testpg.ForProject(pool)
	if _, err := intake.ApplyFact(context.Background(), counted, "github", "the-outer-push", thePush, rewriteIssue{rewritten}, nestedFact{pool: counted, a: a}, a); err != nil {
		t.Fatalf("apply the outer fact: %v", err)
	}
	if owed, _ := owedCounts(a); owed != before+1 {
		t.Fatalf("after the fact around a rolled-back joined fact, owed %d; want %d", owed, before+1)
	}
}

type heldRetroRelease struct {
	engine *workflow.Engine
	key    string
}

func (heldRetroRelease) Apply(context.Context, pgx.Tx, intake.Fact) (intake.Result, error) {
	return intake.Result{}, nil
}

func (heldRetroRelease) OpenFact(ctx context.Context) context.Context { return ctx }

func (h heldRetroRelease) SettleFact(ctx context.Context, tx pgx.Tx) error {
	held, err := record.NewStore().Issue(ctx, tx, h.key)
	if err != nil || held == nil {
		return fmt.Errorf("read the held parent %s: %v", h.key, err)
	}
	released, err := h.engine.StartHeldRetro(ctx, tx, *held)
	if err == nil && !released {
		err = fmt.Errorf("the held parent %s was not released", h.key)
	}
	return err
}

func TestASettledStartWhoseSlotTheSettleRestoresOwesNothing(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := pnAdmission(t, pool, 2)
	spSeedParent(t, pool, spParent, phase.Retro, false, nil)
	planByOwner(t, pool, spParent, record.TaskPlace{Kind: record.PlaceRetro})
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := context.Background(), record.NewStore()
		held, err := records.Issue(ctx, tx, spParent)
		if err != nil || held == nil {
			t.Fatalf("read %s: %v", spParent, err)
		}
		held.Phase, held.Hold = phase.Held, &record.Hold{From: phase.Retro, Reason: record.HoldForChildren}
		if err := seedPut(ctx, tx, records, *held); err != nil {
			t.Fatalf("hold %s for its children: %v", spParent, err)
		}
		if err := records.BindSlot(ctx, tx, spParent, record.SlotBinding{Tree: held.Tree, Generation: held.Generation, Task: "a", PullRequest: 42,
			ReviewEntry: 1, Head: "head-42", ApprovedAt: fixedNow}); err != nil {
			t.Fatalf("bind the slot of %s: %v", spParent, err)
		}
	})
	if holdsSlot(t, pool, spParent) {
		t.Fatalf("%s holds a slot before the release, want none", spParent)
	}
	before, paid := owedCounts(admission)

	applyUnsettled(t, pool, "github", "the-held-retro-release", thePush, heldRetroRelease{engine: admission.engine, key: spParent}, admission)
	if got := issue(t, pool, spParent); got.Phase != phase.Retro || got.Hold != nil || !holdsSlot(t, pool, spParent) {
		t.Fatalf("%s after the release = phase %s, hold %+v, holding a slot %t; want retro, its bound slot restored",
			spParent, got.Phase, got.Hold, holdsSlot(t, pool, spParent))
	}
	if starts := startsOf(t, pool, spParent); len(starts) == 0 {
		t.Fatalf("%s after the release has no start, want its retro's", spParent)
	}
	if owed, nowPaid := owedCounts(admission); owed != before || nowPaid != paid {
		t.Fatalf("after the release, owed %d and paid %d; want both as before, %d and %d: the restored slot leaves nothing waiting", owed, nowPaid, before, paid)
	}
}

func TestTwoFactsOpenedFromOneCtxEachOweTheirOwn(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedRewritten(t, pool)
	a := quiet(t, 2)
	before, _ := owedCounts(a)
	recorded, _ := intake.OpenSettlers(context.Background(), a)
	if err := store.TransactScoped(recorded, testpg.ForProject(pool), "apply the two kept facts", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		for range 2 {
			kept, settle := intake.OpenSettlers(ctx, a)
			if _, err := intake.ApplyHandlers(kept, tx, thePush, []intake.Handler{rewriteIssue{rewritten}, a}); err != nil {
				return err
			}
			if err := settle(kept, tx); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("apply the two kept facts: %v", err)
	}
	if owed, _ := owedCounts(a); owed != before+2 {
		t.Fatalf("after two facts opened from one ctx, owed %d; want %d", owed, before+2)
	}
}

func TestAFactWithNoDebtOwesAsBefore(t *testing.T) {
	t.Parallel()
	pool, admission, _ := pnMovedParent(t, phase.Implementing, nil, "api", intake.HandoffComplete{Generation: 1, Issue: spParent,
		Role: claim.RoleImplementer, Claim: pwRoleToken(t, spParent, claim.RoleImplementer), Summary: "implemented", Commit: "head-42",
		HandoffRecord: "implement-1", HandoffVersion: 1}, phase.Testing, "the implementer completed implementing")
	pnChildMerged(t, pool, spChild, spParent, 51)
	before, _ := owedCounts(admission)
	if err := store.TransactScoped(context.Background(), testpg.ForProject(pool), "apply the tick on the engine's ctx", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		ctx = admission.engine.OpenFact(ctx)
		if _, err := admission.Apply(ctx, tx, intake.ControllerTick{}); err != nil {
			return err
		}
		return admission.SettleFact(ctx, tx)
	}); err != nil {
		t.Fatalf("apply the tick on the engine's ctx: %v", err)
	}
	if back := issue(t, pool, spParent); back.Phase != phase.Testing || holdsSlot(t, pool, spParent) {
		t.Fatalf("the parent after the tick = phase %s, holding a slot %t; want testing, holding none", back.Phase, holdsSlot(t, pool, spParent))
	}
	if owed, paid := owedCounts(admission); owed != before || paid != before {
		t.Fatalf("after the tick with no debt, owed %d and paid %d; want both %d", owed, paid, before)
	}
}

func intakeFactKinds(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob("../intake/*.go")
	if err != nil {
		t.Fatalf("list package intake's source: %v", err)
	}
	kinds := map[string]bool{}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", file, err)
		}
		for _, decl := range parsed.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Name.Name != "namedIssue" || fn.Recv == nil || len(fn.Recv.List) != 1 {
				continue
			}
			receiver := fn.Recv.List[0].Type
			if star, ok := receiver.(*ast.StarExpr); ok {
				receiver = star.X
			}
			if name, ok := receiver.(*ast.Ident); ok {
				kinds[name.Name] = true
			}
		}
	}
	list := slices.Sorted(maps.Keys(kinds))
	if len(list) < 60 {
		t.Fatalf("read %d fact kinds from package intake (%v), want its whole list", len(list), list)
	}
	return list
}

type passRule int

const (
	runsItsPass passRule = iota
	owesItsPass
	judgesTheBlock
	sweepsTheEntries
)

const inventoryRoot = "LEGION-101"

// If this test fails because it is brittle, delete it.
func TestEveryFactKindRunsItsOwnPassOrOwesOne(t *testing.T) {
	t.Parallel()
	type row struct {
		rule    passRule
		root    string
		arrange func(t *testing.T, pool *pgxpool.Pool, a *Admission) intake.Fact
	}
	waiting := func(fact intake.Fact) func(*testing.T, *pgxpool.Pool, *Admission) intake.Fact {
		return func(t *testing.T, pool *pgxpool.Pool, a *Admission) intake.Fact {
			t.Helper()
			oweOnePass(t, pool, a)
			seedWaiting(t, pool, inventoryRoot, "A")
			seedNoRankRoute(t, pool)
			return fact
		}
	}
	rows := map[string]row{
		"ProjectResumed":   {rule: runsItsPass, arrange: waiting(intake.ProjectResumed{})},
		"CatchUpApplied":   {rule: runsItsPass, arrange: waiting(intake.CatchUpApplied{})},
		"DaemonBooted":     {rule: runsItsPass, arrange: waiting(intake.DaemonBooted{Boot: 1})},
		"TaskConfirmed":    {rule: owesItsPass, arrange: waiting(intake.TaskConfirmed{})},
		"ProjectUpdated":   {rule: runsItsPass, arrange: waiting(intake.ProjectUpdated{Project: "OTHER", Seq: 1})},
		"RankExpired":      {rule: runsItsPass, arrange: waiting(intake.RankExpired{})},
		"ControllerTick":   {rule: runsItsPass, arrange: waiting(intake.ControllerTick{})},
		"SignalDeadline":   {rule: runsItsPass, arrange: waiting(intake.SignalDeadline{})},
		"FlowDeadline":     {rule: runsItsPass, arrange: waiting(intake.FlowDeadline{At: fixedNow})},
		"FlowHoldsChanged": {rule: runsItsPass, arrange: waiting(intake.FlowHoldsChanged{By: store.PauseActor{Kind: store.PauseByOperator}, Reason: "test switch", At: fixedNow})},
		"P0BoundChanged":   {rule: runsItsPass, arrange: waiting(intake.P0BoundChanged{Change: store.P0BoundChange{Mode: store.P0BoundUnbounded, By: store.PauseActor{Kind: store.PauseByOperator}, Reason: "runaway"}})},
		"LingerDeadline":   {rule: judgesTheBlock, arrange: waiting(intake.LingerDeadline{})},
		"EntrySweep":       {rule: sweepsTheEntries, arrange: waiting(intake.EntrySweep{})},
		"MergeRead":        {rule: runsItsPass, arrange: waiting(intake.MergeRead{})},
		"RankDecisionRead": {rule: runsItsPass, arrange: func(t *testing.T, pool *pgxpool.Pool, a *Admission) intake.Fact {
			t.Helper()
			seedWaiting(t, pool, inventoryRoot, "A")
			rankBoot(t, pool, a)
			ask := rankAsk(t, a)
			answer := buildTestRank(t, pool, a, ask, record.PriorityFirst)
			oweOnePass(t, pool, a)
			return intake.RankDecisionRead{Ask: ask, Answer: &answer}
		}},
		"DispatchConsumerPosition": {rule: runsItsPass, root: "LEGION-102", arrange: func(t *testing.T, pool *pgxpool.Pool, a *Admission) intake.Fact {
			t.Helper()
			putIssue(t, pool, record.Issue{Key: "LEGION-102", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: testProject, Title: "LEGION-102", Tree: "LEGION-102", Phase: phase.Admitted, Generation: 1, Status: "todo",
				Rank: "A", HandedOver: true, LastDispatchSeq: 1})
			reconcileWithPosition(t, pool, a, []dispatch.IssueSummary{
				{Key: "LEGION-102", ResolvedRepo: "acme/widgets", Title: "LEGION-102", Status: "todo", Rank: "A", HandedOver: handed, LastSeq: 2},
			}, 3, 1, false)
			if !a.Held() {
				t.Fatal("the listing holds no root, want LEGION-102 held behind the stream")
			}
			oweOnePass(t, pool, a)
			return intake.DispatchConsumerPosition{AckFloorStream: 3}
		}},
		"Handover": {rule: runsItsPass, arrange: func(t *testing.T, pool *pgxpool.Pool, a *Admission) intake.Fact {
			t.Helper()
			oweOnePass(t, pool, a)
			const lingering, child = "LEGION-103", "LEGION-104"
			until, parent := fixedNow.Add(-time.Minute), lingering
			inTx(t, pool, func(tx pgx.Tx) {
				records := record.NewStore()
				if err := recordtest.WriteIssue(context.Background(), tx, records, record.Issue{Key: lingering, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
					Tree: lingering, Project: testProject, Title: lingering, Phase: phase.Done, Generation: 1, Status: "done", LingerUntil: &until}); err != nil {
					t.Fatalf("seed the lingering root: %v", err)
				}
				if err := recordtest.WriteIssue(context.Background(), tx, records, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
					Tree: lingering, Project: testProject, Title: child, Parent: &parent, Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "Z",
					LastDispatchSeq: 1}); err != nil {
					t.Fatalf("seed the handed child: %v", err)
				}
				if err := records.PutHandover(context.Background(), tx, record.Handover{Issue: child, Tree: lingering, Generation: 1}); err != nil {
					t.Fatalf("seed the hand-over's fence: %v", err)
				}
			})
			seedWaiting(t, pool, inventoryRoot, "A")
			seedNoRankRoute(t, pool)
			return intake.Handover{Issue: child, Tree: lingering, Generation: 1}
		}},
		"OwedPass": {rule: runsItsPass, arrange: func(t *testing.T, pool *pgxpool.Pool, a *Admission) intake.Fact {
			t.Helper()
			oweOnePass(t, pool, a)
			seedWaiting(t, pool, inventoryRoot, "A")
			seedNoRankRoute(t, pool)
			_, _, last := a.OwedPasses()
			return intake.OwedPass{Since: last.Began}
		}},
	}
	for _, fact := range []intake.Fact{
		intake.DispatchIssue{Key: "LEGION-105", ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.updated", Status: "backlog", Title: "LEGION-105"},
		intake.ForeignIssue{Key: "OTHER-1", Seq: 1, Status: "todo"},
		intake.DispatchClaim{}, intake.DispatchArtifact{}, intake.GateAboveDispatch{}, intake.PendingBasisRead{}, intake.BasisChangesRead{},
		intake.ReparentRead{}, intake.DispatchAskOpened{}, intake.DispatchAskRestored{}, intake.DispatchAskClosed{}, intake.DispatchAskReply{},
		intake.DispatchApprovalMoved{}, intake.DispatchResultChanged{}, intake.DispatchCheckState{}, intake.ChildAdoption{},
		intake.PullRequestOpened{}, intake.PullRequestSynchronized{}, intake.PullRequestReview{}, intake.PullRequestChecks{},
		intake.PullRequestMergeability{}, intake.PullRequestMergeStateUnread{}, intake.PullRequestReviewRequests{}, intake.PullRequestDraft{}, intake.PullRequestMerged{},
		intake.PullRequestClosed{}, intake.PullRequestDequeued{}, intake.MergeQueueReadDone{}, intake.CloseChecksRead{}, intake.MergeSnapshotRead{},
		intake.MergeUnread{}, intake.ConflictConfirmDone{}, intake.ForwardMergeComputed{}, intake.PullRequestMissing{}, intake.PullRequestLinkReadDone{},
		intake.PullRequestBranchReadDone{}, intake.StackedCarryReadDone{}, intake.PullRequestConflictSeen{}, intake.PullRequestUnwatched{}, intake.PullRequestStreamRead{},
		intake.Push{}, intake.BasePush{},
		intake.HandoffComplete{}, intake.BackwardMove{}, intake.RetryOrEscalate{}, intake.RestartPhase{}, intake.SignOff{}, intake.GateRegistered{},
		intake.PlanGiven{}, intake.TaskStopped{}, intake.CloseRoot{}, intake.ClaimFailed{}, intake.SessionLost{}, intake.SessionStoreFault{},
		intake.TaskJoined{}, intake.WaitDeclared{}, intake.WaitDue{}, intake.WaitNews{},
		intake.ClaimWriteRefused{}, intake.MemoryGuardKill{}, intake.ControllerMemoryGuardKill{}, intake.VolumeNearFull{}, intake.ClaimReady{},
		intake.ClaimLaunched{},
		intake.GateRequestFound{}, intake.LingerExpired{}, intake.CutoverMergerRepair{}, intake.OwnersAcceptanceRepair{}, intake.CheckReport{},
		intake.CheckWakeDue{}, intake.CheckLookEnded{}, intake.CheckBound{}, intake.RetroReport{}, intake.RetroBoundEnded{}, intake.ListenerWake{},
		intake.PodBackstopDue{}, intake.WorkerSilent{}, intake.WorkerBackgroundStalled{}, intake.DefectReport{}, intake.DefectWithdrawal{},
	} {
		rows[factName(fact)] = row{rule: owesItsPass, arrange: waiting(fact)}
	}
	kinds := intakeFactKinds(t)
	for kind := range rows {
		if !slices.Contains(kinds, kind) {
			t.Fatalf("%s is no fact kind of package intake's source, which names %v", kind, kinds)
		}
	}
	for _, kind := range kinds {
		tc, ok := rows[kind]
		if !ok {
			t.Errorf("the fact kind %s has no row here: say whether the pass rule runs its pass or owes one", kind)
			continue
		}
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			admission, reads := passCounted(t, 1)
			reads.Store = publishingStore()
			seedRewritten(t, pool)
			fact := tc.arrange(t, pool, admission)
			root := cmp.Or(tc.root, inventoryRoot)
			owed, paid := owedCounts(admission)
			reads.live = 0

			applyUnsettled(t, pool, "inventory", "the-row", fact, rewriteIssue{rewritten}, admission)

			afterOwed, afterPaid := owedCounts(admission)
			switch tc.rule {
			case runsItsPass:
				if !holdsSlot(t, pool, root) {
					t.Fatalf("%s left %s waiting with a slot free, want it admitted by the fact's own pass", kind, root)
				}
				if reads.live == 0 {
					t.Fatalf("%s read none of the project's live records, want its own pass's read", kind)
				}
				if afterOwed != 1 || afterPaid != 1 {
					t.Fatalf("%s left the owed count %d and the count paid %d, want 1 and 1: its pass pays the pass the push before it owed",
						kind, afterOwed, afterPaid)
				}
			case owesItsPass:
				if reads.live != 0 {
					t.Fatalf("%s read the project's live records %d times, want none: it owes its pass", kind, reads.live)
				}
				if holdsSlot(t, pool, root) {
					t.Fatalf("%s admitted %s in its own transaction, want the owed pass to", kind, root)
				}
				if afterOwed != 2 || afterPaid != 0 {
					t.Fatalf("%s left the owed count %d and the count paid %d, want 2 and 0: it owes one pass more", kind, afterOwed, afterPaid)
				}
				_, _, last := admission.OwedPasses()
				applyOwedPass(t, pool, admission, last.Began)
				if !holdsSlot(t, pool, root) {
					t.Fatalf("the owed pass after %s left %s waiting, want it admitted", kind, root)
				}
				if owed, paid := owedCounts(admission); owed != 2 || paid != 2 {
					t.Fatalf("the owed pass after %s left the owed count %d and the count paid %d, want both 2", kind, owed, paid)
				}
			case judgesTheBlock, sweepsTheEntries:
				if holdsSlot(t, pool, root) {
					t.Fatalf("%s admitted %s, want it to promote nothing", kind, root)
				}
				if reads.live == 0 {
					t.Fatalf("%s read none of the project's live records, want its own read", kind)
				}
				if afterOwed != owed || afterPaid != paid {
					t.Fatalf("%s moved the owed count from %d to %d and the count paid from %d to %d, want neither moved: it owes and pays nothing",
						kind, owed, afterOwed, paid, afterPaid)
				}
			}
		})
	}
}

func TestEveryDispatchIssueBranchOwesItsPassAndReadsNoProject(t *testing.T) {
	t.Parallel()
	const running = "LEGION-RUNNING"
	for _, tc := range []struct {
		name   string
		full   bool
		hold   bool
		triage bool
		fact   intake.DispatchIssue
		after  func(t *testing.T, pool *pgxpool.Pool)
	}{
		{name: "a recorded issue's newer event", fact: intake.DispatchIssue{Key: running, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
			Status: "in_progress", Title: "renamed", Rank: "0", HandedOver: handed}},
		{name: "an unrecorded issue out of todo", fact: intake.DispatchIssue{Key: "LEGION-OUT", ResolvedRepo: "acme/widgets", Seq: 1,
			Type: "issue.updated", Status: "backlog", Title: "LEGION-OUT", Rank: "M"}},
		{name: "an unrecorded todo issue without the label, a slot free", fact: unlabelledTodo("LEGION-TODO")},
		{name: "an unrecorded todo issue without the label, no slot free", full: true, fact: unlabelledTodo("LEGION-TODO")},
		{name: "a held key's replay", hold: true, fact: intake.DispatchIssue{Key: "LEGION-9", ResolvedRepo: "acme/widgets", Seq: 20,
			Type: "issue.updated", Status: "todo", Title: "LEGION-9", Rank: "0", HandedOver: handed}},
		{name: "a new labelled root", fact: intake.DispatchIssue{Key: "LEGION-NEW", ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.created",
			Status: "todo", Title: "LEGION-NEW", Rank: "Z", HandedOver: handed},
			after: func(t *testing.T, pool *pgxpool.Pool) {
				if got := maybeIssue(t, pool, "LEGION-NEW"); got == nil || got.Status != "todo" {
					t.Fatalf("the new root = %#v, want it recorded waiting in the line", got)
				}
			}},
		{name: "a labelled triage root a person labelled", fact: intake.DispatchIssue{Key: "LEGION-TRIAGE", ResolvedRepo: "acme/widgets", Seq: 1,
			Type: "issue.created", Status: "triage", Title: "LEGION-TRIAGE", Rank: "M", HandedOver: handed, LabelSetter: "user"}},
		{name: "a labelled triage root a session labelled", triage: true, fact: intake.DispatchIssue{Key: "LEGION-TRIAGE", ResolvedRepo: "acme/widgets",
			Seq: 1, Type: "issue.created", Status: "triage", Title: "LEGION-TRIAGE", Rank: "M", HandedOver: handed, LabelSetter: "session"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			admission, reads := passCounted(t, 2)
			registerController(t, pool)
			seedSlottedInPhase(t, pool, testProject, running, "0", phase.Planning, func(issue *record.Issue) { issue.LastDispatchSeq = 1 })
			if tc.full {
				seedSlotted(t, pool, "LEGION-FULL", "0")
			}
			seedWaiting(t, pool, inventoryRoot, "A")
			seedNoRankRoute(t, pool)
			if tc.hold {
				admission.holdDeferred(map[string]intake.DispatchIssue{"LEGION-9": heldListing()}, 100)
			}

			applyUnsettled(t, pool, "dispatch", "the-event", tc.fact, blockers.NewMirror(record.NewStore(), testProject), engineStub{}, admission)

			if reads.live != 0 {
				t.Fatalf("the event read the project's live records %d times, want none: it owes its pass", reads.live)
			}
			if holdsSlot(t, pool, inventoryRoot) {
				t.Fatalf("the event admitted %s in its own transaction, want the owed pass to", inventoryRoot)
			}
			var notices []effect
			if tc.triage {
				notices = []effect{{kind: record.OutboxKindControllerNotice, issue: tc.fact.Key, payload: record.ControllerNotice{Kind: record.TriageNotice}}}
			}
			if tc.fact.Status == "todo" && !tc.fact.HandedOver {
				notices = []effect{{kind: record.OutboxKindControllerNotice, issue: tc.fact.Key, payload: record.ControllerNotice{Kind: record.TodoNotice}}}
				assertTodoWakeRow(t, pool, tc.fact.Key, fixedNow, record.TodoHeldAt)
			}
			assertControllerNotices(t, pool, notices)
			if owed, paid := owedCounts(admission); owed != 1 || paid != 0 {
				t.Fatalf("the event left the owed count %d and the count paid %d, want 1 and 0", owed, paid)
			}
			if tc.after != nil {
				tc.after(t, pool)
			}

			if applied := settleOwedPasses(t, pool, admission); applied != 1 {
				t.Fatalf("%d owed passes settled the event, want one", applied)
			}
			if got := holdsSlot(t, pool, inventoryRoot); got == tc.full {
				t.Fatalf("after the owed pass %s holds a slot = %t, want %t", inventoryRoot, got, !tc.full)
			}
		})
	}
}

func TestACatchUpReleaseOwesItsPassWhenItCommits(t *testing.T) {
	t.Parallel()
	const held = "LEGION-HELD"
	pool := migratedPool(t)
	admission := quiet(t, 1)
	timer := timed(admission)
	seedWaiting(t, pool, held, "A")
	seedNoRankRoute(t, pool)
	admission.HoldForCatchUp(held)

	admission.ReleaseCatchUp(held)

	if owed, paid := owedCounts(admission); owed != 1 || paid != 0 {
		t.Fatalf("the release left the owed count %d and the count paid %d, want 1 and 0: the release owes its pass", owed, paid)
	}
	if owes, _ := timer.told(); !slices.Equal(owes, []uint64{1}) {
		t.Fatalf("the timer was told the owed counts %v, want [1]", owes)
	}
	assertSlots(t, pool, nil)
	if applied := settleOwedPasses(t, pool, admission); applied != 1 {
		t.Fatalf("%d owed passes settled the release, want one", applied)
	}
	assertSlots(t, pool, []record.Slot{{Issue: held, Index: 0, AdmittedAt: fixedNow}})
}

func TestAnOwingFactJudgesNoBlockAndThePayingPassWritesIt(t *testing.T) {
	t.Parallel()
	const run, first, blocker = "LEGION-100", "LEGION-101", "LEGION-199"
	pool := migratedPool(t)
	admission, reads := passCounted(t, 1)
	reads.Store = publishingStore()
	seedSlotted(t, pool, run, "0")
	seedMirror(t, pool, run, "in_progress")
	seedWaiting(t, pool, first, "A")
	seedMirror(t, pool, first, "todo")
	seedMirror(t, pool, blocker, "in_progress")
	applySweep(t, pool, admission, "sweep")
	before := admissionEvents(t, pool)
	if len(before) == 0 {
		t.Fatal("the sweep wrote no first block")
	}
	reads.live = 0

	applyUnsettled(t, pool, "dispatch", "link", intake.DispatchIssue{Key: first, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
		Status: "todo", Title: first, Rank: "A", HandedOver: handed, Blockers: []string{blocker}},
		blockers.NewMirror(record.NewStore(), testProject), engineStub{}, admission)

	if reads.live != 0 {
		t.Fatalf("the link's event read the project's live records %d times, want none: its judgement is owed", reads.live)
	}
	if got := admissionEvents(t, pool); len(got) != len(before) {
		t.Fatalf("the link's event queued %d admission events, want none: its block is the owed pass's", len(got)-len(before))
	}

	settleAdmission(t, pool, admission)

	after := admissionEvents(t, pool)
	if len(after) == len(before) {
		t.Fatal("the owed pass queued no admission event, want the block the link moved")
	}
	var block record.AdmissionBlock
	if err := json.Unmarshal(after[len(after)-1].Admission, &block); err != nil {
		t.Fatalf("decode the block: %v", err)
	}
	if want := []record.BlockedIssue{{Issue: first, BlockedBy: []string{blocker}}}; !reflect.DeepEqual(block.Blocked, want) {
		t.Fatalf("the block's blocked = %#v, want %#v", block.Blocked, want)
	}
	if got, want := decodedBlock(t, after[len(after)-1].Admission), servedBlock(t, pool, admission); !sameServedBlock(t, got, want) {
		t.Fatalf("the owed pass wrote the block %v, want the block the state serves, %v", got, want)
	}
}

func TestAPausedPassJudgesTheBlockOnlyWhereItPaysTheOweOfAWrite(t *testing.T) {
	t.Parallel()
	const held, first, blocker = "LEGION-100", "LEGION-101", "LEGION-199"
	push := intake.Push{Repo: "acme/widgets", Branch: "legion/LEGION-UNRECORDED", Before: "1111111", After: "2222222", Pusher: "someone", Sender: "someone"}
	link := intake.DispatchIssue{Key: first, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: first,
		Rank: "B", HandedOver: handed, Blockers: []string{blocker}}
	owedPass := func(t *testing.T, pool *pgxpool.Pool, a *Admission, _ []intake.Handler) {
		t.Helper()
		if applied := settleOwedPasses(t, pool, a); applied != 1 {
			t.Fatalf("%d owed passes paid the owes, want one", applied)
		}
	}
	listed := func(t *testing.T, pool *pgxpool.Pool, a *Admission, handlers []intake.Handler) {
		t.Helper()
		applyUnsettled(t, pool, "supervise", "daemon-booted", intake.DaemonBooted{}, handlers...)
		if applied := settleOwedPasses(t, pool, a); applied != 0 {
			t.Fatalf("%d owed passes followed the listed fact's pass, want none: it paid every owe", applied)
		}
	}
	for _, tc := range []struct {
		name   string
		paused bool
		owing  intake.Fact
		pay    func(t *testing.T, pool *pgxpool.Pool, a *Admission, handlers []intake.Handler)
		judged bool
	}{
		{name: "paused, a fact that wrote nothing owes, the owed pass pays", paused: true, owing: push, pay: owedPass},
		{name: "paused, a fact that wrote nothing owes, a listed fact pays", paused: true, owing: push, pay: listed},
		{name: "paused, a link owes, the owed pass pays", paused: true, owing: link, pay: owedPass, judged: true},
		{name: "paused, a link owes, a listed fact pays", paused: true, owing: link, pay: listed, judged: true},
		{name: "running, a fact that wrote nothing owes, the owed pass pays", owing: push, pay: owedPass, judged: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			admission, reads := passCounted(t, 1)
			reads.Store = publishingStore()
			handlers := Handlers(record.NewStore(), testProject, admission.engine, admission)
			seedWaiting(t, pool, held, "A")
			seedWaiting(t, pool, first, "B")
			seedMirror(t, pool, held, "todo")
			seedMirror(t, pool, first, "todo")
			seedMirror(t, pool, blocker, "in_progress")
			seedNoRankRoute(t, pool)
			admission.HoldForCatchUp(held)
			applySweep(t, pool, admission, "sweep")
			if tc.paused {
				pauseTestProject(t, pool, fixedNow)
			}
			admission.ReleaseCatchUp(held)
			applyUnsettled(t, pool, "fact", "the-owing-fact", tc.owing, handlers...)
			if owed, paid := owedCounts(admission); owed != 2 || paid != 0 {
				t.Fatalf("the release and the fact left the owed count %d and the count paid %d, want 2 and 0: each owes a pass", owed, paid)
			}
			before := admissionEvents(t, pool)
			if len(before) == 0 {
				t.Fatal("the sweep wrote no first block")
			}
			reads.live = 0

			tc.pay(t, pool, admission, handlers)

			after := admissionEvents(t, pool)
			if (reads.live > 0) != tc.judged {
				t.Fatalf("the paying pass read the project's live records %d times, want a read = %t", reads.live, tc.judged)
			}
			want := 0
			if tc.judged {
				want = 1
			}
			if got := len(after) - len(before); got != want {
				t.Fatalf("the paying pass queued %d admission events, want %d: the block judged once where it moved", got, want)
			}
			if got, want := decodedBlock(t, after[len(after)-1].Admission), servedBlock(t, pool, admission); !sameServedBlock(t, got, want) {
				t.Fatalf("the last block written is %v, want the block the state serves, %v", got, want)
			}
			if owed, paid := owedCounts(admission); owed != paid {
				t.Fatalf("the paying pass left the owed count %d above the count paid, %d", owed, paid)
			}

			reads.live = 0
			applyUnsettled(t, pool, "github", "a-later-push", push, handlers...)
			settleOwedPasses(t, pool, admission)
			if got := len(admissionEvents(t, pool)) - len(after); reads.live != 0 || got != 0 {
				t.Fatalf("a later fact that wrote nothing and the pass it owes read the project %d times and queued %d admission events, want neither: the block was judged once",
					reads.live, got)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestTheOwedPassPromotesAndJudgesTheBlockOnce(t *testing.T) {
	t.Parallel()
	const root = "LEGION-101"
	pool := migratedPool(t)
	admission, reads := passCounted(t, 1)
	reads.Store = publishingStore()
	var logged bytes.Buffer
	admission.log = slog.New(slog.NewJSONHandler(&logged, nil))
	timer := timed(admission)
	seedNoRankRoute(t, pool)
	applySweep(t, pool, admission, "sweep")
	before := len(admissionEvents(t, pool))

	applyUnsettled(t, pool, "dispatch", "arrive", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.created",
		Status: "todo", Title: root, Rank: "A", HandedOver: handed}, engineStub{}, admission)
	if holdsSlot(t, pool, root) || len(admissionEvents(t, pool)) != before {
		t.Fatalf("the arriving root's own fact admitted it or wrote the block, want both owed")
	}
	reads.live = 0
	_, _, last := admission.OwedPasses()

	applyOwedPass(t, pool, admission, last.Began)

	assertSlots(t, pool, []record.Slot{{Issue: root, Index: 0, AdmittedAt: fixedNow}})
	if got := len(admissionEvents(t, pool)) - before; got != 1 {
		t.Fatalf("the owed pass queued %d admission events, want one: the block judged once", got)
	}
	if reads.live == 0 {
		t.Fatal("the owed pass read none of the project's live records, want its pass's read")
	}
	lines := loggedAs(t, &logged, "admission: pass")
	if len(lines) != 1 {
		t.Fatalf("the owed pass wrote %d pass lines, want one: %v", len(lines), lines)
	}
	line := lines[0]
	if line["fact"] != "intake.OwedPass" || line["owed"] != true || line["paid"] != float64(1) || line["admitted"] != float64(1) ||
		line["released"] != float64(0) || line["paused"] != false || line["reads"] != float64(reads.live) {
		t.Fatalf("the owed pass's line = %v, want fact intake.OwedPass, owed, paid 1, admitted 1, released 0, not paused and %d reads", line, reads.live)
	}
	if _, ok := line["began"].(string); !ok {
		t.Fatalf("the owed pass's line = %v, want its beginning", line)
	}
	if _, ok := line["duration"].(float64); !ok {
		t.Fatalf("the owed pass's line = %v, want its duration", line)
	}
	_, passes := timer.told()
	if len(passes) != 1 || passes[0].Fact != "intake.OwedPass" || !passes[0].Owed || passes[0].Paid != 1 || passes[0].Ended.IsZero() {
		t.Fatalf("the timer was told of the passes %+v, want the owed pass, which paid 1", passes)
	}

	reads.live = 0
	_, _, last = admission.OwedPasses()
	applyOwedPass(t, pool, admission, last.Began)
	if reads.live != 0 || len(loggedAs(t, &logged, "admission: pass")) != 1 {
		t.Fatalf("an owed pass with nothing owed read the project %d times or wrote a pass line, want no pass", reads.live)
	}
}

// If this test fails because it is brittle, delete it.
func TestAListedFactsPassPaysTheOwedCountItRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		fact func(t *testing.T, pool *pgxpool.Pool, a *Admission) intake.Fact
	}{
		{name: "intake.ControllerTick", fact: func(*testing.T, *pgxpool.Pool, *Admission) intake.Fact { return intake.ControllerTick{} }},
		{name: "intake.P0BoundChanged", fact: func(*testing.T, *pgxpool.Pool, *Admission) intake.Fact {
			return intake.P0BoundChanged{Change: store.P0BoundChange{Mode: store.P0BoundUnbounded, By: store.PauseActor{Kind: store.PauseByOperator}, Reason: "runaway"}}
		}},
		{name: "intake.RankDecisionRead", fact: func(t *testing.T, pool *pgxpool.Pool, a *Admission) intake.Fact {
			ask := rankAsk(t, a)
			answer := buildTestRank(t, pool, a, ask, record.PriorityFirst)
			return intake.RankDecisionRead{Ask: ask, Answer: &answer}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const root = "LEGION-101"
			pool := migratedPool(t)
			admission := quiet(t, 1)
			seedWaiting(t, pool, root, "A")
			rankBoot(t, pool, admission)
			var logged bytes.Buffer
			admission.log = slog.New(slog.NewJSONHandler(&logged, nil))
			timer := timed(admission)
			applyUnsettled(t, pool, "dispatch", "rename", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
				Status: "todo", Title: "renamed", Rank: "A", HandedOver: handed}, engineStub{}, admission)
			if owed, paid := owedCounts(admission); owed != 1 || paid != 0 {
				t.Fatalf("the rename left the owed count %d and the count paid %d, want 1 and 0", owed, paid)
			}

			applyUnsettled(t, pool, "listed", "the-listed-fact", tc.fact(t, pool, admission), engineStub{}, admission)

			if owed, paid := owedCounts(admission); owed != 1 || paid != 1 {
				t.Fatalf("%s left the owed count %d and the count paid %d, want 1 and 1: its pass pays the count it read", tc.name, owed, paid)
			}
			_, passes := timer.told()
			if len(passes) != 1 || passes[0].Fact != tc.name || passes[0].Owed || passes[0].Paid != 1 {
				t.Fatalf("the timer was told of the passes %+v, want one of %s, not owed, which paid 1", passes, tc.name)
			}
			if _, _, last := admission.OwedPasses(); last != passes[0] {
				t.Fatalf("the last pass = %+v, want the one the timer was told of, %+v", last, passes[0])
			}
			lines := loggedAs(t, &logged, "admission: pass")
			if len(lines) != 1 || lines[0]["fact"] != tc.name || lines[0]["owed"] != false || lines[0]["paid"] != float64(1) {
				t.Fatalf("the pass lines = %v, want one of %s, not owed, which paid 1", lines, tc.name)
			}
			if applied := settleOwedPasses(t, pool, admission); applied != 0 {
				t.Fatalf("%d owed passes followed %s, want none", applied, tc.name)
			}
		})
	}
}

func TestListingPassReportsOnlyOnCommitAndPaysItsOwedCount(t *testing.T) {
	t.Parallel()
	for _, boot := range []bool{false, true} {
		t.Run(fmt.Sprintf("boot=%t", boot), func(t *testing.T) {
			pool := migratedPool(t)
			a := quiet(t, 1)
			timer := timed(a)
			seedNoRankRoute(t, pool)
			seedRewritten(t, pool)
			oweOnePass(t, pool, a)
			now := fixedNow
			a.now = func() time.Time { return now }
			listing := a.Recover
			if boot {
				listing = a.Reconcile
			}
			rollback := fmt.Errorf("roll back the listing")
			run := func(abort bool) error {
				return store.Transact(pg.InClass(context.Background(), pg.ClassFacts), testpg.ForProject(pool), func(ctx context.Context, tx pgx.Tx) error {
					if err := testpg.TakeExclusive(ctx, tx); err != nil {
						return err
					}
					if _, err := listing(ctx, tx, nil, 0, intake.DispatchConsumerPosition{}); err != nil {
						return err
					}
					if _, passes := timer.told(); len(passes) != 0 {
						t.Fatalf("reported a listing pass before commit: %+v", passes)
					}
					now = now.Add(3 * time.Second)
					if abort {
						return rollback
					}
					return nil
				})
			}
			if err := run(true); !errors.Is(err, rollback) {
				t.Fatalf("rollback: got %v, want %v", err, rollback)
			}
			if owed, paid := owedCounts(a); owed != 1 || paid != 0 {
				t.Fatalf("rolled-back listing left owed=%d paid=%d, want 1, 0", owed, paid)
			}
			if _, passes := timer.told(); len(passes) != 0 {
				t.Fatalf("rolled-back listing reported passes: %+v", passes)
			}
			began := now
			if err := run(false); err != nil {
				t.Fatalf("commit listing: %v", err)
			}
			_, passes := timer.told()
			if len(passes) != 1 || passes[0].Paid != 1 || !passes[0].Began.Equal(began) || !passes[0].Ended.Equal(now) {
				t.Fatalf("listing reports %+v, want one pass paying 1 from %s to %s", passes, began, now)
			}
			if owed, paid, last := a.OwedPasses(); owed != 1 || paid != 1 || last != passes[0] {
				t.Fatalf("listing left owed=%d paid=%d last=%+v, want 1, 1 and %+v", owed, paid, last, passes[0])
			}
			applyUnsettled(t, pool, "github", "push-after-listing", intake.Push{Repo: "acme/widgets", Branch: "main", Before: "2222222", After: "3333333"},
				rewriteIssue{rewritten}, a)
			applyOwedPass(t, pool, a, time.Time{})
			if owed, paid := owedCounts(a); owed != 2 || paid != 1 {
				t.Fatalf("stale timed pass left owed=%d paid=%d, want 2, 1", owed, paid)
			}
			if _, reports := timer.told(); len(reports) != 1 {
				t.Fatalf("stale timed pass ran after listing: %+v", reports)
			}
		})
	}
}

func TestADispatchIssueFactThatSetsOrChangesAParentRunsItsOwnPass(t *testing.T) {
	t.Parallel()
	const moved = "LEGION-MOVED"
	for _, tc := range []struct {
		name     string
		recorded *record.Issue
		fact     intake.DispatchIssue
	}{
		{name: "a recorded root whose parent changes", recorded: new(queuedRoot(moved, "LEGION-P1", "Z", 1)),
			fact: intake.DispatchIssue{Key: moved, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: moved,
				Parent: "LEGION-P2", Rank: "Z", HandedOver: handed}},
		{name: "a recorded root whose parent is removed", recorded: new(queuedRoot(moved, "LEGION-P1", "Z", 1)),
			fact: intake.DispatchIssue{Key: moved, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: moved,
				Rank: "Z", HandedOver: handed}},
		{name: "an unrecorded root recorded with a parent",
			fact: intake.DispatchIssue{Key: moved, ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.created", Status: "todo", Title: moved,
				Parent: "LEGION-P1", Rank: "Z", HandedOver: handed}},
		{name: "an event with a re-read of a root's chain", recorded: new(queuedRoot(moved, "", "Z", 1)),
			fact: intake.DispatchIssue{Key: moved, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: "renamed",
				Rank: "Z", HandedOver: handed, Reread: map[string][]string{"LEGION-ELSEWHERE": {"LEGION-P9"}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const root = "LEGION-ROOT"
			pool := migratedPool(t)
			admission, reads := passCounted(t, 1)
			seedRewritten(t, pool)
			oweOnePass(t, pool, admission)
			if tc.recorded != nil {
				putIssue(t, pool, *tc.recorded)
			}
			seedWaiting(t, pool, root, "A")
			seedNoRankRoute(t, pool)
			reads.live = 0

			applyUnsettled(t, pool, "dispatch", "the-event", tc.fact, engineStub{}, admission)

			if reads.live == 0 {
				t.Fatal("the event read none of the project's live records, want its own pass's read")
			}
			if !holdsSlot(t, pool, root) {
				t.Fatalf("the event left %s waiting with a slot free, want it admitted by the event's own pass", root)
			}
			if owed, paid := owedCounts(admission); owed != 1 || paid != 1 {
				t.Fatalf("the event left the owed count %d and the count paid %d, want 1 and 1: its pass pays what the push owed", owed, paid)
			}
		})
	}
}

func TestAParentChangeKeepsItsOwnPassAfterTheWorkflowKeepsStatus(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		parent  string
		seq     int64
		ownPass bool
	}{
		{name: "changed parent", parent: "LEGION-P2", seq: 2, ownPass: true},
		{name: "removed parent", seq: 2, ownPass: true},
		{name: "unchanged parent", parent: "LEGION-P1", seq: 2},
		{name: "stale changed parent", parent: "LEGION-P2", seq: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission, reads := passCounted(t, 2)
			timer := timed(admission)
			const moved = "LEGION-MOVED"
			seedSlottedInPhase(t, pool, testProject, moved, "0", phase.Planning, func(issue *record.Issue) {
				issue.Status, issue.DispatchStatus = "in_progress", "todo"
				issue.Parent, issue.LastDispatchSeq = new("LEGION-P1"), 1
			})
			seedRewritten(t, pool)
			oweOnePass(t, pool, admission)
			seedWaiting(t, pool, inventoryRoot, "A")
			seedNoRankRoute(t, pool)
			reads.live = 0

			applyUnsettled(t, pool, "dispatch", "parent", intake.DispatchIssue{
				Key: moved, ResolvedRepo: "acme/widgets", Seq: tc.seq, Type: "issue.updated", Status: "todo",
				Title: moved, Parent: tc.parent, Rank: "0", HandedOver: handed,
			}, Handlers(record.NewStore(), testProject, admission.engine, admission)...)

			if got := issue(t, pool, moved); got.Status != "in_progress" || got.DispatchStatus != "todo" {
				t.Fatalf("workflow did not keep its status: %+v", got)
			}
			if holdsSlot(t, pool, inventoryRoot) != tc.ownPass || (reads.live > 0) != tc.ownPass {
				t.Errorf("waiting root admitted = %t, project reads = %d; want own pass = %t", holdsSlot(t, pool, inventoryRoot), reads.live, tc.ownPass)
			}
			owed, paid := owedCounts(admission)
			if tc.ownPass {
				if owed != 1 || paid != 1 {
					t.Errorf("owed = %d, paid = %d; want 1, 1 at the parent fact's commit", owed, paid)
				}
			} else if paid != 0 {
				t.Errorf("ordinary or stale observation paid %d owes, want none", paid)
			}
			if !tc.ownPass && tc.seq > 1 && owed != 2 {
				t.Errorf("unchanged-parent event left %d owes, want 2: it owes its pass without paying the standing owe", owed)
			}
			_, passes := timer.told()
			if (len(passes) > 0) != tc.ownPass {
				t.Errorf("committed passes = %+v, want own pass = %t", passes, tc.ownPass)
			}
		})
	}
}

func TestAQueuedRootMovedUnderALiveTreeAndBackWithinOneRestKeepsTheFirstEventsAdoption(t *testing.T) {
	t.Parallel()
	const tree, child = "LEGION-168", "LEGION-214"
	pool := migratedPool(t)
	admission := quiet(t, 1)
	seedOpenTree(t, pool, tree)
	putIssue(t, pool, queuedRoot(child, "", "B", 1))

	applyUnsettled(t, pool, "dispatch", "moved", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
		Status: "todo", Title: child, Parent: tree, Rank: "B", HandedOver: handed}, admission.engine, admission)
	if got := issue(t, pool, child); got.Tree != tree {
		t.Fatalf("after the move %s stands in the tree of %s, want it adopted into %s by the move's own transaction", child, got.Tree, tree)
	}
	applyUnsettled(t, pool, "dispatch", "moved-back", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated",
		Status: "todo", Title: child, Rank: "B", HandedOver: handed}, admission.engine, admission)
	settleAdmission(t, pool, admission)

	if got := issue(t, pool, child); got.Tree != tree || got.Parent != nil {
		t.Fatalf("after the move back %s = %#v, want it still in the tree of %s with no parent recorded", child, got, tree)
	}
}

func TestAParentChangeTheWorkflowConsumesBeforeItsSequenceFenceRunsItsOwnPass(t *testing.T) {
	t.Parallel()
	const tree, root, writeID = "LEGION-168", "LEGION-214", "5b0e6c1d-2a4f-4e8b-9c3d-7f1a2b3c4d5e"
	for _, path := range []struct {
		name     string
		arrange  func(t *testing.T, pool *pgxpool.Pool)
		event    func(seq int64, parent string) intake.DispatchIssue
		consumed func(t *testing.T, pool *pgxpool.Pool, seq int64) bool
	}{
		{name: "the marked event of a next change's own todo write",
			arrange: func(t *testing.T, pool *pgxpool.Pool) {
				t.Helper()
				if _, err := pool.Exec(context.Background(), `insert into status_write_ids (write_id, issue, outbox_row, read_seq) values ($1, $2, $3, $4)`,
					writeID, root, 900, 1); err != nil {
					t.Fatalf("keep the identity of %s's todo write: %v", root, err)
				}
			},
			event: func(seq int64, parent string) intake.DispatchIssue {
				fact := markedEvent(root, writeID, seq)
				fact.Parent = parent
				return fact
			},
			consumed: func(t *testing.T, pool *pgxpool.Pool, seq int64) bool {
				t.Helper()
				var matched int64
				if err := pool.QueryRow(context.Background(), `select coalesce(matched_seq, 0) from status_write_ids where write_id = $1`, writeID).Scan(&matched); err != nil {
					t.Fatalf("read the identity of %s's todo write: %v", root, err)
				}
				return matched == seq
			}},
		{name: "a stale hand-over's todo",
			arrange: func(t *testing.T, pool *pgxpool.Pool) {
				t.Helper()
				ended := fixedNow.Add(-time.Minute)
				putIssue(t, pool, record.Issue{Key: "LEGION-CLOSED", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
					Project: testProject, Title: "LEGION-CLOSED", Tree: "LEGION-CLOSED", Phase: phase.Done, Generation: 1, Status: "done",
					DispatchStatus: "done", LingerUntil: &ended})
				inTx(t, pool, func(tx pgx.Tx) {
					if err := record.NewStore().PutHandover(context.Background(), tx, record.Handover{Issue: root, Tree: "LEGION-CLOSED", Generation: 1}); err != nil {
						t.Fatalf("seed the hand-over's fence: %v", err)
					}
				})
			},
			event: func(seq int64, parent string) intake.DispatchIssue {
				return intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: seq, Type: "issue.updated", Status: "todo", Title: root,
					Parent: parent, Rank: "B", HandedOver: handed, DaemonActor: true, ClaimKnown: true}
			},
			consumed: func(t *testing.T, pool *pgxpool.Pool, _ int64) bool {
				t.Helper()
				var fenced bool
				if err := pool.QueryRow(context.Background(), `select exists (select 1 from handovers where issue = $1)`, root).Scan(&fenced); err != nil {
					t.Fatalf("read the hand-over's fence of %s: %v", root, err)
				}
				return !fenced
			}},
	} {
		for _, tc := range []struct {
			name    string
			seq     int64
			parent  string
			ownPass bool
		}{
			{name: "a changed parent", seq: 2, parent: tree, ownPass: true},
			{name: "an unchanged parent", seq: 2},
			{name: "a stale changed parent", seq: 1, parent: tree},
		} {
			t.Run(path.name+", "+tc.name, func(t *testing.T) {
				t.Parallel()
				pool := migratedPool(t)
				admission, reads := passCounted(t, 1)
				timer := timed(admission)
				handlers := Handlers(record.NewStore(), testProject, admission.engine, admission)
				seedOpenTree(t, pool, tree)
				putIssue(t, pool, queuedRoot(root, "", "B", 1))
				path.arrange(t, pool)
				seedRewritten(t, pool)
				oweOnePass(t, pool, admission)
				seedNoRankRoute(t, pool)
				reads.live = 0

				applyUnsettled(t, pool, "dispatch", "the-event", path.event(tc.seq, tc.parent), handlers...)

				if tc.seq > 1 && !path.consumed(t, pool, tc.seq) {
					t.Fatalf("the workflow did not consume the event at %d before its sequence fence, want it consumed: the case's premise", tc.seq)
				}
				got := issue(t, pool, root)
				owed, paid := owedCounts(admission)
				_, passes := timer.told()
				switch {
				case tc.ownPass:
					if got.Tree != tree || reads.live == 0 || owed != 1 || paid != 1 || len(passes) != 1 {
						t.Fatalf("after the event %s stands in the tree of %s, the project was read %d times, the owed count is %d with %d paid and %d passes committed; "+
							"want it adopted into %s by the event's own pass, which reads the project, pays the 1 pass owed before it and commits",
							root, got.Tree, reads.live, owed, paid, len(passes), tree)
					}
					applyUnsettled(t, pool, "dispatch", "moved-back", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated",
						Status: "todo", Title: root, Rank: "B", HandedOver: handed}, handlers...)
					settleAdmission(t, pool, admission)
					if got := issue(t, pool, root); got.Tree != tree || got.Parent != nil {
						t.Fatalf("after the move back %s = %#v, want it still in the tree of %s with no parent recorded", root, got, tree)
					}
				case tc.seq > 1:
					if got.Tree != root || got.Parent != nil || got.LastDispatchSeq != tc.seq || reads.live != 0 || owed != 2 || paid != 0 || len(passes) != 0 {
						t.Fatalf("after the event %s = %#v, the project was read %d times, the owed count is %d with %d paid and %d passes committed; "+
							"want the observation recorded at %d with the root its own tree, no read, the event's pass owed beside the 1 before it, none paid",
							root, got, reads.live, owed, paid, len(passes), tc.seq)
					}
				default:
					if got.Tree != root || got.Parent != nil || got.LastDispatchSeq != 1 || reads.live != 0 || paid != 0 || len(passes) != 0 {
						t.Fatalf("after the event %s = %#v, the project was read %d times, %d owed passes were paid and %d passes committed; "+
							"want the record as it stood at 1, no read and nothing paid",
							root, got, reads.live, paid, len(passes))
					}
				}
			})
		}
	}
}

func TestTheOwedPassWakesTheControllerForASlotItsReleaseLeftFree(t *testing.T) {
	t.Parallel()
	const done = "LEGION-208"
	pool := migratedPool(t)
	admission := quiet(t, 1)
	registerController(t, pool)
	seedSlotted(t, pool, done, "A")

	applyUnsettled(t, pool, "dispatch", "phase-done", intake.DispatchIssue{Key: done, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
		Status: "in_progress", Title: done, Rank: "A", HandedOver: handed}, engineStub{store: record.NewStore(), done: done}, admission)
	assertControllerNotices(t, pool, nil)
	if !holdsSlot(t, pool, done) {
		t.Fatalf("%s gave its slot back in its own fact, want the owed pass to release it", done)
	}

	settleAdmission(t, pool, admission)

	assertSlots(t, pool, nil)
	assertControllerNotices(t, pool, []effect{
		{kind: record.OutboxKindControllerNotice, issue: done, payload: record.ControllerNotice{Kind: record.SlotFreeNotice}},
	})
}

func TestAnUnlabelledTodoEventOwesItsWakeToTheNextPass(t *testing.T) {
	t.Parallel()
	const running = "LEGION-RUNNING"
	todoNotice := func(issue string) effect {
		return effect{kind: record.OutboxKindControllerNotice, issue: issue, payload: record.ControllerNotice{Kind: record.TodoNotice}}
	}
	slotFree := effect{kind: record.OutboxKindControllerNotice, issue: running, payload: record.ControllerNotice{Kind: record.SlotFreeNotice}}
	t.Run("the first owing event's issue, due after that event", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		admission, reads := passCounted(t, 2)
		now := fixedNow
		admission.now = func() time.Time { return now }
		registerController(t, pool)
		seedSlotted(t, pool, running, "A")

		applyUnsettled(t, pool, "dispatch", "todo-1", unlabelledTodo("LEGION-1"), engineStub{}, admission)
		now = fixedNow.Add(5 * time.Second)
		applyUnsettled(t, pool, "dispatch", "todo-2", unlabelledTodo("LEGION-2"), engineStub{}, admission)
		if reads.live != 0 {
			t.Fatalf("the two events read the project's live records %d times, want none", reads.live)
		}
		assertTodoWakeRow(t, pool, "LEGION-1", fixedNow, record.TodoHeldAt)

		now = fixedNow.Add(10 * time.Second)
		settleAdmission(t, pool, admission)

		assertControllerNotices(t, pool, []effect{todoNotice("LEGION-1")})
		assertTodoWakeRow(t, pool, "LEGION-1", fixedNow, fixedNow.Add(todoWakeDelay))
	})
	t.Run("a slot free after the paying pass's releases", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		admission := quiet(t, 1)
		registerController(t, pool)
		seedSlotted(t, pool, running, "A")

		applyUnsettled(t, pool, "dispatch", "todo-1", unlabelledTodo("LEGION-1"), engineStub{}, admission)
		applyUnsettled(t, pool, "dispatch", "done", intake.DispatchIssue{Key: running, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
			Status: "in_progress", Title: running, Rank: "A", HandedOver: handed}, engineStub{store: record.NewStore(), done: running}, admission)
		settleAdmission(t, pool, admission)

		assertSlots(t, pool, nil)
		assertControllerNotices(t, pool, []effect{todoNotice("LEGION-1"), slotFree})
	})
	t.Run("no slot free, and the wake paid", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		admission := quiet(t, 1)
		registerController(t, pool)
		seedSlotted(t, pool, running, "A")

		applyUnsettled(t, pool, "dispatch", "todo-1", unlabelledTodo("LEGION-1"), engineStub{}, admission)
		settleAdmission(t, pool, admission)
		assertControllerNotices(t, pool, nil)

		applyUnsettled(t, pool, "dispatch", "done", intake.DispatchIssue{Key: running, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
			Status: "in_progress", Title: running, Rank: "A", HandedOver: handed}, engineStub{store: record.NewStore(), done: running}, admission)
		settleAdmission(t, pool, admission)

		assertControllerNotices(t, pool, []effect{slotFree})
	})
}

func TestRootsArrivingWithinOneRestAreAdmittedInLineOrder(t *testing.T) {
	t.Parallel()
	const first, second = "LEGION-FIRST", "LEGION-SECOND"
	pool := migratedPool(t)
	admission := quiet(t, 1)
	seedNoRankRoute(t, pool)

	applyUnsettled(t, pool, "dispatch", "first", intake.DispatchIssue{Key: first, ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.created",
		Status: "todo", Title: first, Rank: "B", HandedOver: handed}, engineStub{}, admission)
	applyUnsettled(t, pool, "dispatch", "second", intake.DispatchIssue{Key: second, ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.created",
		Status: "todo", Title: second, Rank: "A", HandedOver: handed}, engineStub{}, admission)
	if applied := settleOwedPasses(t, pool, admission); applied != 1 {
		t.Fatalf("%d owed passes settled the two arrivals, want one", applied)
	}

	assertSlots(t, pool, []record.Slot{{Issue: second, Index: 0, AdmittedAt: fixedNow}})
	assertWaiting(t, pool, []string{first})
}

func TestAPassOwedAtAStopIsRunByTheBootsOwnPasses(t *testing.T) {
	t.Parallel()
	const root = "LEGION-ARRIVED"
	pool := migratedPool(t)
	stopped := quiet(t, 1)
	seedNoRankRoute(t, pool)
	applyUnsettled(t, pool, "dispatch", "arrive", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.created",
		Status: "todo", Title: root, Rank: "A", HandedOver: handed}, engineStub{}, stopped)
	if owed, paid := owedCounts(stopped); owed != 1 || paid != 0 {
		t.Fatalf("the arrival left the owed count %d and the count paid %d, want 1 and 0", owed, paid)
	}
	assertSlots(t, pool, nil)

	booted := quiet(t, 1)
	rankBoot(t, pool, booted)
	applyUnsettled(t, pool, "boot", "boot:LEGION:2", intake.DaemonBooted{Boot: 2}, engineStub{}, booted)
	assertSlots(t, pool, nil)
	if owed, _ := owedCounts(booted); owed != 0 {
		t.Fatalf("the booted admission owes %d passes, want none: the boot's own passes run what the stop owed", owed)
	}

	drainRank(t, pool, booted)

	assertSlots(t, pool, []record.Slot{{Issue: root, Index: 0, AdmittedAt: fixedNow}})
}
