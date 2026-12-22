package daemon

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"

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

// firstHolding and lastHolding are the index of the first and the last statement of sent that
// holds part, -1 for none.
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
	migrations, take, boot := lastHolding(sent, "schema_version"), firstHolding(sent, "insert into leader"), firstHolding(sent, "insert into daemon_boot")
	if migrations < 0 || take < 0 || boot < 0 || migrations >= take || take >= boot {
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
