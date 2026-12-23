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
	"sync/atomic"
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
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// owedTimer is the owed pass's timer as these tests see it (OwedPassTimer): every owed count and
// every committed pass admission tells it, in order.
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

// told is what the timer has been told so far.
func (t *owedTimer) told() ([]uint64, []PassReport) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.owes), slices.Clone(t.passes)
}

// timed is admission with an owed-pass timer of its own registered (UseOwedPassTimer).
func timed(admission *Admission) *owedTimer {
	timer := &owedTimer{}
	admission.UseOwedPassTimer(timer)
	return timer
}

// seedNoRankRoute stores the unread rank state of a Dispatch that serves no delivery-rank route
// (record.RankReasonNoRoute): the line keeps the order it had before the reader for display
// (record.LineBeforeRank), and no pass starts a new run on it, as under any other unread state.
func seedNoRankRoute(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutRankState(context.Background(), tx, testProject,
			record.RankState{Unread: &record.RankUnread{Reason: record.RankReasonNoRoute, Since: fixedNow}}); err != nil {
			t.Fatalf("seed the unread rank state of no route: %v", err)
		}
	})
}

// seedCurrentRank stores a delivery-rank decision read for the test project's line as it stands,
// with its holders and the issues that wait for a slot (seedFixtureRank): the one state in which a
// pass starts a new run. So a pass that finds the line, the holders and the waiters as they stood
// admits the first root of the line into a free slot with no rank read of its own, and a test
// reads which pass admitted it. An admission of its own judges the line, so the admission under
// test counts no read of the project for it and owes and pays nothing.
func seedCurrentRank(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedFixtureRank(t, pool, quiet(t, 0))
}

// seedCurrentRankSeeing is seedCurrentRank of a decision Dispatch read once it held each issue of
// seen at the sequence seen gives it (record.RankReadSet), past the observation of it the daemon
// has applied, as a read can be ahead of the Dispatch consumer. An event that then observes one of
// them at that sequence is no newer than the read, so it leaves the decision current
// (observeRank).
func seedCurrentRankSeeing(t *testing.T, pool *pgxpool.Pool, seen map[string]int64) {
	t.Helper()
	seedCurrentRank(t, pool)
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := context.Background(), record.NewStore()
		state, err := records.RankState(ctx, tx, testProject)
		if err != nil || state.Decision == nil {
			t.Fatalf("read the seeded rank state = %+v, %v; want its decision", state, err)
		}
		for key, seq := range seen {
			if _, read := state.Decision.ReadSet.Issues[key]; !read {
				t.Fatalf("the seeded decision read no issue %s: %+v", key, state.Decision.ReadSet)
			}
			state.Decision.ReadSet.Issues[key] = seq
		}
		if err := records.PutRankState(ctx, tx, testProject, state); err != nil {
			t.Fatalf("store the seeded rank state: %v", err)
		}
	})
}

// owedCounts is what admission says of the owed pass (Admission.OwedPasses), without the last
// pass.
func owedCounts(a *Admission) (owed, paid uint64) {
	owed, paid, _ = a.OwedPasses()
	return owed, paid
}

// rewriteIssue is a handler that rewrites one recorded issue as it stands (recordtest.WriteIssue),
// which keeps the mark of a written record (record.RecordsWritten) for whatever fact it runs
// beside, so each kind is applied as a fact that wrote a record admission reads.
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

// rewritten is the issue rewriteIssue rewrites in these tests: done, so no pass reads it
// (record.Store.LiveIssues).
const rewritten = "LEGION-990"

func seedRewritten(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	putIssue(t, pool, record.Issue{Key: rewritten, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: rewritten, Tree: rewritten, Phase: phase.Done, Generation: 1, Status: "done", DispatchStatus: "done"})
}

// oweOnePass owes one pass on a: a push beside the handler that rewrites rewritten, which the
// caller has seeded (seedRewritten), so the push wrote a record admission reads and the pass rule
// owes its pass (oweWritten).
func oweOnePass(t *testing.T, pool *pgxpool.Pool, a *Admission) {
	t.Helper()
	applyUnsettled(t, pool, "github", "the-push-before", intake.Push{Repo: "acme/widgets", Branch: "main", Before: "1111111", After: "2222222"},
		rewriteIssue{rewritten}, a)
}

// settleOwer is a handler whose settle owes its admission a pass (Admission.oweOnce), as
// oweSettledStarts owes one where the workflow's settle wrote a start that waits for a slot of an
// issue holding none.
type settleOwer struct{ a *Admission }

func (settleOwer) Apply(context.Context, pgx.Tx, intake.Fact) (intake.Result, error) {
	return intake.Result{}, nil
}

func (settleOwer) OpenFact(ctx context.Context) context.Context { return ctx }

func (s settleOwer) SettleFact(ctx context.Context, _ pgx.Tx) error {
	s.a.oweOnce(ctx, true)
	return nil
}

// A fact that owes admission a pass for a record it wrote, and whose settle owes one too, owes one
// pass: the debt is the fact's (factDebt), raised once at its commit, so the owed count says how
// many facts owe a pass, and the one owed pass after it settles the count.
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

// thePush is the fact these debt cases apply beside rewriteIssue, which makes it owe a pass.
var thePush = intake.Push{Repo: "acme/widgets", Branch: "main", Before: "1111111", After: "2222222"}

// errRolledBack ends a transaction these cases roll back on purpose.
var errRolledBack = errors.New("rolled back on purpose")

// A fact's settle registers its debt's one owe on the transaction it settles in, so a transaction
// that rolls back takes the owe with it, and a commit of the same fact on its ctx again, as a
// retry that kept the ctx makes it, owes one pass.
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

// nestedFact applies a fact joined inside the fact it is a handler of (intake.ApplyFact on the
// same pool joins the open transaction on a savepoint), whose settle registers its owe and which
// then fails (failingSettle, settled after admission), so its savepoint rolls back with that owe,
// and goes on as if it had not run.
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

// failingSettle is a handler that fails its fact at its settle, after every settler before it.
type failingSettle struct{}

func (failingSettle) Apply(context.Context, pgx.Tx, intake.Fact) (intake.Result, error) {
	return intake.Result{}, nil
}

func (failingSettle) OpenFact(ctx context.Context) context.Context { return ctx }

func (failingSettle) SettleFact(context.Context, pgx.Tx) error { return errRolledBack }

// A fact joined inside another owes its own pass on its own savepoint, so its rollback takes its
// owe alone, and the fact around it still owes one.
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

// heldRetroRelease is a handler whose settle releases key, a parent held before its retro for its
// children with nothing beneath it, through the engine (workflow.Engine.StartHeldRetro), as a
// pass's release of a held retro does. The core queues the retro's task at settlement,
// and the permitted run must have its slot back before that task can be dispatched.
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

// A start the settle writes waiting for a slot of an issue whose slot that same settle restores
// waits for nothing, so a fact that owed no pass of its own owes none: the slot check reads the
// slots after the restore (SettleFact). The fixture grants the run a permit and seeds
// no review binding.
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
		granted, err := records.GrantRunPermit(ctx, tx, spParent, record.RunPermit{Generation: held.Generation,
			GrantedAt: fixedNow.Add(-time.Hour), Source: record.RunPermitAdmission})
		if err != nil || !granted {
			t.Fatalf("grant the original run of %s its permit: granted %t, err %v", spParent, granted, err)
		}
	})
	if holdsSlot(t, pool, spParent) {
		t.Fatalf("%s holds a slot before the release, want none", spParent)
	}
	before, paid := owedCounts(admission)

	applyUnsettled(t, pool, "github", "the-held-retro-release", thePush, heldRetroRelease{engine: admission.engine, key: spParent}, admission)
	if got := issue(t, pool, spParent); got.Phase != phase.Retro || got.Hold != nil || !holdsSlot(t, pool, spParent) {
		t.Fatalf("%s after the release = phase %s, hold %+v, holding a slot %t; want retro, its permitted slot restored",
			spParent, got.Phase, got.Hold, holdsSlot(t, pool, spParent))
	}
	if starts := startsOf(t, pool, spParent); len(starts) == 0 {
		t.Fatalf("%s after the release has no start, want its retro's", spParent)
	}
	if owed, nowPaid := owedCounts(admission); owed != before || nowPaid != paid {
		t.Fatalf("after the release, owed %d and paid %d; want both as before, %d and %d: the restored slot leaves nothing waiting", owed, nowPaid, before, paid)
	}
}

// Two facts opened from one ctx, as the facts kept for a pull request are replayed from the ctx
// of the fact that recorded it (intake's replayRecorded), each owe their own pass.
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

// An operation whose ctx no admission's OpenFact opened owes as it did before facts kept a debt:
// its apply's owe at once, and nothing at its settle. A tick applied through the engine's ctx
// alone brings a parent back, runs its own pass and owes none, though its settle writes the
// parent's start that waits for a slot.
func TestAFactWithNoDebtOwesAsBefore(t *testing.T) {
	t.Parallel()
	pool, admission, _ := pnMovedParent(t, phase.Implementing, nil, "api", intake.HandoffComplete{Generation: 1, Issue: spParent,
		Role: claim.RoleImplementer, Claim: pwRoleToken(t, spParent, claim.RoleImplementer), Summary: "implemented", Commit: "head-42",
		HandoffRecord: "implement-1", HandoffVersion: 1}, phase.Testing, "the implementer completed implementing")
	inTx(t, pool, func(tx pgx.Tx) {
		// Keep the fixture's owed start subject to first admission rather than a continuation.
		if err := record.NewStore().ClearRunPermit(t.Context(), tx, spParent, 1); err != nil {
			t.Fatal(err)
		}
	})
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

// intakeFactKinds is every fact type of package intake, read from its own source: each type with
// the method that makes a type an intake.Fact (namedIssue), in name order. A kind added there is
// in this list the moment it is added.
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

// passRule is what the pass rule (Apply) does with a fact that wrote a record admission reads.
type passRule int

const (
	// runsItsPass: the fact runs the pass in its own transaction and pays the owed count.
	runsItsPass passRule = iota
	// owesItsPass: the fact reads nothing of the project, admits nothing and owes one pass.
	owesItsPass
	// judgesTheBlock: the linger deadline reads the project to judge the block, promotes nothing
	// and owes nothing.
	judgesTheBlock
	// sweepsTheEntries: the entry sweep reads the project for its own work, promotes nothing and
	// owes nothing.
	sweepsTheEntries
)

// inventoryRoot is the root each row of the inventory waits in the line with a slot free.
const inventoryRoot = "LEGION-101"

// Every fact kind of package intake runs its own admission pass or owes one, and the inventory
// says which for each, so a kind added to intake fails here, by name, until a row says what the
// pass rule does with it. The kinds are read from intake's source (intakeFactKinds), which reaches
// the kinds the engine's switch names no case for. Each row applies its kind beside a handler that
// rewrites one recorded issue unchanged, so the fact wrote a record admission reads, over a project
// where any pass admits the root waiting with a slot free, after a push that owed one pass. A kind
// that runs its pass (the facts the pass rule runs a pass for in their own transaction, Apply)
// admits the root at its own commit, reads the project as often as its row says, and pays the
// pass the push owed; every other kind reads nothing of the project, admits nothing, and owes one
// more pass, which intake.OwedPass pays by admitting the root. Four kinds take an arrangement of
// their own: a rank read answers an ask the admission holds out, the Dispatch consumer's position
// reaches a held root's target, a hand-over consumes its fence, and the owed pass itself runs the
// pass and pays. The hand-over also makes the child it hands over a new root in the line, which no
// decision read before the fact covers, so its own pass starts no new run on that decision and
// asks for a read whose line names the new root; the root starts in the transaction of the answer
// to that ask, the rank read's own pass, ahead of the new root ranked below it. Two take a rule of
// their own: the linger deadline judges the block and promotes nothing, and the entry sweep makes
// its own read and owes nothing.
//
// A Dispatch issue fact also has rows of its own for a close, applied through the mirror of
// Dispatch's issues first, as the daemon's handler order has it: a fact that ends a recorded run's
// wait runs the pass in its own transaction, and the run its pass gives a row back to is the root
// the row names. A prerequisite's close gives the row back to the run its blocked-by link released,
// and so does the removal of that link from the run's own row; a link's close gives it back to a
// run that carries no mark of a release, as a parent back from awaiting_children with its link
// still open does; and a child's completion returns its parent from awaiting_children. The same
// close with no run waiting on it owes its pass, as the other kinds that owe theirs, and so does
// each close that leaves the run waiting on its other wait: the completion of one of two children
// its parent waits on, a child's completion while the parent's link is open, a link's close while
// the run's child is open, and a child's completion beside a sibling whose done record the copy
// shows reopened. A person's answer of the question a root waits on, and their approval of the
// design document its gate waits on, have rows of their own as well, applied through the workflow
// engine as the daemon's handler order has it: each answers the root's wait on the root's own
// record, so it runs the pass in its own transaction, and the root that pass resumes takes its
// row back.
func TestEveryFactKindRunsItsOwnPassOrOwesOne(t *testing.T) {
	t.Parallel()
	// handedChild is the child the hand-over's row hands over, which the hand-over makes the root
	// of a tree of its own: a new run in the line.
	const handedChild = "LEGION-104"
	type row struct {
		rule passRule
		// reads is how often a row whose fact runs its pass reads the project's live records
		// (LiveIssues) in the fact's transaction. The pass reads them once at its start; it reads
		// what its promotions and restores wrote again by key, from that read and the
		// transaction's own writes (refreshWritten), so a pass that writes nothing before them
		// reads once. A pass whose childrenWaits takes a parent back from awaiting_children reads
		// the project again after that write to judge the parent at the phase it returned to.
		reads int
		// kind is the fact kind the row applies, where the row's name is a case of that kind rather
		// than the kind itself.
		kind string
		// root is the root the row's pass admits, inventoryRoot where the row names none.
		root string
		// adds is the root the row's fact itself adds to the line, where it adds one that the
		// decision does not rank: the fact's own pass starts root, which the decision ranks ahead of
		// it (newRunsOf), and asks for a read whose line names it.
		adds string
		// mirrored applies the fact through the mirror of Dispatch's issues first, so the fact
		// writes the row of the issue it observes.
		mirrored bool
		// engine applies the fact through the workflow engine after the mirror, as the daemon's
		// handler order has it, so the fact writes what its own handler writes.
		engine bool
		// arrange seeds the row's records and owes the pass the row's fact pays or adds to
		// (oweOnePass), and answers the fact to apply.
		arrange func(t *testing.T, pool *pgxpool.Pool, a *Admission) intake.Fact
	}
	waiting := func(fact intake.Fact) func(*testing.T, *pgxpool.Pool, *Admission) intake.Fact {
		return func(t *testing.T, pool *pgxpool.Pool, a *Admission) intake.Fact {
			t.Helper()
			oweOnePass(t, pool, a)
			seedWaiting(t, pool, inventoryRoot, "A")
			seedCurrentRank(t, pool)
			return fact
		}
	}
	rows := map[string]row{
		"ProjectResumed": {rule: runsItsPass, reads: 1, arrange: waiting(intake.ProjectResumed{})},
		"CatchUpApplied": {rule: runsItsPass, reads: 1, arrange: waiting(intake.CatchUpApplied{})},
		"DaemonBooted":   {rule: runsItsPass, reads: 1, arrange: waiting(intake.DaemonBooted{Boot: 1})},
		"TaskConfirmed":  {rule: owesItsPass, arrange: waiting(intake.TaskConfirmed{})},
		"ProjectUpdated": {rule: runsItsPass, reads: 1, arrange: waiting(intake.ProjectUpdated{Project: "OTHER", Seq: 1})},
		"RankExpired":    {rule: runsItsPass, reads: 1, arrange: waiting(intake.RankExpired{})},
		"ControllerTick": {rule: runsItsPass, reads: 1, arrange: waiting(intake.ControllerTick{})},
		"SignalDeadline": {rule: runsItsPass, reads: 1, arrange: waiting(intake.SignalDeadline{})},
		"LingerDeadline": {rule: judgesTheBlock, arrange: waiting(intake.LingerDeadline{})},
		"EntrySweep":     {rule: sweepsTheEntries, arrange: waiting(intake.EntrySweep{})},
		"MergeRead":      {rule: runsItsPass, reads: 1, arrange: waiting(intake.MergeRead{})},
		"RankDecisionRead": {rule: runsItsPass, reads: 1, arrange: func(t *testing.T, pool *pgxpool.Pool, a *Admission) intake.Fact {
			t.Helper()
			seedWaiting(t, pool, inventoryRoot, "A")
			rankBoot(t, pool, a)
			ask := rankAsk(t, a)
			answer := buildTestRank(t, pool, a, ask, record.PriorityFirst)
			oweOnePass(t, pool, a)
			return intake.RankDecisionRead{Ask: ask, Answer: &answer}
		}},
		// The release reads the project's live records itself, to judge each held root's tree
		// before it applies the held summaries (release), and its pass reads them again after those
		// writes to judge the records the release left.
		"DispatchConsumerPosition": {rule: runsItsPass, reads: 2, root: "LEGION-102", arrange: func(t *testing.T, pool *pgxpool.Pool, a *Admission) intake.Fact {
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
		"Handover": {rule: runsItsPass, reads: 1, adds: handedChild, arrange: func(t *testing.T, pool *pgxpool.Pool, a *Admission) intake.Fact {
			t.Helper()
			oweOnePass(t, pool, a)
			const lingering, child = "LEGION-103", handedChild
			// The hand-over row stands only once the root's linger has ended.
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
			seedCurrentRank(t, pool)
			return intake.Handover{Issue: child, Tree: lingering, Generation: 1}
		}},
		"OwedPass": {rule: runsItsPass, reads: 1, arrange: func(t *testing.T, pool *pgxpool.Pool, a *Admission) intake.Fact {
			t.Helper()
			oweOnePass(t, pool, a)
			seedWaiting(t, pool, inventoryRoot, "A")
			seedCurrentRank(t, pool)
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
	// A Force start request the daemon has not prepared (no authorized request read from
	// Dispatch) is refused before admission reads the project, so it admits nothing; like any
	// fact that wrote a record and ran no pass, it owes one.
	rows["ForceStart"] = row{rule: owesItsPass, arrange: func(t *testing.T, pool *pgxpool.Pool, a *Admission) intake.Fact {
		t.Helper()
		a.UseForceStart(true)
		return waiting(intake.ForceStart{Issue: inventoryRoot, RequestID: "b812db76-195c-432d-a076-389a9ce25b14"})(t, pool, a)
	}}
	// waiter is the run the prerequisite's close ends the wait of, and prerequisite the issue its
	// blocked-by link names, which Legion keeps no record of.
	const waiter, prerequisite = "LEGION-106", "LEGION-107"
	closes := func(key, parent string) intake.DispatchIssue {
		return intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "done",
			Title: key, Parent: parent, Rank: "Z"}
	}
	// waiterWaits seeds waiter as a started run whose blocked-by link names prerequisite, still in
	// progress, and runs the tick's pass, which gives waiter's row back for the wait.
	waiterWaits := func(t *testing.T, pool *pgxpool.Pool, a *Admission) {
		t.Helper()
		seedStarted(t, pool, waiter, phase.Implementing, nil)
		seedMirror(t, pool, waiter, "in_progress", prerequisite)
		seedMirror(t, pool, prerequisite, "in_progress")
		tick(t, pool, a, "the-wait-begins")
		if got := issue(t, pool, waiter); !record.Continues(got) || got.ReleasedForWaitAt == nil || holdsSlot(t, pool, waiter) {
			t.Fatalf("%s = permit %+v, release mark %v, holding a row %t; want a permitted run whose row went back for its wait",
				waiter, got.RunPermit, got.ReleasedForWaitAt, holdsSlot(t, pool, waiter))
		}
	}
	rows["DispatchIssue that closes a prerequisite a run waits on"] = row{rule: runsItsPass, reads: 1, kind: "DispatchIssue", root: waiter,
		mirrored: true, arrange: func(t *testing.T, pool *pgxpool.Pool, a *Admission) intake.Fact {
			t.Helper()
			waiterWaits(t, pool, a)
			oweOnePass(t, pool, a)
			return closes(prerequisite, "")
		}}
	rows["DispatchIssue that removes the last unfinished blocked-by link of a waiting run"] = row{rule: runsItsPass, reads: 1,
		kind: "DispatchIssue", root: waiter, mirrored: true, arrange: func(t *testing.T, pool *pgxpool.Pool, a *Admission) intake.Fact {
			t.Helper()
			waiterWaits(t, pool, a)
			oweOnePass(t, pool, a)
			return intake.DispatchIssue{Key: waiter, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "in_progress",
				Title: waiter, Rank: waiter, HandedOver: handed}
		}}
	rows["DispatchIssue where a link closes on an unmarked permitted run"] = row{rule: runsItsPass, reads: 1, kind: "DispatchIssue",
		root: spParent, mirrored: true, arrange: func(t *testing.T, pool *pgxpool.Pool, a *Admission) intake.Fact {
			t.Helper()
			// spParent's first pass gives its row back for its link, its move to awaiting_children
			// clears the mark of that release, and its return once its child closes leaves it waiting
			// on its link with no row and no mark.
			seedMirror(t, pool, spParent, "in_progress", prerequisite)
			seedMirror(t, pool, prerequisite, "in_progress")
			parentWaitsOn(t, pool, a, spChild)
			spMirror(t, pool, spChild, "done", spParent, 2)
			spPass(t, pool, a)
			if got := issue(t, pool, spParent); got.Phase != phase.Implementing || !record.Continues(got) || got.ReleasedForWaitAt != nil ||
				holdsSlot(t, pool, spParent) {
				t.Fatalf("%s = phase %s, permit %+v, release mark %v, holding a row %t; want a permitted run back from its children that waits on its link with no row and no mark",
					spParent, got.Phase, got.RunPermit, got.ReleasedForWaitAt, holdsSlot(t, pool, spParent))
			}
			oweOnePass(t, pool, a)
			return closes(prerequisite, "")
		}}
	// rootChild is the child in backlog that waiter, a root at admitted, waits on beside its link.
	const rootChild = "LEGION-109"
	// rootWaitsOnLinkAndChild seeds waiter as a started root at admitted whose gate is open, so its
	// first phase waits for its link to prerequisite and for rootChild, and runs the tick's pass,
	// which gives its row back for both.
	rootWaitsOnLinkAndChild := func(t *testing.T, pool *pgxpool.Pool, a *Admission) {
		t.Helper()
		seedStarted(t, pool, waiter, phase.Admitted, nil)
		seedGate(t, pool, record.DesignGate{Issue: waiter, ArtifactID: "spec-" + waiter, LatestVersion: 1, ApprovedVersion: new(1)})
		seedMirror(t, pool, waiter, "in_progress", prerequisite)
		seedMirror(t, pool, prerequisite, "in_progress")
		seedMirrorChild(t, pool, rootChild, "backlog", waiter)
		tick(t, pool, a, "the-waits-begin")
		if got := issue(t, pool, waiter); got.Phase != phase.Admitted || !record.Continues(got) || got.ReleasedForWaitAt == nil ||
			holdsSlot(t, pool, waiter) {
			t.Fatalf("%s = phase %s, permit %+v, release mark %v, holding a row %t; want a permitted run at admitted whose row went back for its waits",
				waiter, got.Phase, got.RunPermit, got.ReleasedForWaitAt, holdsSlot(t, pool, waiter))
		}
	}
	rows["DispatchIssue where a link closes while the run's children still wait"] = row{rule: owesItsPass, kind: "DispatchIssue",
		mirrored: true, arrange: func(t *testing.T, pool *pgxpool.Pool, a *Admission) intake.Fact {
			t.Helper()
			rootWaitsOnLinkAndChild(t, pool, a)
			return waiting(closes(prerequisite, ""))(t, pool, a)
		}}
	rows["DispatchIssue where a child closes while the parent's link is open"] = row{rule: owesItsPass, kind: "DispatchIssue",
		mirrored: true, arrange: func(t *testing.T, pool *pgxpool.Pool, a *Admission) intake.Fact {
			t.Helper()
			rootWaitsOnLinkAndChild(t, pool, a)
			return waiting(closes(rootChild, waiter))(t, pool, a)
		}}
	rows["DispatchIssue that completes a child its parent waits on"] = row{rule: runsItsPass, reads: 2, kind: "DispatchIssue", root: spParent,
		mirrored: true, arrange: func(t *testing.T, pool *pgxpool.Pool, a *Admission) intake.Fact {
			t.Helper()
			parentWaitsOn(t, pool, a, spChild)
			oweOnePass(t, pool, a)
			return closes(spChild, spParent)
		}}
	const sibling = "LEGION-302"
	rows["DispatchIssue that completes one of two children its parent waits on"] = row{rule: owesItsPass, kind: "DispatchIssue",
		mirrored: true, arrange: func(t *testing.T, pool *pgxpool.Pool, a *Admission) intake.Fact {
			t.Helper()
			parentWaitsOn(t, pool, a, spChild, sibling)
			return waiting(closes(spChild, spParent))(t, pool, a)
		}}
	rows["DispatchIssue where a reopen the copy shows ahead of a done child record keeps the parent waiting"] = row{rule: owesItsPass,
		kind: "DispatchIssue", mirrored: true, arrange: func(t *testing.T, pool *pgxpool.Pool, a *Admission) intake.Fact {
			t.Helper()
			parentWaitsOn(t, pool, a, spChild, sibling)
			// The sibling's record is done, and the copy shows a reopen of it ahead of that record,
			// as the boot listing or the controller tick's re-read writes one before intake applies
			// its event (record's closedByRecord).
			putIssue(t, pool, record.Issue{Key: sibling, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: testProject, Title: sibling, Tree: spParent, Parent: new(spParent), Phase: phase.Done, Generation: 1,
				Status: "done", DispatchStatus: "done", LastDispatchSeq: 1, Rank: sibling})
			spMirror(t, pool, sibling, "in_progress", spParent, 2)
			return waiting(closes(spChild, spParent))(t, pool, a)
		}}
	rows["DispatchIssue that closes a prerequisite no run waits on"] = row{rule: owesItsPass, kind: "DispatchIssue", mirrored: true,
		arrange: func(t *testing.T, pool *pgxpool.Pool, a *Admission) intake.Fact {
			t.Helper()
			seedMirror(t, pool, prerequisite, "in_progress")
			return waiting(closes(prerequisite, ""))(t, pool, a)
		}}
	// asker is the root the person's answer resumes, which waits on its question ask-q.
	const asker = "LEGION-108"
	rows["DispatchAskClosed that answers the question a root waits on"] = row{rule: runsItsPass, reads: 1, kind: "DispatchAskClosed", root: asker,
		mirrored: true, engine: true, arrange: func(t *testing.T, pool *pgxpool.Pool, a *Admission) intake.Fact {
			t.Helper()
			seedSlotted(t, pool, asker, "U")
			seedArchitectClaim(t, pool, asker, true)
			seedHandBack(t, pool, asker, "ask-q", 5)
			tick(t, pool, a, "the-person-wait-begins")
			if got := issue(t, pool, asker); !got.AwaitingPerson() || !record.Continues(got) || holdsSlot(t, pool, asker) {
				t.Fatalf("%s = phase %s, permit %+v, holding a row %t; want a permitted run waiting on a person with no row",
					asker, got.Phase, got.RunPermit, holdsSlot(t, pool, asker))
			}
			oweOnePass(t, pool, a)
			return intake.DispatchAskClosed{Key: asker, Ask: "ask-q", Kind: "question", State: "answered", Actor: alice, Mark: seqMark(6)}
		}}
	rows["DispatchArtifact that approves the design a root waits on"] = row{rule: runsItsPass, reads: 1, kind: "DispatchArtifact", root: "LEGION-100",
		mirrored: true, engine: true, arrange: func(t *testing.T, pool *pgxpool.Pool, a *Admission) intake.Fact {
			t.Helper()
			// The wait begins at the tick's pass, which owes nothing, so the push below owes the one
			// pass the approval's own pass pays.
			awaitingRoot(t, pool, record.Awaiting{GateVersion: 4, Since: handBack})
			tick(t, pool, a, "the-design-wait-begins")
			if got := issue(t, pool, "LEGION-100"); !got.AwaitingPerson() || !record.Continues(got) || holdsSlot(t, pool, "LEGION-100") {
				t.Fatalf("LEGION-100 = phase %s, permit %+v, holding a row %t; want a permitted run waiting on its design with no row",
					got.Phase, got.RunPermit, holdsSlot(t, pool, "LEGION-100"))
			}
			oweOnePass(t, pool, a)
			return intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-root", Kind: intake.DispatchArtifactApproved, Version: 4,
				Mark: seqMark(11), Actor: alice}
		}}
	kinds := intakeFactKinds(t)
	covered := map[string]bool{}
	for name, tc := range rows {
		kind := cmp.Or(tc.kind, name)
		if !slices.Contains(kinds, kind) {
			t.Fatalf("%s is no fact kind of package intake's source, which names %v", kind, kinds)
		}
		covered[kind] = true
	}
	for _, kind := range kinds {
		if !covered[kind] {
			t.Errorf("the fact kind %s has no row here: say whether the pass rule runs its pass or owes one", kind)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(rows)) {
		tc := rows[name]
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			admission, reads := passCounted(t, 1)
			reads.Store = publishingStore()
			seedRewritten(t, pool)
			fact := tc.arrange(t, pool, admission)
			root := cmp.Or(tc.root, inventoryRoot)
			owed, paid := owedCounts(admission)
			reads.live = 0

			handlers := []intake.Handler{rewriteIssue{rewritten}, admission}
			if tc.engine {
				handlers = slices.Insert(handlers, 1, intake.Handler(admission.engine))
			}
			if tc.mirrored {
				handlers = slices.Insert(handlers, 0, intake.Handler(blockers.NewMirror(record.NewStore(), testProject)))
			}
			applyUnsettled(t, pool, "inventory", "the-row", fact, handlers...)

			afterOwed, afterPaid := owedCounts(admission)
			switch tc.rule {
			case runsItsPass:
				if !holdsSlot(t, pool, root) {
					t.Fatalf("%s left %s waiting with a slot free, want it admitted by the fact's own pass", name, root)
				}
				if reads.live != tc.reads {
					t.Fatalf("%s read the project's live records %d times, want %d: its own pass's reads", name, reads.live, tc.reads)
				}
				if afterOwed != 1 || afterPaid != 1 {
					t.Fatalf("%s left the owed count %d and the count paid %d, want 1 and 1: its pass pays the pass the push before it owed",
						name, afterOwed, afterPaid)
				}
				if tc.adds != "" {
					if ask := rankAsk(t, admission); !slices.Contains(ask.Starting, tc.adds) {
						t.Fatalf("%s's own pass asked %+v, want a read whose line names %s, the root it added", name, ask, tc.adds)
					}
				}
			case owesItsPass:
				if reads.live != 0 {
					t.Fatalf("%s read the project's live records %d times, want none: it owes its pass", name, reads.live)
				}
				if holdsSlot(t, pool, root) {
					t.Fatalf("%s admitted %s in its own transaction, want the owed pass to", name, root)
				}
				if afterOwed != 2 || afterPaid != 0 {
					t.Fatalf("%s left the owed count %d and the count paid %d, want 2 and 0: it owes one pass more", name, afterOwed, afterPaid)
				}
				_, _, last := admission.OwedPasses()
				applyOwedPass(t, pool, admission, last.Began)
				if !holdsSlot(t, pool, root) {
					t.Fatalf("the owed pass after %s left %s waiting, want it admitted", name, root)
				}
				if owed, paid := owedCounts(admission); owed != 2 || paid != 2 {
					t.Fatalf("the owed pass after %s left the owed count %d and the count paid %d, want both 2", name, owed, paid)
				}
			case judgesTheBlock, sweepsTheEntries:
				if holdsSlot(t, pool, root) {
					t.Fatalf("%s admitted %s, want it to promote nothing", name, root)
				}
				if reads.live == 0 {
					t.Fatalf("%s read none of the project's live records, want its own read", name)
				}
				if afterOwed != owed || afterPaid != paid {
					t.Fatalf("%s moved the owed count from %d to %d and the count paid from %d to %d, want neither moved: it owes and pays nothing",
						name, owed, afterOwed, paid, afterPaid)
				}
			}
		})
	}
}

// Every branch admission takes for a Dispatch issue fact whose observation changes no parent, and
// that ends no recorded run's wait (passForEndedWait), owes its pass and reads nothing of the
// project: a recorded issue's newer event, an unrecorded issue out of todo, an unrecorded todo
// issue without the label (with a slot free and with none), a replay of a key the boot's listing
// holds, a new labelled root, and a labelled root in triage whose label a person set or a session
// set. Each arrives through the daemon's handler order (the mirror, which writes its row, and the
// workflow), with a root waiting in the line, and the owed pass then admits that root where a slot
// is free, on a delivery-rank decision read for the line the event left (an event that observes an
// issue the decision read, or adds a root to the line, leaves no decision read before it current).
// The fact holds an unlabelled todo wake for the paying pass; only the triage wake of a labelled
// root in triage a session labelled is publishable before that pass.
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
			seedCurrentRank(t, pool)

			if applied := settleOwedPasses(t, pool, admission); applied != 1 {
				t.Fatalf("%d owed passes settled the event, want one", applied)
			}
			if got := holdsSlot(t, pool, inventoryRoot); got == tc.full {
				t.Fatalf("after the owed pass %s holds a slot = %t, want %t", inventoryRoot, got, !tc.full)
			}
		})
	}
}

// A catch-up hold's release owes the pass that decides the root it held, by itself: the owed
// count rises at the release, with no fact after it, and the timer is told, so the owed pass
// admits the root the hold kept out of a free slot.
func TestACatchUpReleaseOwesItsPassWhenItCommits(t *testing.T) {
	t.Parallel()
	const held = "LEGION-HELD"
	pool := migratedPool(t)
	admission := quiet(t, 1)
	timer := timed(admission)
	seedWaiting(t, pool, held, "A")
	seedCurrentRank(t, pool)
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

// A fact that owes its pass owes its block judgement with it: with the state events on, a link
// that holds the waiting root back moves the admission block, and the event that adds it reads
// nothing of the project and writes no block. The owed pass judges the block and writes the one
// the state serves after it.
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

// A pass the project's pause stops judges the admission block where it pays an owe of a fact that
// wrote a record admission reads, and nowhere else, as that fact judged the block itself before
// its pass was owed. A catch-up release the pause held back makes a fact whose pass the rule owes
// owe it (oweWritten, catchUpPassOwed), so such a fact that wrote nothing owes the pass too, and
// the pass that pays it reads nothing of the project for the block and writes none: nothing moved
// the block. A link that holds a waiting root back, written while the project is paused, owes the
// pass, and the pass that pays it judges the block and writes the one the state serves: the owed
// pass, or the own pass of a fact the pass rule lists, which wrote nothing and pays the owe as it
// begins, so no owed pass follows to judge it. Where the project runs, the owed pass judges the
// block as every pass that runs does. Each case ends with a later fact that wrote nothing, whose
// pass, owed or none, judges nothing again: the block was judged once.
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
			seedCurrentRank(t, pool)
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

// The owed pass is one admission pass with the block judged: a root that arrived waits for it,
// with a delivery-rank decision read for the line it joined, the owed pass admits the root, writes
// the block once, logs its pass line once it commits and tells the timer, and a second owed pass
// with nothing owed runs no pass at all.
func TestTheOwedPassPromotesAndJudgesTheBlockOnce(t *testing.T) {
	t.Parallel()
	const root = "LEGION-101"
	pool := migratedPool(t)
	admission, reads := passCounted(t, 1)
	reads.Store = publishingStore()
	var logged bytes.Buffer
	admission.log = slog.New(slog.NewJSONHandler(&logged, nil))
	timer := timed(admission)
	applySweep(t, pool, admission, "sweep")
	before := len(admissionEvents(t, pool))

	applyUnsettled(t, pool, "dispatch", "arrive", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.created",
		Status: "todo", Title: root, Rank: "A", HandedOver: handed}, engineStub{}, admission)
	if holdsSlot(t, pool, root) || len(admissionEvents(t, pool)) != before {
		t.Fatalf("the arriving root's own fact admitted it or wrote the block, want both owed")
	}
	seedCurrentRank(t, pool)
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

// readBesideTheFacts marks the context of a read of the project that runs outside any fact, on a
// goroutine of its own beside them, as the state route's and the entry sweep's gate's do.
type readBesideTheFacts struct{}

// factLiveReads counts the reads of the project's live records admission makes through its store
// in the facts it applies, and holds each of them for factReadHold before it reads, as a read of a
// large project takes its time, so the reads beside the facts land while a fact stands between
// its count of a read and its next statement. A read whose context is marked as one beside the
// facts (readBesideTheFacts) it neither counts nor holds. Every other read and write is the real
// store's.
type factLiveReads struct {
	record.Store
	live atomic.Int64
}

// factReadHold is how long factLiveReads holds a fact's read of the project's live records. It is
// a sleep rather than a signal to the goroutine beside the facts: a signal would order the fact's
// count before the read beside it, and the race detector would see no race between the two.
const factReadHold = 20 * time.Millisecond

func (s *factLiveReads) LiveIssues(ctx context.Context, tx pgx.Tx, project string) ([]record.Issue, error) {
	if ctx.Value(readBesideTheFacts{}) == nil {
		s.live.Add(1)
		time.Sleep(factReadHold)
	}
	return s.Store.LiveIssues(ctx, tx, project)
}

// A pass line's reads are the reads of the project's live records its own fact made, whatever
// reads the project beside the facts: the state route reads the architect-stalled arms
// (ArchitectStallArms) and the entry sweep's gate asks whether the sweep owes work
// (OwesEntryWork), each in a read-only transaction of its own on a goroutine of its own, outside
// any fact and while one runs. Here a goroutine asks both over and over while controller ticks,
// each of which runs its pass and holds each of its reads a moment (factLiveReads), are applied
// one after another, and each tick's line names exactly the reads the store saw in that tick's own
// transaction. A read outside a fact that counted itself among the fact's reads would write
// admission's record of the fact while Apply writes it, which the race detector reports, and would
// add to the line of whatever fact ran beside it.
func TestAPassLineCountsItsOwnFactsReadsWhileTheStateAndTheSweepsGateRead(t *testing.T) {
	t.Parallel()
	const root, ticks = "LEGION-100", 20
	pool := migratedPool(t)
	var logged bytes.Buffer
	admission := newAdmission(t, 1, slog.New(slog.NewJSONHandler(&logged, nil)))
	reads := &factLiveReads{Store: admission.store}
	admission.store = reads
	seedSlotted(t, pool, root, "A")

	beside := context.WithValue(context.Background(), readBesideTheFacts{}, true)
	done := make(chan struct{})
	var asked atomic.Int64
	var readers sync.WaitGroup
	readers.Go(func() {
		for {
			select {
			case <-done:
				return
			default:
			}
			if err := pgx.BeginTxFunc(beside, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
				if _, err := admission.ArchitectStallArms(beside, tx); err != nil {
					return fmt.Errorf("read the architect-stalled arms: %w", err)
				}
				if _, err := admission.OwesEntryWork(beside, tx); err != nil {
					return fmt.Errorf("ask the entry sweep's gate: %w", err)
				}
				return nil
			}); err != nil {
				t.Errorf("read the project beside the facts: %v", err)
				return
			}
			asked.Add(1)
		}
	})
	// stop runs on the test goroutine only (the defer and the call after the ticks), and not
	// through sync.OnceFunc: Returns' t.FailNow inside a OnceFunc would panic the binary.
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		close(done)
		testwait.Returns(t, "the reader beside the facts to end", readers.Wait)
	}
	defer stop()

	own := make([]int64, ticks)
	for i := range ticks {
		reads.live.Store(0)
		applyUnsettled(t, pool, "controller", fmt.Sprintf("tick-%d", i), intake.ControllerTick{}, admission)
		own[i] = reads.live.Load()
	}
	stop()

	if asked.Load() == 0 {
		t.Fatal("the goroutine beside the facts read the project not once, want it reading while the ticks ran")
	}
	lines := loggedAs(t, &logged, "admission: pass")
	if len(lines) != ticks {
		t.Fatalf("the ticks wrote %d pass lines, want %d, one each: %v", len(lines), ticks, lines)
	}
	for i, line := range lines {
		if own[i] == 0 {
			t.Fatalf("tick %d read none of the project's live records, want its pass's read", i)
		}
		if line["fact"] != "intake.ControllerTick" || line["reads"] != float64(own[i]) {
			t.Errorf("the pass line of tick %d = %v, want the tick's and %d reads, its own fact's: a read outside any fact counts in none",
				i, line, own[i])
		}
	}
}

// Every listed fact's own pass pays the owed count it read when it began: a controller tick and a
// rank read, each after an event that owed a pass, leave nothing owed, and the timer hears of each
// pass, named, with the count it paid, so no owed pass follows.
func TestAListedFactsPassPaysTheOwedCountItRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		fact func(t *testing.T, pool *pgxpool.Pool, a *Admission) intake.Fact
	}{
		{name: "intake.ControllerTick", fact: func(*testing.T, *pgxpool.Pool, *Admission) intake.Fact { return intake.ControllerTick{} }},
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

// A rank read's pass reads the project once where nothing a judgement reads was written between
// the read's own judgement of the line and the pass: the pass takes its first read from the
// judgement the answer was checked against (standingLast). Here the cap is full, so the pass writes
// nothing, and its end judges the same read too.
func TestARankReadsPassReadsTheProjectOnce(t *testing.T) {
	t.Parallel()
	const holder, root = "LEGION-100", "LEGION-101"
	pool := migratedPool(t)
	admission, reads := passCounted(t, 1)
	seedSlotted(t, pool, holder, "0")
	seedWaiting(t, pool, root, "A")
	rankBoot(t, pool, admission)
	ask := rankAsk(t, admission)
	answer := buildTestRank(t, pool, admission, ask, record.PriorityFirst)
	reads.live = 0

	applyUnsettled(t, pool, "rank", "the-answer", intake.RankDecisionRead{Ask: ask, Answer: &answer}, admission)

	if taken, _ := admission.RankDecision(); taken != ask.ID {
		t.Fatalf("the answer to ask %d was not taken: %+v", ask.ID, readTestRank(t, pool, admission).Unread)
	}
	if reads.live != 1 {
		t.Fatalf("the rank read's pass read the project's live records %d times, want once", reads.live)
	}
	assertSlots(t, pool, []record.Slot{{Issue: holder, Index: 0, AdmittedAt: fixedNow}})
}

// A Dispatch issue fact whose observation sets, changes or removes the issue's parent, or that
// carries a re-read of a root's Dispatch chain, runs its pass in its own transaction, as the pass
// rule keeps it for a change of the parent (applyFact's reparents): the same pass adopts a queued
// root into a live tree, and a later event can move the parent back before an owed pass would run.
// Each pays the pass an event before it owed. Where the event observes a recorded root, the root
// waiting in the line takes the free slot at the fact's own commit, on a delivery-rank decision
// Dispatch read once it held the recorded root at the event's sequence, so the event leaves that
// decision current. An event that records a root it held no record of adds that root to the line,
// which no decision read before the event covers: its own pass starts no new run on that decision
// and asks for a read whose line names the new root, and the waiting root starts in the
// transaction of the answer to that ask, the rank read's own pass, ahead of the new root ranked
// below it.
func TestADispatchIssueFactThatSetsOrChangesAParentRunsItsOwnPass(t *testing.T) {
	t.Parallel()
	const moved = "LEGION-MOVED"
	for _, tc := range []struct {
		name     string
		recorded *record.Issue
		fact     intake.DispatchIssue
		// addsRoot says the event records moved as a new root in the line that the decision does not
		// rank: the event's own pass starts the waiting root, which the decision ranks ahead of moved
		// (newRunsOf), and asks for a read whose line names moved.
		addsRoot bool
		// root is the root waiting in the line, LEGION-ROOT where the case names none. A case
		// with the state events on names an issue key, which every issue a state event names is.
		root string
	}{
		{name: "a recorded root whose parent changes", recorded: new(queuedRoot(moved, "LEGION-P1", "Z", 1)),
			fact: intake.DispatchIssue{Key: moved, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: moved,
				Parent: "LEGION-P2", Rank: "Z", HandedOver: handed}},
		{name: "a recorded root whose parent is removed", recorded: new(queuedRoot(moved, "LEGION-P1", "Z", 1)),
			fact: intake.DispatchIssue{Key: moved, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: moved,
				Rank: "Z", HandedOver: handed}},
		{name: "an unrecorded root recorded with a parent", addsRoot: true, root: "LEGION-201",
			fact: intake.DispatchIssue{Key: moved, ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.created", Status: "todo", Title: moved,
				Parent: "LEGION-P1", Rank: "Z", HandedOver: handed}},
		{name: "an event with a re-read of a root's chain", recorded: new(queuedRoot(moved, "", "Z", 1)),
			fact: intake.DispatchIssue{Key: moved, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: "renamed",
				Rank: "Z", HandedOver: handed, Reread: map[string][]string{"LEGION-ELSEWHERE": {"LEGION-P9"}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := cmp.Or(tc.root, "LEGION-ROOT")
			pool := migratedPool(t)
			admission, reads := passCounted(t, 1)
			if tc.addsRoot {
				reads.Store = publishingStore()
			}
			seedRewritten(t, pool)
			oweOnePass(t, pool, admission)
			if tc.recorded != nil {
				putIssue(t, pool, *tc.recorded)
			}
			seedWaiting(t, pool, root, "A")
			if tc.recorded != nil {
				seedCurrentRankSeeing(t, pool, map[string]int64{moved: tc.fact.Seq})
			} else {
				seedCurrentRank(t, pool)
			}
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
			if tc.addsRoot {
				if ask := rankAsk(t, admission); !slices.Contains(ask.Starting, moved) {
					t.Fatalf("the event's own pass asked %+v, want a read whose line names %s, the root it added", ask, moved)
				}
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
			// Dispatch read the delivery rank once it held the holder at the event's sequence, so
			// the event leaves the decision current, and a pass the event runs admits the waiting root.
			seedCurrentRankSeeing(t, pool, map[string]int64{moved: tc.seq})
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

// A queued root a person moves under a live tree joins that tree in the event that moved it, and
// the move back a moment later, well within one rest, leaves it a member of the tree it joined, as
// the per-fact pass decided before passes were owed: the adoption is the move's own transaction's
// (recordObservation, adoptQueuedRoots), never a later pass's over the record the move back left.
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

// A newer Dispatch event that changes a queued root's parent joins that root to the live tree its
// new parent runs in at the event's own commit, also where the workflow records the observation and
// consumes the event before its sequence fence: the event of a next change's own todo write, marked
// with the write's UUID (workflow's ownNextChangeWrite), and a daemon-authored todo of a hand-over
// whose fence names another tree than the root's own (rejectStaleHandover). Each writes the observed
// parent and sequence with the record's status kept (keepStatus), so admission, which runs after the
// workflow, finds the record level with the observation. The event still runs its pass in its own
// transaction, through the daemon's handler order: the pass reads the project, adopts the root and
// pays the pass an ordinary fact before it owed, and a person's move back before any owed pass
// leaves the root in the tree it joined. An event that leaves the parent as it was owes its pass,
// and one the record has already applied changes nothing.
func TestAParentChangeTheWorkflowConsumesBeforeItsSequenceFenceRunsItsOwnPass(t *testing.T) {
	t.Parallel()
	const tree, root, writeID = "LEGION-168", "LEGION-214", "5b0e6c1d-2a4f-4e8b-9c3d-7f1a2b3c4d5e"
	for _, path := range []struct {
		name    string
		arrange func(t *testing.T, pool *pgxpool.Pool)
		event   func(seq int64, parent string) intake.DispatchIssue
		// consumed says whether the workflow took the newer event at seq on this path before its
		// sequence fence: the identity matched there, or the fence deleted.
		consumed func(t *testing.T, pool *pgxpool.Pool, seq int64) bool
	}{
		{name: "the marked event of a next change's own todo write",
			// The identity of the write, kept by the outbox before it sent it and not yet matched,
			// read at the sequence the record holds.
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
				// The fence names a tree whose root, LEGION-CLOSED, closed at generation 1 and whose
				// linger has ended, as the linger's expiry writes a fence (workflow's lingerExpired);
				// root stands in a tree of its own, not that one, so the fence is stale.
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

// The owed pass that releases a slot wakes the controller for it where nothing in the line took
// it, as the pass of the fact that ended the slot's work did: the fact owes the release, and the
// owed pass gives the slot back and queues the one slot-free notice on the issue that held it.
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

// An unlabelled todo event durably holds its controller wake for the next pass. The event reads
// nothing of the project. After its own releases, the paying pass makes that row due at the first
// event's original due time where a slot is free, and consumes it otherwise. A later pass that
// frees a slot cannot revive a consumed wake.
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

// Roots that arrive within one rest are decided together by the one pass the rest owes, in the
// line's order, as one pass over both decides: with one slot free and a delivery-rank decision
// read for the line both joined, the root ranked higher, which arrived second, takes it, and the
// first to arrive waits.
func TestRootsArrivingWithinOneRestAreAdmittedInLineOrder(t *testing.T) {
	t.Parallel()
	const first, second = "LEGION-FIRST", "LEGION-SECOND"
	pool := migratedPool(t)
	admission := quiet(t, 1)

	applyUnsettled(t, pool, "dispatch", "first", intake.DispatchIssue{Key: first, ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.created",
		Status: "todo", Title: first, Rank: "B", HandedOver: handed}, engineStub{}, admission)
	applyUnsettled(t, pool, "dispatch", "second", intake.DispatchIssue{Key: second, ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.created",
		Status: "todo", Title: second, Rank: "A", HandedOver: handed}, engineStub{}, admission)
	seedCurrentRank(t, pool)
	if applied := settleOwedPasses(t, pool, admission); applied != 1 {
		t.Fatalf("%d owed passes settled the two arrivals, want one", applied)
	}

	assertSlots(t, pool, []record.Slot{{Issue: second, Index: 0, AdmittedAt: fixedNow}})
	assertWaiting(t, pool, []string{first})
}

// A pass owed when the daemon stops is not lost: the in-memory count goes with the stop, and the
// boot's own passes, over the same records, run what it owed. The boot listing's reconcile and
// the boot's fact promote nothing while the boot has marked the rank unread, and the rank read
// they ask for admits the root that arrived before the stop.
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
