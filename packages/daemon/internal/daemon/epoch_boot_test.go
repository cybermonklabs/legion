package daemon

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// tookEpochLine is the line a daemon logs once its boot took its project's leader epoch.
const tookEpochLine = "legion daemon took the leader epoch of its project"

// deposedLine is the line a daemon logs when a write of its store found a newer epoch.
const deposedLine = "legion daemon was deposed: another boot of its project took a newer leader epoch"

// awaitServed waits for b's daemon to serve, failing the test on any other answer.
func awaitServed(t *testing.T, b *separateBoot) {
	t.Helper()
	if err := testwait.Receive(t, "the daemon's serve", b.answers); err != errServed {
		t.Fatalf("the daemon answered %v before it served", err)
	}
}

func TestTheBootLogsTheEpochItTook(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	for boot, daemonCfg := range []config.Config{cfg, secondOf(t, cfg)} {
		logs := &testlog.Buffer{}
		b := startBoot(t, daemonCfg, fakeRuntime(fake.NewRuntime(), &built{}), slog.New(slog.NewJSONHandler(logs, nil)))
		awaitServed(t, b)
		if err := b.stop(t); err != nil {
			t.Fatalf("boot %d's stop: %v", boot+1, err)
		}
		took := loggedMessages(t, logs.String(), tookEpochLine)
		want := map[string]any{"level": "INFO", "project": cfg.Project, "epoch": float64(boot + 1), "previous": float64(boot)}
		if len(took) != 1 {
			t.Fatalf("boot %d logged %d epoch lines, want 1; the log holds:\n%s", boot+1, len(took), logs.String())
		}
		for key, value := range want {
			if took[0][key] != value {
				t.Errorf("boot %d's epoch line has %s %v, want %v", boot+1, key, took[0][key], value)
			}
		}
	}
}

// statementOrder is a pgx tracer that keeps the text of each statement a pool sends, a batch's
// queued statements included, in the order the pool sends them.
type statementOrder struct {
	mu   sync.Mutex
	sent []string
}

func (s *statementOrder) add(sql string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, sql)
}

func (s *statementOrder) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.add(data.SQL)
	return ctx
}

func (*statementOrder) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (s *statementOrder) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, query := range data.Batch.QueuedQueries {
		s.add(query.SQL)
	}
	return ctx
}

func (*statementOrder) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*statementOrder) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// first and last are the index of the first and the last statement sent that holds part, -1 for
// none.
func (s *statementOrder) first(part string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, sql := range s.sent {
		if strings.Contains(sql, part) {
			return i
		}
	}
	return -1
}

func (s *statementOrder) last(part string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := len(s.sent) - 1; i >= 0; i-- {
		if strings.Contains(s.sent[i], part) {
			return i
		}
	}
	return -1
}

func TestTheBootTakesTheEpochAfterTheHoldAndTheMigrations(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	logs := &testlog.Buffer{}
	order := &statementOrder{}
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.storeTracer = order
	b := startBoot(t, cfg, o, slog.New(slog.NewJSONHandler(logs, nil)))
	awaitServed(t, b)
	if err := b.stop(t); err != nil {
		t.Fatal(err)
	}
	migrations, take, boot := order.last("schema_version"), order.first("insert into leader"), order.first("insert into daemon_boot")
	if migrations < 0 || take < 0 || boot < 0 || !(migrations < take && take < boot) {
		t.Fatalf("the migrations' last statement at %d, the take at %d and the boot's record at %d; want each, in that order", migrations, take, boot)
	}
	log := logs.String()
	hold, epoch := strings.Index(log, tookHoldLine), strings.Index(log, tookEpochLine)
	if hold < 0 || epoch < hold {
		t.Fatalf("the hold's line at %d and the epoch's at %d, want the hold first; the log holds:\n%s", hold, epoch, log)
	}
}

func TestADeposedDaemonExitsAndWritesNothingMore(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	logs := &testlog.Buffer{}
	exits := make(chan int, 4)
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.exitProcess = func(code int, _ string) { exits <- code }
	b := startBoot(t, cfg, o, slog.New(slog.NewJSONHandler(logs, nil)))
	awaitServed(t, b)
	observer := databaseSession(t, cfg.PostgresDSN, "legion daemon test observer")
	if _, err := observer.Exec(context.Background(), `update leader set epoch = epoch + 1 where project = $1`, cfg.Project); err != nil {
		t.Fatal(err)
	}
	// The stop stamps the boot: a write, which the gate finds deposed.
	_ = b.stop(t)
	if code := testwait.Receive(t, "the deposed daemon's exit", exits); code != 1 {
		t.Fatalf("the deposed daemon exited with status %d, want 1", code)
	}
	var stopped *string
	if err := observer.QueryRow(context.Background(), `select stopped_at::text from daemon_boot where project = $1`, cfg.Project).Scan(&stopped); err != nil {
		t.Fatal(err)
	}
	if stopped != nil {
		t.Fatalf("the deposed daemon stamped its boot at %s, want no write after the deposal", *stopped)
	}
	lines := loggedMessages(t, logs.String(), deposedLine)
	if len(lines) != 1 || lines[0]["level"] != "ERROR" || lines[0]["epoch"] != float64(1) || lines[0]["storedEpoch"] != float64(2) {
		t.Fatalf("the daemon logged %v, want one ERROR line of epoch 1 and stored epoch 2; the log holds:\n%s", lines, logs.String())
	}
}
