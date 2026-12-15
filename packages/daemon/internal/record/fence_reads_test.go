package record

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"maps"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/sqlcheck"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// readCall calls one function of the daemon in tx, under ctx, and answers its error.
type readCall func(ctx context.Context, tx pgx.Tx) error

// fencedByName are the reads of tree state across the project that the trace cannot see, with the
// reason: each must answer ErrNeedsExclusive under a tree scope.
var fencedByName = map[string]string{
	"record Postgres.TreeTold": "reads design_news_told_in, a SQL function whose body reads every confirmed delivery's " +
		"carried news in the database (design_news_standing) to answer for one tree; a parse tree does not show a function's body",
}

// listedFencedReads are the functions the plan names as reads of tree state across the project:
// under Exclusive() the trace must see each send one, or the check cannot see the reads it holds.
var listedFencedReads = []string{
	"record Postgres.ControllerNoticePending",
	"record Postgres.Issues", "record Postgres.LiveIssues", "record Postgres.QueuedRootsUnder",
	"record Postgres.SlottedIssues", "record Postgres.OpenPullRequestsOnBase", "record Postgres.Slots",
	"record HeldTodoWake", "record Postgres.OpenPullRequests", "record Postgres.HolderClaims",
	"record Postgres.AllPhases", "record Postgres.GatedIssues", "record Postgres.UnfinishedLanes",
	"record Postgres.PendingStatusWrites", "record Postgres.Assignments",
}

// argumentCalls calls each function that is no exported method, or that refuses a zero argument
// before it reads, by its package and name: methodCalls calls every other with zero arguments.
func argumentCalls(records *Postgres) map[string]readCall {
	return map[string]readCall{
		"record HeldTodoWake": func(ctx context.Context, tx pgx.Tx) error { _, _, err := HeldTodoWake(ctx, tx, "TEST"); return err },
		"record ReadLineFacts": func(ctx context.Context, tx pgx.Tx) error {
			_, err := ReadLineFacts(ctx, tx, records, "TEST", nil, nil)
			return err
		},
		"record ReadLineFactsUnder": func(ctx context.Context, tx pgx.Tx) error {
			_, err := ReadLineFactsUnder(ctx, tx, records, "TEST", nil, nil, SlotRule{})
			return err
		},
		"record Postgres.OpenPullRequestsOnBase": func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.OpenPullRequestsOnBase(ctx, tx, "acme/widgets", "main")
			return err
		},
		"record RenameCandidates": func(ctx context.Context, tx pgx.Tx) error {
			_, err := RenameCandidates(ctx, tx, "TEST", "acme/widgets", nil)
			return err
		},
		"record ResetGatesAfterEarlierRelease": func(ctx context.Context, tx pgx.Tx) error {
			_, err := ResetGatesAfterEarlierRelease(ctx, tx, records, "TEST", nil, time.Now())
			return err
		},
		"record RunsAStep": func(ctx context.Context, tx pgx.Tx) error { _, err := RunsAStep(ctx, tx, "agent"); return err },
		"record Postgres.countIntakeGiveUp": func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.countIntakeGiveUp(ctx, tx, "TEST", NoticeGiveUp{ID: 1, Consumer: "legion-go-TEST-dispatch"}, time.Now())
			return err
		},
		"record Postgres.PauseHeldRows": func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.PauseHeldRows(ctx, tx, "TEST", time.Now())
			return err
		},
		"record Postgres.MarkPauseHeldRows": func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.MarkPauseHeldRows(ctx, tx, "TEST", 0, time.Now())
			return err
		},
		"record Postgres.StartsWaitingForPodSince": func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.StartsWaitingForPodSince(ctx, tx, "TEST")
			return err
		},
		"store PauseLetOutsTx": func(ctx context.Context, tx pgx.Tx) error {
			_, err := store.PauseLetOutsTx(ctx, tx, "TEST", 1, "implementer", time.Now())
			return err
		},
		"store OpenPauseStopsTx": func(ctx context.Context, tx pgx.Tx) error {
			_, err := store.OpenPauseStopsTx(ctx, tx, 1)
			return err
		},
	}
}

// methodCalls is a call of each exported method of receiver whose first parameter is a context,
// by name ("<pkg> <Type>.<Method>"): with the call's transaction where a parameter is a pgx.Tx and
// the zero value of every other parameter. Its error is the method's last result where that is an
// error, and nil otherwise.
func methodCalls(pkg string, receiver any) map[string]readCall {
	value := reflect.ValueOf(receiver)
	calls := map[string]readCall{}
	contextType, txType, errorType := reflect.TypeFor[context.Context](), reflect.TypeFor[pgx.Tx](), reflect.TypeFor[error]()
	for i := range value.NumMethod() {
		method, kind := value.Method(i), value.Type().Method(i)
		if method.Type().NumIn() == 0 || method.Type().In(0) != contextType {
			continue
		}
		calls[pkg+" "+value.Type().Elem().Name()+"."+kind.Name] = func(ctx context.Context, tx pgx.Tx) error {
			args := []reflect.Value{reflect.ValueOf(ctx)}
			for i := 1; i < method.Type().NumIn(); i++ {
				if in := method.Type().In(i); in == txType {
					args = append(args, reflect.ValueOf(tx))
				} else {
					args = append(args, reflect.Zero(in))
				}
			}
			call := method.Call
			if method.Type().IsVariadic() {
				call = method.CallSlice
			}
			results := call(args)
			if len(results) == 0 || !method.Type().Out(len(results)-1).Implements(errorType) {
				return nil
			}
			err, _ := results[len(results)-1].Interface().(error)
			return err
		}
	}
	return calls
}

// Every function of the daemon that reads tree state across the project in the transaction a scope
// governs refuses to under a tree scope: a fact that holds some trees' keys must not decide on
// state of trees it does not hold, so such a read answers treelock.ErrNeedsExclusive before it is
// sent, and the runner runs the fact again exclusive. The test calls every exported method of
// record's Postgres, store's Store and store's PodRecords that takes a context, and the functions
// argumentCalls names, on a store whose statements a sqlcheck.Tracer classes. Each runs three
// times, each in a transaction of the test's own that stands for the runner's: under Exclusive(),
// where the trace shows whether it reads tree state across the project in that transaction; under
// ForTrees("A"), where it must send no such read where treelock.ProjectRead refuses and, where it
// sent one under Exclusive(), answer ErrNeedsExclusive; and with nothing taken, where it must not
// answer ErrNeedsExclusive. A read in a transaction the function opens for itself takes no scope,
// so the fence does not govern it (sqlcheck.Read.Taken). The reads fencedByName names, which
// the trace cannot see, answer ErrNeedsExclusive under ForTrees("A"). The control is that the
// trace sees each read the plan names (listedFencedReads) read tree state across the project
// under Exclusive().
func TestEveryProjectReadOfTreeStateRefusesUnderATreeScope(t *testing.T) {
	t.Parallel()
	trace := &sqlcheck.Tracer{All: true}
	st, err := store.OpenTraced(context.Background(), testpg.Clone(t, "legion_record_test"), trace)
	if err != nil {
		t.Fatalf("open the traced store: %v", err)
	}
	t.Cleanup(st.Close)
	testpg.ForProject(st.Pool())
	pods, err := st.PodRecordsOf(testpg.Project)
	if err != nil {
		t.Fatal(err)
	}
	records := NewStore()
	calls := argumentCalls(records)
	for _, receiver := range []struct {
		pkg   string
		value any
	}{{"record", records}, {"store", st}, {"store", pods}} {
		for name, call := range methodCalls(receiver.pkg, receiver.value) {
			if _, ok := calls[name]; !ok {
				calls[name] = call
			}
		}
	}
	if len(calls) < 400 {
		t.Fatalf("the test found %d functions to call, fewer than the 400 record's Postgres and store's Store hold: it cannot see the reads", len(calls))
	}

	trees, exclusive := treelock.ForTrees("A"), treelock.Exclusive()
	reading := map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(calls)) {
		call := calls[name]
		mark := trace.Mark()
		err := readUnder(st, &exclusive, call)
		if errors.Is(err, treelock.ErrNeedsExclusive) {
			t.Errorf("%s under Exclusive(): %v, want no refusal", name, err)
		}
		for _, read := range trace.Since(mark) {
			if !read.Taken {
				continue
			}
			if read.Err != nil {
				t.Errorf("%s under Exclusive() sent a statement the trace cannot class: %s", name, read)
				continue
			}
			reading[name] = true
		}
		mark = trace.Mark()
		err = readUnder(st, &trees, call)
		for _, read := range trace.Since(mark) {
			if read.Refused {
				t.Errorf("%s under ForTrees(A) sent a read of tree state across the project, or one the trace cannot class: %s. "+
					"Its first statement must be `if err := treelock.ProjectRead(ctx); err != nil { return …, err }`", name, read)
			}
		}
		if _, byName := fencedByName[name]; (reading[name] || byName) && !errors.Is(err, treelock.ErrNeedsExclusive) {
			t.Errorf("%s reads tree state across the project, and under ForTrees(A) answers %v, want %v", name, err, treelock.ErrNeedsExclusive)
		}
		if err := readUnder(st, nil, call); errors.Is(err, treelock.ErrNeedsExclusive) {
			t.Errorf("%s with nothing taken: %v, want no refusal", name, err)
		}
	}
	for _, name := range listedFencedReads {
		if !reading[name] {
			t.Errorf("the trace saw %s read no tree state across the project under Exclusive(), and the plan names it as such a read: the check cannot see it", name)
		}
	}
	for name := range fencedByName {
		if _, ok := calls[name]; !ok {
			t.Errorf("%s is fenced by name, and the test has no call of it", name)
		}
	}
	t.Logf("called %d functions; %d of them read tree state across the project", len(calls), len(reading))
}

// readUnder calls read in a transaction of st after taking scope where it is set. The transaction
// stands for the runner's, as writeUnder's does: the runner would answer ErrNeedsExclusive by running
// the read again exclusive, and the test reads the refusal itself. A call that panics answers its
// panic as an error, and one that runs past readBound answers its context's.
func readUnder(st *store.Store, scope *treelock.Scope, read readCall) (err error) {
	ctx, cancel := context.WithTimeout(context.Background(), readBound)
	defer cancel()
	tx, err := st.Pool().BeginTx(pg.InClass(ctx, pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	scoped := treelock.WithHeld(ctx, testpg.Project, pgx.ReadCommitted)
	defer treelock.HeldOf(scoped).End()
	treelock.HeldOf(scoped).MarkRunner()
	if scope != nil {
		if err := treelock.Take(scoped, tx, *scope); err != nil {
			return fmt.Errorf("take: %w", err)
		}
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("panicked: %v", recovered)
		}
	}()
	return read(scoped, tx)
}

// readBound is how long one call of readUnder may run. Eight store methods (AdmitClaim and the tree
// lifecycle's among them) take the barrier exclusive in a transaction of their own, which waits for
// the test's transaction until the bound ends; every other call takes milliseconds.
const readBound = 3 * time.Second

// projectReadAllowed is each function of the daemon's source that may call
// treelock.AllowProjectRead, by its package and name (functionName), with the reason: a read under
// that context passes the read fence, so the trace does not see it. The repository-cache refresh
// publishes what it reads under a generation fence (the repository caches' generation): a record
// committed meanwhile is either in its read or added after it. It reads through the fenced
// Store.LiveIssues, exclusive until C5, whose writes take tree keys; it then reads under
// AllowProjectRead.
var projectReadAllowed = map[string]string{
	"internal/daemon (*workflowRuntime).refreshCacheRepositories": "generation-fenced publication, under AllowProjectRead (M7)",
}

// Every production call of treelock.AllowProjectRead is in a function projectReadAllowed names: the
// read fence passes a read under that context, and the trace with it, so a call elsewhere would let
// a read of tree state across the project through unseen. The control is that the same scan finds
// treelock.ProjectRead called in at least 50 functions, so it sees treelock's calls.
func TestOnlyTheCacheRefreshAllowsAProjectRead(t *testing.T) {
	t.Parallel()
	callers := map[string][]string{}
	files := 0
	for _, dir := range []string{"cmd", "internal"} {
		files += eachDeclaration(t, filepath.Join("..", ".."), dir, func(file, function string, decl ast.Decl) {
			ast.Inspect(decl, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				if selector, ok := call.Fun.(*ast.SelectorExpr); ok {
					if pkg, ok := selector.X.(*ast.Ident); ok && pkg.Name == "treelock" {
						callers[selector.Sel.Name] = append(callers[selector.Sel.Name], path.Dir(file)+" "+function)
					}
				}
				return true
			})
		})
	}
	if files < 100 {
		t.Fatalf("read %d non-test Go files of the daemon's source, want the whole of it", files)
	}
	if guards := len(slices.Compact(slices.Sorted(slices.Values(callers["ProjectRead"])))); guards < 50 {
		t.Fatalf("the scan finds treelock.ProjectRead called in %d functions, fewer than 50: it cannot see treelock's calls", guards)
	}
	for _, name := range callers["AllowProjectRead"] {
		if _, ok := projectReadAllowed[name]; !ok {
			t.Errorf("%s calls treelock.AllowProjectRead, and projectReadAllowed does not name it", name)
		}
	}
}
