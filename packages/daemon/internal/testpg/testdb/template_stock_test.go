package testdb

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/testdbcost"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// emptySchema is a template's migration that adds nothing: the stock's tests need clones, not a
// schema.
func emptySchema(context.Context, string) error { return nil }

// stockedOf sets fixture's hook that tells each clone entering its stock, and answers those clones
// in order. The hook never waits: the buffer holds more than any test here has made.
func stockedOf(fixture *Template) <-chan string {
	stocked := make(chan string, 64)
	fixture.aheadStocked = func(name string) {
		select {
		case stocked <- name:
		default:
		}
	}
	return stocked
}

// nextStocked is the next clone of prefix to enter the stock, read from stocked, passing over the
// clones of other prefixes.
func nextStocked(t *testing.T, stocked <-chan string, prefix string) string {
	t.Helper()
	for {
		if name := testwait.Receive(t, "a clone of "+prefix+" entering the stock", stocked); strings.HasPrefix(name, prefix+"_") {
			return name
		}
	}
}

// With the stock on, a prefix's first clone is made inline, and its second is the one the producer
// made before the test asked: the test records a take span of its own naming that database, and no
// create, while the producer's create of it is a create span of no test's, marked background, so
// the reader counts one create for the database. The stock is kept for each prefix: a clone of a
// second prefix, taken while the first prefix's stock holds one ready, keeps its own prefix.
func TestATemplateHandsItsSecondCloneMadeBeforeItWasAskedFor(t *testing.T) {
	// Not parallel: testdbcost.Divert moves the process's span lines into this test's directory with
	// t.Setenv, and copies them into the binary's record at the test's end.
	if os.Getenv("LEGION_TEST_PG_DSN") == "" {
		t.Skip(SkipMessage)
	}
	dir := testdbcost.Divert(t)
	const first, second = "legion_testdb_ahead", "legion_testdb_beside"
	var fixture Template
	fixture.KeepReady(1)
	stocked := stockedOf(&fixture)
	handed := map[string]string{}
	var ahead, besideAhead string
	code := fixture.Main("legion_testdb_ahead", emptySchema, func() int {
		clone := func(name, prefix string) {
			t.Run(name, func(t *testing.T) { handed[name] = databaseOf(t, fixture.Clone(t, prefix)) })
		}
		clone("inline", first)
		ahead = nextStocked(t, stocked, first)
		clone("taken", first)
		nextStocked(t, stocked, first)
		clone("beside_inline", second)
		besideAhead = nextStocked(t, stocked, second)
		clone("beside_taken", second)
		return 0
	})
	if code != 0 {
		t.Fatalf("the template's Main returned %d, want 0", code)
	}
	taken := handed["taken"]
	if taken != ahead {
		t.Errorf("the second clone of %s is %s, want %s, the one the producer made before it was asked for", first, taken, ahead)
	}
	if handed["beside_taken"] != besideAhead || !strings.HasPrefix(handed["beside_taken"], second+"_") {
		t.Errorf("the second clone of %s is %s, want %s, the one the producer made for that prefix, named after it", second, handed["beside_taken"], besideAhead)
	}
	if !strings.HasPrefix(handed["beside_inline"], second+"_") {
		t.Errorf("the first clone of %s is %s, not named after its prefix", second, handed["beside_inline"])
	}
	lines := spanLines(t, dir)
	takenBy := t.Name() + "/taken"
	if line, attrs, ok := spanOf(lines, "take", "testdb.Template", taken); !ok {
		t.Errorf("no take span for %s among the %d lines written", taken, len(lines))
	} else if line["test"] != takenBy || line["error"] != false || attrs["database"] != "test" {
		t.Errorf("the take span of %s: test %v, error %v, database %v; want test %q, no error, database test", taken, line["test"], line["error"], attrs["database"], takenBy)
	}
	creates := 0
	for _, line := range lines {
		attrs, _ := line["attrs"].(map[string]any)
		if line["kind"] == "create" && line["test"] == takenBy {
			t.Errorf("the test that took %s records a create span of %v", taken, attrs["db"])
		}
		if line["kind"] != "create" || attrs["db"] != taken {
			continue
		}
		creates++
		if line["test"] != "" || attrs["background"] != true || attrs["database"] != "test" || attrs["from"] != "template" || line["error"] != false {
			t.Errorf("the create span of %s: test %v, background %v, database %v, from %v, error %v; want no test, background, database test, from template, no error",
				taken, line["test"], attrs["background"], attrs["database"], attrs["from"], line["error"])
		}
	}
	if creates != 1 {
		t.Errorf("%s has %d create spans, want the producer's one", taken, creates)
	}
}

// Each database the stock makes has one owner at each step, whatever ends it: the producer until
// the database is in the stock, a test once it takes it, and Main for those left in the stock. A
// test hook holds the producer at each step: a ready spare no test takes, a create in flight when
// Main stops, a failure after the create (which fails the run), two takers at once and a full
// stock at shutdown. Each database the runs made, named from their create spans, is dropped exactly
// once and is gone from the server, which the test does not take to be empty, and no clone is
// handed twice.
func TestTheStockDropsEachDatabaseItMadeOnceWhateverEndsIt(t *testing.T) {
	// Not parallel: testdbcost.Divert moves the process's span lines into this test's directory with
	// t.Setenv, and copies them into the binary's record at the test's end.
	if os.Getenv("LEGION_TEST_PG_DSN") == "" {
		t.Skip(SkipMessage)
	}
	dir := testdbcost.Divert(t)
	var handedMu sync.Mutex
	var handed []string
	clone := func(t *testing.T, fixture *Template, prefix string) string {
		t.Helper()
		name := databaseOf(t, fixture.Clone(t, prefix))
		handedMu.Lock()
		handed = append(handed, name)
		handedMu.Unlock()
		return name
	}
	inline := func(t *testing.T, fixture *Template, prefix string) {
		t.Run("inline", func(t *testing.T) { clone(t, fixture, prefix) })
	}
	lifecycle := func(t *testing.T, fixture *Template, prefix string, want int, run func() int) {
		if code := fixture.Main(prefix, emptySchema, run); code != want {
			t.Errorf("the template's Main returned %d, want %d", code, want)
		}
	}
	// await waits for the hook's word on ch, or for ctx's end: a wait of a run, which may run
	// outside the test's goroutine, where it cannot fail the test.
	await := func(ctx context.Context, ch <-chan string) {
		select {
		case <-ch:
		case <-ctx.Done():
		}
	}

	t.Run("a ready spare", func(t *testing.T) {
		const prefix = "legion_testdb_spare"
		var fixture Template
		fixture.KeepReady(1)
		stocked := stockedOf(&fixture)
		lifecycle(t, &fixture, prefix, 0, func() int {
			inline(t, &fixture, prefix)
			nextStocked(t, stocked, prefix)
			return 0
		})
	})

	t.Run("a create in flight when Main stops", func(t *testing.T) {
		const prefix = "legion_testdb_flight"
		var fixture Template
		fixture.KeepReady(1)
		inFlight, release := make(chan string, 1), make(chan struct{})
		releaseProducer := sync.OnceFunc(func() { close(release) })
		t.Cleanup(releaseProducer)
		var hold sync.Once
		fixture.aheadCreated = func(name string) error {
			hold.Do(func() {
				inFlight <- name
				<-release
			})
			return nil
		}
		ctx := testwait.Context(t)
		done := make(chan int, 1)
		go func() {
			done <- fixture.Main(prefix, emptySchema, func() int {
				t.Run("inline", func(t *testing.T) { clone(t, &fixture, prefix) })
				await(ctx, inFlight)
				return 0
			})
		}()
		testwait.Receive(t, "Main stopping the stock's producer while its create is in flight", fixture.stop)
		releaseProducer()
		if code := testwait.Receive(t, "the template's Main", done); code != 0 {
			t.Errorf("the template's Main returned %d, want 0", code)
		}
	})

	t.Run("a failure after the create", func(t *testing.T) {
		const prefix = "legion_testdb_failure"
		var fixture Template
		fixture.KeepReady(1)
		failed := make(chan string, 1)
		fixture.aheadCreated = func(name string) error {
			select {
			case failed <- name:
			default:
			}
			return errors.New("a failure after the create, planted by the test")
		}
		ctx := testwait.Context(t)
		lifecycle(t, &fixture, prefix, 1, func() int {
			inline(t, &fixture, prefix)
			await(ctx, failed)
			return 0
		})
	})

	t.Run("two takers at once", func(t *testing.T) {
		const prefix = "legion_testdb_takers"
		var fixture Template
		fixture.KeepReady(2)
		stocked := stockedOf(&fixture)
		var ready, took []string
		lifecycle(t, &fixture, prefix, 0, func() int {
			inline(t, &fixture, prefix)
			ready = []string{nextStocked(t, stocked, prefix), nextStocked(t, stocked, prefix)}
			var tookMu sync.Mutex
			var both sync.WaitGroup
			both.Add(2)
			t.Run("takers", func(t *testing.T) {
				// Each taker is a subtest of its own run from a goroutine of its own, not a parallel
				// one: a parallel subtest waits for one of -parallel's slots, and under -parallel=1
				// the first would hold the only slot at the barrier while the second waits for it.
				var takers sync.WaitGroup
				for i := range 2 {
					takers.Go(func() {
						t.Run(fmt.Sprint(i), func(t *testing.T) {
							both.Done()
							both.Wait()
							name := clone(t, &fixture, prefix)
							tookMu.Lock()
							took = append(took, name)
							tookMu.Unlock()
						})
					})
				}
				takers.Wait()
			})
			return 0
		})
		slices.Sort(ready)
		slices.Sort(took)
		if !slices.Equal(took, ready) {
			t.Errorf("two takers at once took %v, want each one of the two the stock held ready, %v", took, ready)
		}
	})

	t.Run("a full stock at shutdown", func(t *testing.T) {
		const prefix = "legion_testdb_full"
		var fixture Template
		fixture.KeepReady(2)
		stocked := stockedOf(&fixture)
		lifecycle(t, &fixture, prefix, 0, func() int {
			inline(t, &fixture, prefix)
			nextStocked(t, stocked, prefix)
			nextStocked(t, stocked, prefix)
			return 0
		})
	})

	seen := map[string]bool{}
	for _, name := range handed {
		if seen[name] {
			t.Errorf("the stock handed %s twice", name)
		}
		seen[name] = true
	}
	made := map[string]int{}
	drops := map[string][]bool{}
	for _, line := range spanLines(t, dir) {
		attrs, _ := line["attrs"].(map[string]any)
		name, _ := attrs["db"].(string)
		if line["key"] != "testdb.Template" || attrs["database"] != "test" {
			continue
		}
		switch line["kind"] {
		case "create":
			made[name]++
		case "drop":
			drops[name] = append(drops[name], line["error"] == true)
		}
	}
	var names []string
	for name := range made {
		names = append(names, name)
		if failed := drops[name]; len(failed) != 1 || failed[0] {
			t.Errorf("%s, made by a run, has %d drop spans (failed: %v), want one that succeeded", name, len(failed), failed)
		}
	}
	for _, name := range handed {
		if made[name] == 0 {
			t.Errorf("%s was handed to a test and has no create span", name)
		}
	}
	for _, prefix := range []string{"legion_testdb_spare", "legion_testdb_flight", "legion_testdb_failure", "legion_testdb_takers", "legion_testdb_full"} {
		ahead := 0
		for _, name := range names {
			if strings.HasPrefix(name, prefix+"_") {
				ahead++
			}
		}
		if ahead < 2 {
			t.Errorf("the run of %s made %d clones, want its inline clone and at least one made ahead", prefix, ahead)
		}
	}
	config, err := templateAdminConfig(os.Getenv("LEGION_TEST_PG_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	var left []string
	if err := pool.QueryRow(context.Background(), "select coalesce(array_agg(datname::text order by datname), '{}') from pg_database where datname = any($1)", names).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if len(left) > 0 {
		t.Errorf("the runs left %v on the server", left)
	}
}

// Eight parallel takers on a stock of two each get a database of their own, a whole copy of the
// template: each sees the template's marker row alone, then its own write alone, and runs with jit
// off from the database's own setting, the clones the producer made among them.
func TestEachStockedCloneIsAnUntouchedCopyWithJITOff(t *testing.T) {
	t.Parallel()
	if os.Getenv("LEGION_TEST_PG_DSN") == "" {
		t.Skip(SkipMessage)
	}
	const prefix = "legion_testdb_untouched"
	var fixture Template
	fixture.KeepReady(2)
	stocked := stockedOf(&fixture)
	var ready, took []string
	var tookMu sync.Mutex
	code := fixture.Main(prefix, func(ctx context.Context, dsn string) error {
		pool, err := pgxpool.New(ctx, dsn)
		if err != nil {
			return err
		}
		defer pool.Close()
		_, err = pool.Exec(ctx, "create table template_marker (value integer); insert into template_marker values (1)")
		return err
	}, func() int {
		t.Run("inline", func(t *testing.T) { fixture.Clone(t, prefix) })
		ready = []string{nextStocked(t, stocked, prefix), nextStocked(t, stocked, prefix)}
		t.Run("takers", func(t *testing.T) {
			for i := range 8 {
				t.Run(fmt.Sprint(i), func(t *testing.T) {
					t.Parallel()
					ctx := context.Background()
					clone := fixture.Clone(t, prefix)
					name := databaseOf(t, clone)
					tookMu.Lock()
					took = append(took, name)
					tookMu.Unlock()
					pool, err := pgxpool.New(ctx, clone)
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(pool.Close)
					values := func() []int32 {
						var values []int32
						if err := pool.QueryRow(ctx, "select coalesce(array_agg(value order by value), '{}') from template_marker").Scan(&values); err != nil {
							t.Fatal(err)
						}
						return values
					}
					if got := values(); !slices.Equal(got, []int32{1}) {
						t.Errorf("%s holds %v before its test wrote, want the template's marker row alone, [1]", name, got)
					}
					own := int32(i + 2)
					if _, err := pool.Exec(ctx, "insert into template_marker values ($1)", own); err != nil {
						t.Fatal(err)
					}
					if got := values(); !slices.Equal(got, []int32{1, own}) {
						t.Errorf("%s holds %v after its test wrote %d, want [1 %d]: the marker row and its own write alone", name, got, own, own)
					}
					var setting, source string
					if err := pool.QueryRow(ctx, "select setting, source from pg_settings where name = 'jit'").Scan(&setting, &source); err != nil {
						t.Fatal(err)
					}
					if setting != "off" || source != "database" {
						t.Errorf("%s has jit = %s from %s, want off from database", name, setting, source)
					}
				})
			}
		})
		return 0
	})
	if code != 0 {
		t.Errorf("the template's Main returned %d, want 0", code)
	}
	seen := map[string]bool{}
	for _, name := range took {
		if seen[name] {
			t.Errorf("two takers got %s", name)
		}
		seen[name] = true
	}
	for _, name := range ready {
		if !seen[name] {
			t.Errorf("no taker got %s, which the stock held ready before they asked: took %v", name, took)
		}
	}
}

// With both drop slots held, and the two connections their drops would hold taken, and the
// producer in flight on a connection of its own, a clone of an empty stock, made inline, still finds
// the fourth connection of the admin pool, which holds no more than four: one producer at once,
// never a second. Once let go, the one producer fills the stock of two with two clones, no more.
func TestTheStockWaitsForTheAdminPoolAndAnInlineCloneStillGetsOne(t *testing.T) {
	t.Parallel()
	if os.Getenv("LEGION_TEST_PG_DSN") == "" {
		t.Skip(SkipMessage)
	}
	const prefix = "legion_testdb_pool"
	var fixture Template
	fixture.KeepReady(2)
	inFlight, release := make(chan string, 8), make(chan struct{})
	releaseProducer := sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseProducer)
	var made atomic.Int32
	fixture.aheadCreated = func(name string) error {
		made.Add(1)
		select {
		case inFlight <- name:
		default:
		}
		<-release
		return nil
	}
	ctx := testwait.Context(t)
	code := fixture.Main(prefix, emptySchema, func() int {
		t.Run("first", func(t *testing.T) { fixture.Clone(t, prefix) })
		first := testwait.Receive(t, "the producer's first create in flight", inFlight)
		for range cap(fixture.dropSlots) {
			fixture.dropSlots <- struct{}{}
		}
		var held []*pgxpool.Conn
		for range cap(fixture.dropSlots) {
			conn, err := fixture.admin.Acquire(ctx)
			if err != nil {
				t.Errorf("take the connection a drop would hold: %v", err)
				break
			}
			held = append(held, conn)
		}
		inline := make(chan bool, 1)
		go func() {
			inline <- t.Run("inline clone of an empty stock", func(t *testing.T) { fixture.Clone(t, prefix) })
		}()
		finished := false
		select {
		case <-inline:
			finished = true
			if stat := fixture.admin.Stat(); stat.TotalConns() > templateAdminConns || stat.MaxConns() != templateAdminConns {
				t.Errorf("the admin pool holds %d connections of at most %d, want at most %d", stat.TotalConns(), stat.MaxConns(), templateAdminConns)
			}
		case second := <-inFlight:
			t.Errorf("the stock's create of %s was in flight beside its create of %s, on a connection the inline clone waits for: a second producer", second, first)
		case <-ctx.Done():
			t.Errorf("the inline clone of an empty stock found no connection while the drop slots were held and the producer was in flight: %v", ctx.Err())
		}
		for _, conn := range held {
			conn.Release()
		}
		for range cap(fixture.dropSlots) {
			<-fixture.dropSlots
		}
		releaseProducer()
		if !finished {
			<-inline
		}
		testwait.Eventually(t, "the stock filling to its two clones", func() bool {
			fixture.stockMu.Lock()
			defer fixture.stockMu.Unlock()
			return len(fixture.stocks[prefix]) >= 2
		})
		return 0
	})
	if code != 0 {
		t.Errorf("the template's Main returned %d, want 0", code)
	}
	if made := made.Load(); made != 2 {
		t.Errorf("the stock of two made %d clones ahead, want two, one at a time: a second producer", made)
	}
}
