package pg

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/envoy/poolguard"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// leaderDatabase is a database of its own with the table the leader migration creates, read from
// the embedded migration itself, and statement_probe (id int).
func leaderDatabase(t *testing.T, prefix string) string {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	var leader []string
	for _, migration := range all {
		if strings.HasSuffix(migration.Name, "_leader.up.sql") || strings.HasSuffix(migration.Name, "_leader") {
			leader = append(leader, migration.SQL)
		}
	}
	if len(leader) != 1 {
		t.Fatalf("UNKNOWN: %d embedded migrations create leader, want 1", len(leader))
	}
	ctx := context.Background()
	dsn := testdb.Database(t, prefix)
	raw, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	for _, sql := range []string{leader[0], "create table statement_probe (id int)"} {
		if _, err := raw.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	return dsn
}

// gatedPool is a pool on dsn gated on project, whose connections report to the tracer it returns,
// and whose deposals count in the counter it returns.
func gatedPool(t *testing.T, dsn, project string) (*Pool, *sentTracer, *atomic.Int32) {
	t.Helper()
	sent := &sentTracer{}
	var deposed atomic.Int32
	pool, err := Open(context.Background(), dsn, WithTracer(sent),
		WithGate(Gate{Project: project, Deposed: func(*DeposedError) { deposed.Add(1) }}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool, sent, &deposed
}

// observerOf is a pgx pool on dsn, outside every gate and class: the test's own reads of the
// database. dsn holds pool keys (testdb.Database), which a pool reads and a plain connection would
// send the server as settings.
func observerOf(t *testing.T, dsn string) *pgxpool.Pool {
	t.Helper()
	observer, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(observer.Close)
	return observer
}

// rowsOf is the number of statement_probe rows of id on dsn, read on a connection of its own.
func rowsOf(t *testing.T, dsn string, id int) int {
	t.Helper()
	observer, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer observer.Close()
	var n int
	if err := observer.QueryRow(context.Background(), "select count(*) from statement_probe where id = $1", id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func insertProbeRow(id int) func(ctx context.Context, tx Tx) error {
	return func(ctx context.Context, tx Tx) error {
		_, err := tx.Exec(ctx, Write("insert into statement_probe values ($1)", id))
		return err
	}
}

func TestAWriteOfAnOlderEpochCommitsNothing(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(context.Background())
	dsn := leaderDatabase(t, "legion_pg_epoch_older")
	a, aSent, aDeposed := gatedPool(t, dsn, "LEGION")
	b, _, _ := gatedPool(t, dsn, "LEGION")
	if epoch, err := a.TakeEpoch(ctx); err != nil || epoch.Epoch != 1 {
		t.Fatalf("A's take = %+v, %v; want epoch 1", epoch, err)
	}
	if err := a.Write(ctx, insertProbeRow(1)); err != nil {
		t.Fatalf("A's write before B's take: %v", err)
	}
	if epoch, err := b.TakeEpoch(ctx); err != nil || epoch.Epoch != 2 || epoch.Previous != 1 {
		t.Fatalf("B's take = %+v, %v; want epoch 2 after 1", epoch, err)
	}
	err := a.Write(ctx, insertProbeRow(2))
	var deposed *DeposedError
	if !errors.Is(err, ErrDeposed) || !errors.As(err, &deposed) || deposed.Epoch != 1 || deposed.StoredEpoch != 2 {
		t.Fatalf("A's write after B's take = %v, want ErrDeposed of epoch 1 against stored epoch 2", err)
	}
	if n := rowsOf(t, dsn, 2); n != 0 {
		t.Fatalf("the deposed write committed %d rows, want 0", n)
	}
	if n := rowsOf(t, dsn, 1); n != 1 {
		t.Fatalf("A's write before the take holds %d rows, want 1", n)
	}
	before := len(aSent.with(""))
	for range 2 {
		if err := a.Write(ctx, insertProbeRow(3)); !errors.Is(err, ErrDeposed) {
			t.Fatalf("A's later write = %v, want ErrDeposed", err)
		}
	}
	if got := aSent.with(""); len(got) != before {
		t.Fatalf("A's later writes sent %q, want nothing", got[before:])
	}
	if n := aDeposed.Load(); n != 1 {
		t.Fatalf("A's Deposed ran %d times, want once", n)
	}
	if err := b.Write(ctx, insertProbeRow(4)); err != nil {
		t.Fatalf("B's write: %v", err)
	}
}

func TestADeclaredWriteErrorDoesNotHideADeposedEpoch(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(context.Background())
	dsn := leaderDatabase(t, "legion_pg_epoch_first_error")
	a, _, deposed := gatedPool(t, dsn, "LEGION")
	b, _, _ := gatedPool(t, dsn, "LEGION")
	if _, err := a.TakeEpoch(ctx); err != nil {
		t.Fatal(err)
	}

	declared := WithFirst(ctx, Write("insert into statement_probe values (7)"),
		Write("insert into statement_probe values ($1::int / $2::int)", 1, 0))
	body := func(context.Context, Tx) error {
		t.Error("the body ran after the declared write failed")
		return nil
	}
	if err := a.Write(declared, body); err == nil || !strings.Contains(err.Error(), "22012") {
		t.Fatalf("current epoch with a failing declared write = %v, want division by zero", err)
	}
	if n := deposed.Load(); n != 0 {
		t.Fatalf("the current pool was deposed %d times, want none", n)
	}
	if _, err := b.TakeEpoch(ctx); err != nil {
		t.Fatal(err)
	}
	err := a.Write(declared, body)
	var stale *DeposedError
	if !errors.As(err, &stale) || stale.Epoch != 1 || stale.StoredEpoch != 2 {
		t.Fatalf("older epoch with the same failing write = %v, want ErrDeposed (1 against 2)", err)
	}
	if n := deposed.Load(); n != 1 {
		t.Fatalf("the older pool was deposed %d times, want once", n)
	}
	if n := rowsOf(t, dsn, 7); n != 0 {
		t.Fatalf("a declared write committed %d rows, want none", n)
	}
}

// The take waits for each open write of the older epoch, and a write that asks for the gate's
// shared lock after the take asked waits behind it and then reads the take's epoch: it is deposed
// and commits nothing. That second write is an old opener's, whose options name no level, on a
// database whose default isolation is repeatable read, so it reads the take's epoch only because
// its opening batch takes the lock before it reads the epoch, at read committed.
func TestTheEpochTakeWaitsForEachOpenWriteOfTheOlderEpoch(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(context.Background())
	dsn := leaderDatabase(t, "legion_pg_epoch_wait")
	observer := observerOf(t, dsn)
	var database string
	if err := observer.QueryRow(ctx, "select current_database()").Scan(&database); err != nil {
		t.Fatal(err)
	}
	if _, err := observer.Exec(ctx, `alter database "`+database+`" set default_transaction_isolation = 'repeatable read'`); err != nil {
		t.Fatal(err)
	}
	a, _, aDeposed := gatedPool(t, dsn, "LEGION")
	b, _, _ := gatedPool(t, dsn, "LEGION")
	if _, err := a.TakeEpoch(ctx); err != nil {
		t.Fatal(err)
	}
	inBody, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	open := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(open) // a failure below still lets A's write end before the pools close
	wrote := make(chan error, 1)
	writeCtx := testwait.Context(t)
	go func() {
		wrote <- a.Write(poolguard.WithTransactionTracking(writeCtx), func(ctx context.Context, tx Tx) error {
			if err := insertProbeRow(1)(ctx, tx); err != nil {
				return err
			}
			close(inBody)
			<-release
			return nil
		})
	}()
	select {
	case <-inBody:
	case err := <-wrote:
		t.Fatalf("A's write returned before entering its body: %v", err)
	case <-writeCtx.Done():
		t.Fatalf("waiting for A's write to enter its body: %v", writeCtx.Err())
	}
	taken := make(chan Epoch, 1)
	go func() {
		epoch, err := b.TakeEpoch(poolguard.WithTransactionTracking(context.Background()))
		if err != nil {
			t.Error(err)
		}
		taken <- epoch
	}()
	waitingOnTheGate := func(want int) func() bool {
		return func() bool {
			var waiting int
			if err := observer.QueryRow(ctx, `select count(*) from pg_stat_activity
				where datname = current_database() and `+lockwaittest.WaitingOn("advisory")).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			return waiting == want
		}
	}
	testwait.Eventually(t, "B's take to wait on the leader gate's advisory lock", waitingOnTheGate(1))
	late := make(chan error, 1)
	go func() {
		late <- TransactRaw(poolguard.WithTransactionTracking(context.Background()), begins{a}, pgx.TxOptions{},
			func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, "insert into statement_probe values (2)")
				return err
			})
	}()
	testwait.Eventually(t, "A's later write to wait behind B's take", waitingOnTheGate(2))
	select {
	case epoch := <-taken:
		t.Fatalf("B's take returned epoch %d while A's write was open", epoch.Epoch)
	case <-time.After(100 * time.Millisecond):
	}
	open()
	if err := <-wrote; err != nil {
		t.Fatalf("A's open write: %v", err)
	}
	if epoch := <-taken; epoch.Epoch != 2 {
		t.Fatalf("B's take = %d, want 2", epoch.Epoch)
	}
	if n := rowsOf(t, dsn, 1); n != 1 {
		t.Fatalf("A's write that the take waited for holds %d rows, want 1", n)
	}
	if err := <-late; !errors.Is(err, ErrDeposed) {
		t.Fatalf("A's write that waited behind B's take = %v, want ErrDeposed", err)
	}
	if n := rowsOf(t, dsn, 2); n != 0 {
		t.Fatalf("A's write that waited behind B's take committed %d rows after epoch 2, want 0", n)
	}
	if n := aDeposed.Load(); n != 1 {
		t.Fatalf("A's Deposed ran %d times, want once", n)
	}
}

func TestTheFirstTakeOfAProjectSeedsEpochOne(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(context.Background())
	dsn := leaderDatabase(t, "legion_pg_epoch_seed")
	for want, project := range []string{"LEGION", "LEGION", "INFRA"} {
		pool, _, _ := gatedPool(t, dsn, project)
		epoch, err := pool.TakeEpoch(ctx)
		if err != nil {
			t.Fatal(err)
		}
		wantEpoch := []int64{1, 2, 1}[want]
		if epoch.Epoch != wantEpoch || epoch.Previous != wantEpoch-1 || epoch.Project != project {
			t.Fatalf("take %d of %s = %+v, want epoch %d", want+1, project, epoch, wantEpoch)
		}
	}
	ungated, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer ungated.Close()
	if _, err := ungated.TakeEpoch(ctx); err == nil {
		t.Fatal("a pool with no gate took an epoch")
	}
}

func TestAWriteBeforeTheEpochTakeIsRefusedBeforeItIsSent(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(context.Background())
	dsn := leaderDatabase(t, "legion_pg_epoch_none")
	pool, sent, _ := gatedPool(t, dsn, "LEGION")
	before := len(sent.with(""))
	if err := pool.Write(ctx, insertProbeRow(1)); !errors.Is(err, ErrNoEpoch) {
		t.Fatalf("a write before the take = %v, want ErrNoEpoch", err)
	}
	if err := TransactRaw(ctx, begins{pool}, pgx.TxOptions{}, func(context.Context, pgx.Tx) error { return nil }); !errors.Is(err, ErrNoEpoch) {
		t.Fatalf("an old opener's write before the take = %v, want ErrNoEpoch", err)
	}
	if _, err := pool.ExecText(ctx, "insert into statement_probe values (1)"); !errors.Is(err, ErrWriteOutsideTransaction) {
		t.Fatalf("a raw-text write outside a transaction on a gated pool = %v, want ErrWriteOutsideTransaction", err)
	}
	if got := sent.with(""); len(got) != before {
		t.Fatalf("the refused writes sent %q, want nothing", got[before:])
	}
	// A read runs before the take, and so does the take, which writes without the gate.
	if err := pool.Read(ctx, ReadCommitted, func(ctx context.Context, tx Tx) error {
		_, err := tx.Exec(ctx, Read("select 1"))
		return err
	}); err != nil {
		t.Fatalf("a read before the take: %v", err)
	}
	if _, err := pool.TakeEpoch(ctx); err != nil {
		t.Fatalf("the take: %v", err)
	}
	if err := pool.Write(ctx, insertProbeRow(1)); err != nil {
		t.Fatalf("a write after the take: %v", err)
	}
}

// Only three forms write to the daemon's database with no leader gate: the migration form
// (Session.Migrate, which applyMigration calls), the epoch take (Pool.TakeEpoch) and the claim index
// build's create or drop index concurrently (a dialled connection's Exec, which store's concurrently
// calls). Every other write refuses before the take and holds the gate after it: a typed write, a
// pooled session's write, a raw write, and a dialled connection's write transaction, which it refuses
// whatever the epoch, since no opening batch gates it.
//
// Control: add a fourth ungated writer, such as a dialled connection's Exec of an update in
// store.ProjectLock: the test fails, naming its file, line and function.
func TestOnlyTheMigrationFormTheTakeAndTheClaimIndexBuildWriteWithoutTheGate(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(context.Background())
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	dsn := testdb.Database(t, "legion_pg_epoch_migrate")
	pool, sent, _ := gatedPool(t, dsn, "LEGION")
	if applied, err := pool.Migrate(ctx, all); err != nil || applied != len(all) {
		t.Fatalf("the migrations on a gated pool before any take = %d applied, %v; want %d", applied, err, len(all))
	}
	before := len(sent.with(""))
	bump := func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "update leader set boot = 1 where project = 'LEGION'")
		return err
	}
	session, err := pool.Session(Worker(ctx, ClassBoot))
	if err != nil {
		t.Fatal(err)
	}
	dialled, err := Dial(ctx, pool.Config().ConnConfig, ClassHold, pool.Counts())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dialled.Close(context.Background()) }()
	refusals := []struct {
		name  string
		write func() error
		want  error
	}{
		{"a typed write", func() error { return pool.Write(ctx, func(context.Context, Tx) error { return nil }) }, ErrNoEpoch},
		{"a pooled session's write", func() error { return session.Transact(ctx, bump) }, ErrNoEpoch},
		{"a raw write", func() error { return TransactRaw(ctx, begins{pool}, pgx.TxOptions{}, bump) }, ErrNoEpoch},
		{"a dialled connection's write", func() error { return TransactRaw(ctx, dialled, pgx.TxOptions{}, bump) }, ErrDialledWrite},
	}
	for _, refusal := range refusals {
		if err := refusal.write(); !errors.Is(err, refusal.want) {
			t.Errorf("%s before the take = %v, want %v", refusal.name, err, refusal.want)
		}
	}
	session.Release(ctx)
	if got := sent.with(""); len(got) != before {
		t.Fatalf("the refused writes sent %q, want nothing", got[before:])
	}
	if epoch, err := pool.TakeEpoch(ctx); err != nil || epoch.Epoch != 1 {
		t.Fatalf("the take on the migrated database = %+v, %v; want epoch 1", epoch, err)
	}
	if err := TransactRaw(ctx, dialled, pgx.TxOptions{}, bump); !errors.Is(err, ErrDialledWrite) {
		t.Errorf("a dialled connection's write after the take = %v, want ErrDialledWrite", err)
	}
	session, err = pool.Session(Worker(ctx, ClassBoot))
	if err != nil {
		t.Fatal(err)
	}
	defer session.Release(ctx)
	if err := session.Transact(ctx, bump); err != nil {
		t.Fatalf("a pooled session's write after the take: %v", err)
	}
	if gated := sent.with(takeLeaderShared); len(gated) != 1 {
		t.Fatalf("the pooled session's write sent the gate's shared lock %d times, want once: %q", len(gated), gated)
	}
	wantUngatedWriters(t, map[string]int{
		"internal/platform/pg (*Pool).applyMigration calls (*Session).Migrate": 1,
		"internal/daemon run calls (*Pool).TakeEpoch":                          1,
		"internal/store concurrently calls (*Conn).Exec":                       1,
		"internal/platform/pg (*Pool).TakeEpoch calls (*Pool).Acquire":         1,
		"internal/platform/pg (*Pool).rawText calls (*Pool).Acquire":           1,
		"internal/platform/pg (*Pool).Ping calls (*Pool).Acquire":              1,
		"internal/daemon run calls store.OpenGated":                            1,
		"internal/store Open calls store.OpenGated":                            1,
		"internal/store OpenGated calls pg.Open":                               1,
		"cmd/legion openMergeHistoryStore calls store.OpenGated":               1,
		mergeHistoryReader + " calls store.TransactWith READ ONLY":             1,
	})
}

// ungatedWrites are the functions of this package that write with no opening batch: the migration
// form's transaction, the take's, a dialled connection's send outside any transaction, and a pooled
// connection handed out outside any transaction (Acquire).
var ungatedWrites = map[string]bool{"(*Session).Migrate": true, "(*Pool).TakeEpoch": true, "(*Conn).Exec": true, "(*Pool).Acquire": true}

const (
	mergeHistoryReader = "cmd/legion runMergeHistoryReport"
	mergeHistoryCensus = "cmd/legion readMergeCandidates"
)

// wantUngatedWriters inventories the unbatched writers, direct pool constructors, and the
// transaction openers in the report and census functions. Read function objects from the type
// checker so aliasing a writer still counts.
func wantUngatedWriters(t *testing.T, want map[string]int) {
	t.Helper()
	loaded, _, repository := daemonModule(t)
	got, where := map[string]int{}, map[string][]string{}
	for _, pkg := range loaded {
		dir := strings.TrimPrefix(pkg.PkgPath, "github.com/sjawhar/legion/daemon/")
		if dir == "internal/testpg" || strings.HasPrefix(dir, "internal/testpg/") {
			continue
		}
		for _, file := range pkg.Syntax {
			name := pkg.Fset.Position(file.Pos()).Filename
			if strings.HasSuffix(name, "_test.go") {
				continue
			}
			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok {
					continue
				}
				site := dir + " " + funcName(fn)
				historyRead := site == mergeHistoryReader || site == mergeHistoryCensus
				note := func(use string, pos token.Pos) {
					key := site + " calls " + use
					got[key]++
					at := pkg.Fset.Position(pos)
					shown, _ := filepath.Rel(repository, at.Filename)
					where[key] = append(where[key], fmt.Sprintf("%s:%d", filepath.ToSlash(shown), at.Line))
				}
				var readOnlyOptions *ast.Ident
				ast.Inspect(fn, func(node ast.Node) bool {
					if historyRead {
						if call, ok := node.(*ast.CallExpr); ok {
							if sel := readOnlyStoreCall(call, pkg.TypesInfo); sel != nil {
								readOnlyOptions = sel
							}
						}
					}
					ident, ok := node.(*ast.Ident)
					if !ok {
						return true
					}
					called, ok := pkg.TypesInfo.Uses[ident].(*types.Func)
					if !ok || called.Pkg() == nil {
						return true
					}
					switch path := called.Pkg().Path(); path {
					case typedPkgPath:
						use := "(*" + strings.TrimPrefix(called.FullName(), "(*"+typedPkgPath+".")
						if ungatedWrites[use] {
							note(use, ident.Pos())
						}
						if called.Name() == "Open" {
							note("pg.Open", ident.Pos())
						}
						if historyRead && called.Name() == "TransactRaw" {
							note("pg.TransactRaw", ident.Pos())
						}
					case "github.com/sjawhar/legion/daemon/internal/store":
						switch called.Name() {
						case "Open", "NewPool", "OpenGated":
							note("store."+called.Name(), ident.Pos())
						case "Transact", "TransactScoped", "TransactWith", "BeginTx", "Exec", "Query", "QueryRow":
							if historyRead {
								use := "store." + called.Name()
								if ident == readOnlyOptions {
									use += " READ ONLY"
								}
								note(use, ident.Pos())
							}
						}
					}
					return true
				})
			}
		}
	}
	if len(got) == 0 {
		t.Fatal("UNKNOWN: the scan found no ungated opening or write, so it read nothing")
	}
	for key, n := range got {
		if want[key] != n {
			t.Errorf("%s %d times, at %v; want %d", key, n, where[key], want[key])
		}
	}
	for key, n := range want {
		if _, ok := got[key]; !ok {
			t.Errorf("%s 0 times; want %d", key, n)
		}
	}
}

// readOnlyStoreCall accepts only a directly called store.TransactWith whose options set
// pgx.ReadOnly. An alias, missing mode, or opaque options value is not proof of a read.
func readOnlyStoreCall(call *ast.CallExpr, info *types.Info) *ast.Ident {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok || len(call.Args) != 4 {
		return nil
	}
	fn, ok := info.Uses[sel.Sel].(*types.Func)
	if !ok || fn.FullName() != "github.com/sjawhar/legion/daemon/internal/store.TransactWith" {
		return nil
	}
	options, ok := ast.Unparen(call.Args[2]).(*ast.CompositeLit)
	if !ok {
		return nil
	}
	for _, elem := range options.Elts {
		field, ok := elem.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		key, ok := field.Key.(*ast.Ident)
		if !ok || key.Name != "AccessMode" {
			continue
		}
		mode, ok := ast.Unparen(field.Value).(*ast.SelectorExpr)
		if !ok {
			return nil
		}
		if value, ok := info.Uses[mode.Sel].(*types.Const); ok &&
			value.Pkg().Path() == "github.com/jackc/pgx/v5" && value.Name() == "ReadOnly" {
			return sel.Sel
		}
	}
	return nil
}

const typedPkgPath = "github.com/sjawhar/legion/daemon/internal/platform/pg"

// funcName is a declaration's name as a guard lists it: "(*T).M" for a method, "f" for a function.
func funcName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	recv := fn.Recv.List[0].Type
	if index, ok := recv.(*ast.IndexExpr); ok {
		recv = index.X
	}
	if star, ok := recv.(*ast.StarExpr); ok {
		if ident, ok := star.X.(*ast.Ident); ok {
			return "(*" + ident.Name + ")." + fn.Name.Name
		}
	}
	if ident, ok := recv.(*ast.Ident); ok {
		return "(" + ident.Name + ")." + fn.Name.Name
	}
	return fn.Name.Name
}

func TestAWriteTransactionRefusesAnIsolationAboveReadCommitted(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(context.Background())
	dsn := leaderDatabase(t, "legion_pg_isolation")
	pool, sent, _ := gatedPool(t, dsn, "LEGION")
	if _, err := pool.TakeEpoch(ctx); err != nil {
		t.Fatal(err)
	}
	before := len(sent.with(""))
	for _, level := range []pgx.TxIsoLevel{pgx.RepeatableRead, pgx.Serializable} {
		err := TransactRaw(ctx, begins{pool}, pgx.TxOptions{IsoLevel: level}, func(context.Context, pgx.Tx) error { return nil })
		if !errors.Is(err, ErrIsolation) {
			t.Fatalf("a write at %s = %v, want ErrIsolation", level, err)
		}
	}
	if got := sent.with(""); len(got) != before {
		t.Fatalf("the refused writes sent %q, want nothing", got[before:])
	}
	for _, iso := range []Isolation{RepeatableRead, Serializable} {
		if err := pool.Read(ctx, iso, func(ctx context.Context, tx Tx) error {
			_, err := tx.Exec(ctx, Read("select 1"))
			return err
		}); err != nil {
			t.Fatalf("a read at isolation %d: %v", iso, err)
		}
	}
}

// No transaction this layer begins on the daemon's database carries SQL text in its options. pgx
// writes TxOptions.BeginQuery in place of the BEGIN it builds, writes IsoLevel, AccessMode and
// DeferrableMode into that BEGIN as given, and sends CommitQuery in place of COMMIT. So a
// "read-only" transaction whose BeginQuery is "begin", whose DeferrableMode is "read write" (pgx
// builds "begin read only read write", and the last mode wins) or whose IsoLevel ends in "read
// write", opens read-write, and a CommitQuery runs any statement after the COMMIT, outside the
// transaction. Each of those writes commits with no leader gate, before the take and after a
// deposal. The layer refuses all of them (ErrOptionsText) before anything is sent, on the pool and
// on a dialled connection. A read still chooses its level, through one of pgx's IsoLevel constants,
// as the isolation rule allows.
//
// Control: drop the check from admitBegin, or from Conn.BeginTx, and the matching rows below fail
// with their probe rows committed.
func TestNoTransactionOnTheDaemonsDatabaseTakesSQLTextFromItsOptions(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(context.Background())
	dsn := leaderDatabase(t, "legion_pg_begin_text")
	pool, sent, _ := gatedPool(t, dsn, "LEGION")
	dialled, err := Dial(ctx, pool.Config().ConnConfig, ClassHold, pool.Counts())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dialled.Close(context.Background()) }()
	insert := func(id int) func(context.Context, pgx.Tx) error {
		return func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, "insert into statement_probe values ($1)", id)
			return err
		}
	}
	nothing := func(context.Context, pgx.Tx) error { return nil }
	readOnly := func(options pgx.TxOptions) pgx.TxOptions {
		options.AccessMode = pgx.ReadOnly
		return options
	}
	injectedLevel := pgx.TxIsoLevel("read committed read write; set transaction read write; --")
	commitThenInsert := func(id int) string { return fmt.Sprintf("commit; insert into statement_probe values (%d)", id) }
	before := len(sent.with(""))
	// Each row's probe id is its index plus one: its body inserts that id, or, where commitInserts is
	// set, its CommitQuery does after the COMMIT, and the count reads that id.
	for i, refusal := range []struct {
		name          string
		on            BeginPool
		options       pgx.TxOptions
		commitInserts bool
	}{
		{"a read-only transaction with BeginQuery \"begin\"", begins{pool}, readOnly(pgx.TxOptions{BeginQuery: "begin"}), false},
		{"a write with a BeginQuery", begins{pool}, pgx.TxOptions{BeginQuery: "begin isolation level serializable"}, false},
		{"a dialled connection's read-only transaction with BeginQuery \"begin\"", dialled, readOnly(pgx.TxOptions{BeginQuery: "begin"}), false},
		{"a read-only transaction with DeferrableMode \"read write\"", begins{pool}, readOnly(pgx.TxOptions{DeferrableMode: "read write"}), false},
		{"a dialled connection's read-only transaction with DeferrableMode \"read write\"", dialled, readOnly(pgx.TxOptions{DeferrableMode: "read write"}), false},
		{"a read-only transaction with an IsoLevel outside pgx's constants", begins{pool}, readOnly(pgx.TxOptions{IsoLevel: injectedLevel}), false},
		{"a dialled connection's read-only transaction with an IsoLevel outside pgx's constants", dialled, readOnly(pgx.TxOptions{IsoLevel: injectedLevel}), false},
		{"a read-only transaction with a CommitQuery", begins{pool}, readOnly(pgx.TxOptions{}), true},
		{"a dialled connection's read-only transaction with a CommitQuery", dialled, readOnly(pgx.TxOptions{}), true},
		{"a write with a CommitQuery", begins{pool}, pgx.TxOptions{}, true},
		{"a write with an AccessMode outside pgx's constants", begins{pool}, pgx.TxOptions{AccessMode: "read write, deferrable"}, false},
	} {
		id := i + 1
		options, body := refusal.options, insert(id)
		if refusal.commitInserts {
			options.CommitQuery, body = commitThenInsert(id), nothing
		}
		if err := TransactRaw(ctx, refusal.on, options, body); !errors.Is(err, ErrOptionsText) {
			t.Errorf("%s, before the take = %v, want ErrOptionsText", refusal.name, err)
		}
		if n := rowsOf(t, dsn, id); n != 0 {
			t.Errorf("%s committed %d probe rows with no leader gate, want 0", refusal.name, n)
		}
	}
	if got := sent.with(""); len(got) != before {
		t.Errorf("the refused transactions sent %q, want nothing", got[before:])
	}
	if err := TransactRaw(ctx, begins{pool}, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead},
		func(ctx context.Context, tx pgx.Tx) error {
			var level string
			if err := tx.QueryRow(ctx, "select current_setting('transaction_isolation')").Scan(&level); err != nil {
				return err
			}
			if level != "repeatable read" {
				t.Errorf("a read that chose repeatable read runs at %q", level)
			}
			return nil
		}); err != nil {
		t.Fatalf("a read at repeatable read: %v", err)
	}
}
