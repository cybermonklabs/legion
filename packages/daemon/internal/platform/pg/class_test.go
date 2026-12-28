package pg

import (
	"context"
	"errors"
	"net"
	"reflect"
	"slices"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg/commitfixture"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg/testdb"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func classPool(t *testing.T, max int32) *Pool {
	t.Helper()
	config, err := pgxpool.ParseConfig(testdb.Database(t, "legion_pg_classes"))
	if err != nil {
		t.Fatal(err)
	}
	config.MaxConns = max
	raw, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	pool := Wrap(raw)
	commitfixture.CloseAtEnd(t, pool.Close)
	return pool
}

func wantOnlyClass(t *testing.T, pool *Pool, class Class, want int64) {
	t.Helper()
	counts := pool.ClassCounts()
	if len(counts) != len(ClassTable) {
		t.Fatalf("class count snapshot has %d entries, want %d", len(counts), len(ClassTable))
	}
	for _, spec := range ClassTable {
		expected := int64(0)
		if spec.Name == class {
			expected = want
		}
		count, ok := counts[spec.Name]
		if !ok {
			t.Fatalf("class count snapshot is missing %s", spec.Name)
		}
		if got := count.InUse; got != expected {
			t.Errorf("class %s in use = %d, want %d (selected %s)", spec.Name, got, expected, class)
		}
	}
}

func TestEachTransactionOpensInTheConnectionClassItDeclares(t *testing.T) {
	t.Parallel()
	for _, class := range []Class{ClassFacts, ClassOutbox, ClassAPI, ClassSupervise, ClassBoot, ClassUnmarked} {
		t.Run(string(class), func(t *testing.T) {
			t.Parallel()
			pool := classPool(t, 2)
			ctx := context.Background()
			if class != ClassUnmarked {
				ctx = Track(ctx, class)
			}
			tx, err := pool.BeginRaw(ctx, pgx.TxOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			wantOnlyClass(t, pool, class, 1)
			if err := tx.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			wantOnlyClass(t, pool, class, 0)
		})
	}
	t.Run("explicit override", func(t *testing.T) {
		t.Parallel()
		pool := classPool(t, 2)
		ctx := InClass(Track(context.Background(), ClassAPI), ClassFacts)
		tx, err := pool.BeginRaw(ctx, pgx.TxOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		wantOnlyClass(t, pool, ClassFacts, 1)
	})
	t.Run("override keeps the guard and worker gets a fresh one", func(t *testing.T) {
		t.Parallel()
		pool := classPool(t, 2)
		ctx := Track(context.Background(), ClassAPI)
		first, err := pool.BeginRaw(ctx, pgx.TxOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = first.Rollback(context.Background()) }()
		second, err := pool.BeginRaw(InClass(ctx, ClassFacts), pgx.TxOptions{})
		if !errors.Is(err, poolguard.ErrNestedAcquire) {
			if second != nil {
				_ = second.Rollback(context.Background())
			}
			t.Fatalf("override while holding a connection = %v, want nested-acquire refusal", err)
		}
		if got := pool.ClassCounts()[ClassFacts].Wait.Count; got != 0 {
			t.Fatalf("nested-acquire refusal recorded %d facts waits, want none", got)
		}
		worker := Worker(ctx, ClassFacts)
		second, err = pool.BeginRaw(worker, pgx.TxOptions{})
		if err != nil {
			t.Fatalf("independent worker acquire: %v", err)
		}
		defer func() { _ = second.Rollback(context.Background()) }()
		counts := pool.ClassCounts()
		for _, spec := range ClassTable {
			want := int64(0)
			if spec.Name == ClassAPI || spec.Name == ClassFacts {
				want = 1
			}
			if counts[spec.Name].InUse != want {
				t.Errorf("class %s in use = %d, want %d", spec.Name, counts[spec.Name].InUse, want)
			}
		}
	})
	t.Run("worker does not join its parent's transaction", func(t *testing.T) {
		t.Parallel()
		pool := classPool(t, 2)
		beginner := &testPool{Pool: pool}
		ctx := Track(context.Background(), ClassAPI)
		err := TransactRaw(ctx, beginner, pgx.TxOptions{}, func(scoped context.Context, _ pgx.Tx) error {
			worker := Worker(scoped, ClassFacts)
			return TransactRaw(worker, beginner, pgx.TxOptions{}, func(context.Context, pgx.Tx) error {
				counts := pool.ClassCounts()
				if counts[ClassAPI].InUse != 1 || counts[ClassFacts].InUse != 1 {
					t.Errorf("worker and parent in-use counts = %#v, want one in each class", counts)
				}
				return nil
			})
		})
		if err != nil {
			t.Fatal(err)
		}
	})
}

func TestEachClassExportsItsConnectionsInUseAndItsWait(t *testing.T) {
	t.Parallel()
	wantTable := [...]ClassSpec{
		{Name: ClassFacts, Pooled: true}, {Name: ClassOutbox, Pooled: true},
		{Name: ClassAPI, Pooled: true}, {Name: ClassSupervise, Pooled: true},
		{Name: ClassBoot, Pooled: true}, {Name: ClassHold}, {Name: ClassSessions},
		{Name: ClassUnmarked, Pooled: true},
	}
	if !reflect.DeepEqual(ClassTable, wantTable) {
		t.Fatalf("class table = %#v, want %#v", ClassTable, wantTable)
	}
	wantBounds := []float64{0.001, 0.005, 0.01, 0.05, 0.1, 0.5, 1, 5, 30}
	if !slices.Equal(WaitBuckets, wantBounds) {
		t.Fatalf("wait bounds = %v, want %v", WaitBuckets, wantBounds)
	}
	for _, class := range []Class{ClassFacts, ClassOutbox, ClassAPI, ClassSupervise, ClassBoot, ClassUnmarked} {
		t.Run(string(class), func(t *testing.T) {
			t.Parallel()
			pool := classPool(t, 2)
			ctx := context.Background()
			if class != ClassUnmarked {
				ctx = Track(ctx, class)
			}
			before := pool.ClassCounts()[class].Wait.Count
			tx, err := pool.BeginRaw(ctx, pgx.TxOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			wantOnlyClass(t, pool, class, 1)
			if err := tx.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			wantOnlyClass(t, pool, class, 0)
			rows, err := pool.QueryText(ctx, "select 1")
			if err != nil {
				t.Fatal(err)
			}
			wantOnlyClass(t, pool, class, 1)
			rows.Close()
			wantOnlyClass(t, pool, class, 0)
			got := pool.ClassCounts()[class].Wait
			if got.Count != before+2 || !slices.Equal(got.Bounds, wantBounds) || len(got.Counts) != len(got.Bounds)+1 {
				t.Fatalf("wait histogram = %#v, want two acquisitions and one overflow bucket", got)
			}
			got.Bounds[0] = -1
			got.Counts[0] = ^uint64(0)
			again := pool.ClassCounts()[class].Wait
			if again.Bounds[0] == -1 || again.Counts[0] == ^uint64(0) {
				t.Fatal("changing a histogram snapshot changed the pool's counts")
			}
			snapshot := pool.ClassCounts()
			delete(snapshot, class)
			if _, ok := pool.ClassCounts()[class]; !ok {
				t.Fatal("deleting a class from a snapshot changed the pool's counts")
			}
		})
	}
	t.Run("classes do not limit each other", func(t *testing.T) {
		t.Parallel()
		pool := classPool(t, 5)
		ctx := testwait.Context(t)
		var held []pgx.Tx
		defer func() {
			for _, tx := range held {
				_ = tx.Rollback(context.Background())
			}
		}()
		for range 4 {
			tx, err := pool.BeginRaw(Worker(ctx, ClassFacts), pgx.TxOptions{})
			if err != nil {
				t.Fatalf("hold facts connections: %v", err)
			}
			held = append(held, tx)
		}
		tx, err := pool.BeginRaw(Worker(ctx, ClassAPI), pgx.TxOptions{})
		if err != nil {
			t.Fatalf("API acquire while facts holds four connections: %v", err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		counts := pool.ClassCounts()
		if counts[ClassFacts].InUse != 4 || counts[ClassAPI].InUse != 1 {
			t.Fatalf("in-use counts while held: %#v", counts)
		}
	})
	t.Run("session forms", func(t *testing.T) {
		t.Parallel()
		pool := classPool(t, 2)
		ctx := context.Background()
		for _, class := range []Class{ClassFacts, ClassOutbox, ClassAPI, ClassSupervise, ClassBoot} {
			before := pool.ClassCounts()[class].Wait.Count
			session, err := pool.Session(Track(ctx, class))
			if err != nil {
				t.Fatal(err)
			}
			wantOnlyClass(t, pool, class, 1)
			session.Release(ctx)
			wantOnlyClass(t, pool, class, 0)
			if got := pool.ClassCounts()[class].Wait.Count; got != before+1 {
				t.Errorf("a pooled session in %s recorded %d waits, want one", class, got-before)
			}
		}
		config := pool.Config().ConnConfig
		hold, err := Dial(ctx, config, ClassHold, pool.Counts())
		if err != nil {
			t.Fatal(err)
		}
		wantOnlyClass(t, pool, ClassHold, 1)
		if err := hold.Close(ctx); err != nil {
			t.Fatal(err)
		}
		wantOnlyClass(t, pool, ClassHold, 0)
		sessions, err := DialSessionStore(ctx, config, pool.Counts())
		if err != nil {
			t.Fatal(err)
		}
		wantOnlyClass(t, pool, ClassSessions, 1)
		if err := sessions.Close(ctx); err != nil {
			t.Fatal(err)
		}
		wantOnlyClass(t, pool, ClassSessions, 0)
		for _, class := range []Class{ClassHold, ClassSessions} {
			if got := pool.ClassCounts()[class].Wait.Count; got != 1 {
				t.Errorf("a dialled connection in %s recorded %d waits, want one", class, got)
			}
		}

		t.Run("refused hold dial", func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			port := listener.Addr().(*net.TCPAddr).Port
			if err := listener.Close(); err != nil {
				t.Fatal(err)
			}
			refused := config.Copy()
			refused.Host, refused.Port = "127.0.0.1", uint16(port)
			refused.TLSConfig, refused.Fallbacks = nil, nil
			refused.ConnectTimeout = time.Second
			before := pool.ClassCounts()[ClassHold].Wait.Count
			conn, err := Dial(ctx, refused, ClassHold, pool.Counts())
			if conn != nil {
				_ = conn.Close(ctx)
				t.Fatal("Dial opened a connection to the closed listener")
			}
			if !errors.Is(err, syscall.ECONNREFUSED) {
				t.Fatalf("Dial returned %v, want a refused connection", err)
			}
			wantOnlyClass(t, pool, ClassHold, 0)
			if got := pool.ClassCounts()[ClassHold].Wait.Count; got != before+1 {
				t.Fatalf("the failed hold dial recorded %d waits, want one", got-before)
			}
		})
	})
	t.Run("a waited acquisition enters its bucket", testClassWait)
}

func TestAnAcquireThatTimesOutRecordsItsClassWait(t *testing.T) {
	t.Parallel()
	pool := classPool(t, 1)
	ctx := context.Background()
	held, err := pool.BeginRaw(Track(ctx, ClassFacts), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Rollback(ctx) }()
	bounded, cancel := BoundAfterAcquire(Worker(ctx, ClassAPI), 100*time.Millisecond, time.Second)
	defer cancel()
	_, err = pool.BeginRaw(bounded, pgx.TxOptions{})
	if !errors.Is(err, ErrAcquireBound) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("acquire = %v, want acquire-bound deadline", err)
	}
	wait := pool.ClassCounts()[ClassAPI].Wait
	if wait.Count != 1 || wait.Sum <= 0 || len(wait.Counts) != len(wait.Bounds)+1 {
		t.Fatalf("timed-out acquire wait = %#v, want one positive wait", wait)
	}
	bucket, _ := slices.BinarySearch(wait.Bounds, wait.Sum)
	for i, count := range wait.Counts {
		want := uint64(0)
		if i == bucket {
			want = 1
		}
		if count != want {
			t.Fatalf("timed-out wait %f seconds: bucket %d has %d, want %d", wait.Sum, i, count, want)
		}
	}
}

type acquireNotice struct {
	context.Context
	entered chan struct{}
	once    sync.Once
}

func (c *acquireNotice) Done() <-chan struct{} {
	c.once.Do(func() { close(c.entered) })
	return c.Context.Done()
}

func testClassWait(t *testing.T) {
	t.Parallel()
	pool := classPool(t, 1)
	ctx := testwait.Context(t)
	held, err := pool.BeginRaw(Track(ctx, ClassFacts), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Rollback(context.Background()) }()
	notice := &acquireNotice{Context: ctx, entered: make(chan struct{})}
	result := make(chan error, 1)
	go func() {
		worker := Worker(notice, ClassAPI)
		tx, err := pool.BeginRaw(worker, pgx.TxOptions{})
		if err == nil {
			err = tx.Rollback(worker)
		}
		result <- err
	}()
	select {
	case <-notice.entered:
	case <-ctx.Done():
		t.Fatalf("the second acquire did not start: %v", ctx.Err())
	}
	timer := time.NewTimer(75 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := held.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	wait := pool.ClassCounts()[ClassAPI].Wait
	if wait.Count != 1 || wait.Sum < 0.075 || len(wait.Counts) != len(wait.Bounds)+1 {
		t.Fatalf("wait histogram = %#v, want one wait of at least 0.075 seconds", wait)
	}
	bucket := len(wait.Bounds)
	for i, bound := range wait.Bounds {
		if wait.Sum <= bound {
			bucket = i
			break
		}
	}
	for i, count := range wait.Counts {
		want := uint64(0)
		if i == bucket {
			want = 1
		}
		if count != want {
			t.Fatalf("wait %f seconds: bucket %d has %d, want %d", wait.Sum, i, count, want)
		}
	}
}

type blockedOneShot struct {
	entered chan struct{}
	release chan struct{}
}

func (b *blockedOneShot) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == "select 1" {
		close(b.entered)
		<-b.release
	}
	return ctx
}

func (*blockedOneShot) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestOneShotStatementsDoNotMarkTheirCaller(t *testing.T) {
	t.Parallel()
	for _, query := range []bool{true, false} {
		name := "exec"
		if query {
			name = "query row"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tracer := &blockedOneShot{entered: make(chan struct{}), release: make(chan struct{})}
			config, err := pgxpool.ParseConfig(testdb.Database(t, "legion_one_shot"))
			if err != nil {
				t.Fatal(err)
			}
			config.MaxConns = 2
			config.ConnConfig.Tracer = tracer
			raw, err := pgxpool.NewWithConfig(context.Background(), config)
			if err != nil {
				t.Fatal(err)
			}
			pool := Wrap(raw)
			t.Cleanup(pool.Close)
			ctx := Track(testwait.Context(t), ClassAPI)
			unblock := sync.OnceFunc(func() { close(tracer.release) })
			defer unblock()
			done := make(chan error, 1)
			go func() {
				if query {
					var n int
					done <- pool.QueryRowText(ctx, "select 1").Scan(&n)
				} else {
					_, err := pool.ExecText(ctx, "select 1")
					done <- err
				}
			}()
			select {
			case <-tracer.entered:
			case <-ctx.Done():
				t.Fatalf("one-shot statement did not start: %v", ctx.Err())
			}
			if poolguard.HoldsPooledConnection(ctx) {
				t.Fatal("the one-shot statement marked its caller while it was in flight")
			}
			if _, err := pool.ExecText(ctx, "select 2"); err != nil {
				t.Fatalf("a second one-shot on the caller's context: %v", err)
			}
			unblock()
			if err := <-done; err != nil {
				t.Fatalf("the first one-shot: %v", err)
			}
			counts := pool.ClassCounts()[ClassAPI]
			if counts.InUse != 0 || counts.Wait.Count != 2 {
				t.Fatalf("API counts after two one-shots = %#v, want no held connections and two waits", counts)
			}
		})
	}
}
