package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type sentStatements struct {
	mu  sync.Mutex
	sql []string
}

func (s *sentStatements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sql = append(s.sql, data.SQL)
	return ctx
}

func (*sentStatements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (s *sentStatements) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, query := range data.Batch.QueuedQueries {
		s.sql = append(s.sql, query.SQL)
	}
	return ctx
}

func (*sentStatements) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*sentStatements) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (s *sentStatements) statements() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.sql)
}

const tookEpochLine = "legion daemon took the leader epoch of its project"

const deposedLine = "legion daemon was deposed: another boot of its project took a newer leader epoch"

func awaitServed(t *testing.T, b *separateBoot) {
	t.Helper()
	if err := testwait.Receive(t, "the daemon's serve", b.answers); err != errServed {
		t.Fatalf("the daemon answered %v before it served", err)
	}
}

func firstHolding(sent []string, part string) int {
	return slices.IndexFunc(sent, func(sql string) bool { return strings.Contains(sql, part) })
}

func lastHolding(sent []string, part string) int {
	for i := len(sent) - 1; i >= 0; i-- {
		if strings.Contains(sent[i], part) {
			return i
		}
	}
	return -1
}

func TestTheBootTakesTheEpochAfterTheHoldAndTheMigrations(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	logs := &testlog.Buffer{}
	order := &sentStatements{}
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.storeTracer = order
	b := startBoot(t, cfg, o, slog.New(slog.NewJSONHandler(logs, nil)))
	awaitServed(t, b)
	if err := b.stop(t); err != nil {
		t.Fatal(err)
	}
	sent := order.statements()
	// The migrator reads the recorded versions, then records each migration it applies. A boot
	// step after the take may read schema_version too (the upgrade question reads when a
	// migration was applied), and that read is no migration.
	migrations := max(lastHolding(sent, "select version::bigint from schema_version"), lastHolding(sent, "insert into schema_version"))
	take, boot := firstHolding(sent, "insert into leader"), firstHolding(sent, "insert into daemon_boot")
	if migrations < 0 || take < 0 || boot < 0 || migrations >= take || take >= boot {
		var named []string
		for i, sql := range sent {
			if strings.Contains(sql, "schema_version") {
				named = append(named, fmt.Sprintf("%d: %s", i, strings.Join(strings.Fields(sql), " ")))
			}
		}
		t.Fatalf("the migrations' last statement at %d, the take at %d and the boot's record at %d; want each, in that order; the statements naming schema_version:\n%s",
			migrations, take, boot, strings.Join(named, "\n"))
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
