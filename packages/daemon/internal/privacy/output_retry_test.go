package privacy_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/privacy"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// switchingHeldOutput only selects which real HeldOutputStore the gate reaches: every method
// forwards to an actual PostgreSQL connection. Switching it is the connection's recovery, not a
// replacement queue.
type switchingHeldOutput struct {
	current atomic.Pointer[store.HeldOutputStore]
}

func (s *switchingHeldOutput) Stats(ctx context.Context) (int64, int64, error) {
	return s.current.Load().Stats(ctx)
}
func (s *switchingHeldOutput) AppendOnce(ctx context.Context, sequence *int64, line []byte) error {
	return s.current.Load().AppendOnce(ctx, sequence, line)
}
func (s *switchingHeldOutput) Next(ctx context.Context, written, decided int64) (int64, []byte, bool, error) {
	return s.current.Load().Next(ctx, written, decided)
}

// heldOutputInsertBarrier is the advisory lock a test trigger takes before each held line's
// INSERT. Advisory keys are per database, and every caller uses a clone of its own.
const heldOutputInsertBarrier int64 = 0x0e7a8102

// A pending line's INSERT can commit after its sequence was reserved, with the reply lost. A
// public read during that outage writes the line from memory; the committed copy of the same
// sequence must then be retired, never replayed as a second public line once the store answers.
// This is a regression of the gate and its real store, not a process proof.
func TestALostInsertReplyIsWrittenOnceAfterAPublicReadDuringTheOutage(t *testing.T) {
	t.Parallel()
	dsn := testpg.Clone(t, "legion_output_lost_insert_reply")
	admin, err := pgxpool.New(testwait.Context(t), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	if _, err := admin.Exec(testwait.Context(t), fmt.Sprintf(`
create function held_output_insert_waits() returns trigger language plpgsql as $$
begin
	perform pg_advisory_xact_lock(%d);
	return new;
end
$$;
create trigger held_output_insert_waits before insert on held_output_lines
	for each row execute function held_output_insert_waits();`, heldOutputInsertBarrier)); err != nil {
		t.Fatalf("install the INSERT barrier: %v", err)
	}
	// The barrier's session lock is on a pool of its own, so the admin reads below never wait
	// for the one connection that holds it.
	locks, err := pgxpool.New(testwait.Context(t), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(locks.Close)
	holder, err := locks.Acquire(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Release()
	if _, err := holder.Exec(testwait.Context(t), `select pg_advisory_lock($1)`, heldOutputInsertBarrier); err != nil {
		t.Fatal(err)
	}
	released := false
	defer func() {
		if !released {
			ctx, cancel := testwait.TeardownContext(t)
			defer cancel()
			if _, err := holder.Exec(ctx, `select pg_advisory_unlock_all()`); err != nil {
				t.Errorf("release the INSERT barrier during cleanup: %v", err)
			}
		}
	}()

	outage := testdb.Outage(t, dsn)
	lost, err := store.OpenHeldOutput(outage.DSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lost.Close)
	direct, err := store.OpenHeldOutput(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(direct.Close)
	held := &switchingHeldOutput{}
	held.current.Store(lost)

	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reader.Close(); _ = writer.Close() })
	var output testlog.Buffer
	gate := privacy.NewOutputGate(privacy.OutputOptions{
		Store: held, Output: &output, Project: "OUTP",
		AttemptTimeout: 5 * time.Second, RetryMin: time.Millisecond, RetryMax: 20 * time.Millisecond,
		StopAfter: time.Second,
	})
	done := make(chan struct{})
	var copyErr error
	go func() { copyErr = gate.Copy(reader); close(done) }()
	t.Cleanup(func() {
		gate.Stop()
		_ = writer.Close()
		testwait.Receive(t, "the output gate's cleanup", done)
	})

	const sentinel = "lost-insert-reply-sentinel"
	line := []byte(`{"time":"2026-12-01T00:00:00Z","level":"INFO","msg":"lost reply test","project":"OUTP","sequence":1,"text":"` + sentinel + "\\u0000\"}\n")
	if _, err := writer.Write(line); err != nil {
		t.Fatal(err)
	}
	// An INSERT waiting on the trigger's advisory lock has already had its sequence reservation
	// answered on that connection; nothing is committed yet. Silence is armed before releasing
	// the barrier, so the test observes an actual committed row without an acknowledged INSERT.
	testwait.Eventually(t, "the gate's INSERT waits behind the advisory barrier after reserving its sequence", func() bool {
		var waiting int
		err := admin.QueryRow(testwait.Context(t), `
select count(*) from pg_locks l join pg_stat_activity a on a.pid = l.pid
where l.locktype = 'advisory' and not l.granted and a.datname = current_database()
	and a.query ilike '%insert%held_output_lines%'`).Scan(&waiting)
		return err == nil && waiting >= 1
	})
	requireRetryRows(t, admin, nil)
	outage.Silence()
	var unlocked bool
	if err := holder.QueryRow(testwait.Context(t), `select pg_advisory_unlock($1)`, heldOutputInsertBarrier).Scan(&unlocked); err != nil || !unlocked {
		t.Fatalf("release the INSERT barrier = %t, %v", unlocked, err)
	}
	released = true
	// PostgreSQL commits the waiting INSERT, while the proxy drops its reply to the gate.
	testwait.Eventually(t, "the original INSERT commits with its reply lost", func() bool {
		rows := readRetryRows(t, admin)
		return len(rows) == 1 && bytes.Equal(rows[0], line)
	})
	if strings.Contains(output.String(), sentinel) {
		t.Fatal("an undecided line was written before a public read")
	}

	gate.Observe(privacy.Read{At: time.Now(), Privacy: dispatch.Privacy{Project: "OUTP", State: dispatch.PrivacyPublic}})
	testwait.Eventually(t, "the public read writes the pending line during the store outage", func() bool {
		return strings.Contains(output.String(), string(line))
	})
	requireRetryRows(t, admin, [][]byte{line})

	// The real store answers again. The next deciding read must retire the committed copy of
	// the line already written, rather than reading it back as the queue's oldest row.
	held.current.Store(direct)
	gate.Observe(privacy.Read{At: time.Now(), Privacy: dispatch.Privacy{Project: "OUTP", State: dispatch.PrivacyPublic}})
	testwait.Eventually(t, "the recovered store retires the line the outage read already wrote", func() bool {
		if count := strings.Count(output.String(), sentinel); count > 1 {
			t.Fatalf("recovery replayed the already-written lost-reply line %d times: %q", count, output.String())
		}
		lines, size, err := direct.Stats(testwait.Context(t))
		return err == nil && lines == 0 && size == 0
	})
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the gate drains after the retired row", done)
	if copyErr != nil {
		t.Fatal(copyErr)
	}
	if count := strings.Count(output.String(), sentinel); count != 1 {
		t.Fatalf("the lost-reply line was written %d times, want once: %q", count, output.String())
	}
	requireRetryRows(t, admin, nil)
}

func readRetryRows(t *testing.T, admin *pgxpool.Pool) [][]byte {
	t.Helper()
	rows, err := admin.Query(testwait.Context(t), `select line from held_output_lines order by seq`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var lines [][]byte
	for rows.Next() {
		var line []byte
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, line)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return lines
}

func requireRetryRows(t *testing.T, admin *pgxpool.Pool, want [][]byte) {
	t.Helper()
	got := readRetryRows(t, admin)
	if len(got) != len(want) {
		t.Fatalf("held rows = %q, want %q", got, want)
	}
	for i := range want {
		if !bytes.Equal(got[i], want[i]) {
			t.Fatalf("held row %d = %q, want %q", i, got[i], want[i])
		}
	}
}
