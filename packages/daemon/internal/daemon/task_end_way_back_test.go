package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// firstAttemptVersion is the store migration that adds the outbox's first-attempt column. Its way
// back parks each queued task end, which the release before cannot read, and its roll-forward puts
// each back.
const firstAttemptVersion = 20270101215502

// parkedTaskEndWarning begins the warning the way back of the first-attempt column raises for each
// task end it parks.
const parkedTaskEndWarning = "parked task-finished notice row "

// runFirstAttemptWayBack runs the way back of the first-attempt column as an operator runs it, the
// last paragraph of the migration's header (migrations.WayBack), on a connection of its own in the
// simple protocol psql uses, and gives every notice and warning it raised.
func runFirstAttemptWayBack(t *testing.T, pool *store.Pool) []string {
	t.Helper()
	back, err := migrations.WayBack(firstAttemptVersion)
	if err != nil {
		t.Fatal(err)
	}
	config := pool.Config().ConnConfig.Copy()
	var said []string
	config.OnNotice = func(_ *pgconn.PgConn, notice *pgconn.Notice) { said = append(said, notice.Message) }
	connection, err := pgx.ConnectConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = connection.Close(context.Background()) }()
	if _, err := connection.Exec(t.Context(), back, pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("run the way back of the first-attempt column: %v", err)
	}
	return said
}

func parkedWarnings(said []string) []string {
	var parked []string
	for _, line := range said {
		if strings.HasPrefix(line, parkedTaskEndWarning) {
			parked = append(parked, line)
		}
	}
	return parked
}

// rollForwardOverFirstAttempt rolls forward over that way back as a daemon of this release does at
// its boot: it applies what the store lacks, the first-attempt migration alone, and then runs the
// boot step that puts back the task ends the way back parked. It gives what that step logged.
func rollForwardOverFirstAttempt(t *testing.T, pool *store.Pool) string {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	if applied, err := pool.PG().Migrate(t.Context(), all); err != nil || applied != 1 {
		t.Fatalf("roll forward: %d migrations (%v), want the first-attempt migration alone", applied, err)
	}
	logged, err := bootOverParkedTaskEnds(t.Context(), pool)
	if err != nil {
		t.Fatalf("the boot step after the roll-forward: %v", err)
	}
	return logged
}

// bootOverParkedTaskEnds runs the boot step that puts back the parked task ends
// (restoreParkedTaskEnds), as a daemon's boot runs it after its migrations, and gives what it
// logged.
func bootOverParkedTaskEnds(ctx context.Context, pool *store.Pool) (string, error) {
	var logs bytes.Buffer
	err := restoreParkedTaskEnds(ctx, pool, slog.New(slog.NewTextHandler(&logs, nil)))
	return logs.String(), err
}

func restoredLines(logged string) []string {
	var restored []string
	for line := range strings.Lines(logged) {
		if strings.Contains(line, parkedTaskEndRestoredLine) {
			restored = append(restored, strings.TrimSpace(line))
		}
	}
	return restored
}

// servesProjectOf makes pool serve the project of issue, the key prefix of its issues, as a daemon's
// pool serves the Dispatch project key it runs (cfg.Project), which is the key prefix of that
// project's issues. A boot puts back only the parked rows of its pool's project
// (store.RestoreParkedTaskEndsAtBoot), so a rig whose pool served another project, such as
// testpg.Project, would put back nothing at its roll-forward.
func servesProjectOf(pool *store.Pool, issue string) {
	project, _, _ := strings.Cut(issue, "-")
	pool.UseProject(project)
}

// outboxRowWhole reads the outbox row id as one JSON object of every column it stores, its
// generated project aside, or "" where the outbox holds no such row.
func outboxRowWhole(t *testing.T, pool *store.Pool, id int64) string {
	t.Helper()
	var whole string
	err := pool.QueryRow(t.Context(), `select (to_jsonb(o) - 'project')::text from outbox o where id = $1`, id).Scan(&whole)
	if errors.Is(err, pgx.ErrNoRows) {
		return ""
	}
	if err != nil {
		t.Fatalf("read the outbox row %d: %v", id, err)
	}
	return whole
}

// parkedRowWhole reads the row id that the way back parked as outboxRowWhole reads an outbox row,
// without project, which the parking table keeps as a plain copy of outbox's generated column, or ""
// where no parking table, or no row of it, holds it.
func parkedRowWhole(t *testing.T, pool *store.Pool, id int64) string {
	t.Helper()
	var exists bool
	if err := pool.QueryRow(t.Context(), `select to_regclass('outbox_task_finished_parked') is not null`).Scan(&exists); err != nil {
		t.Fatalf("read whether the parking table exists: %v", err)
	}
	if !exists {
		return ""
	}
	var whole string
	err := pool.QueryRow(t.Context(), `select (to_jsonb(p) - 'project')::text from outbox_task_finished_parked p where id = $1`, id).Scan(&whole)
	if errors.Is(err, pgx.ErrNoRows) {
		return ""
	}
	if err != nil {
		t.Fatalf("read the parked row %d: %v", id, err)
	}
	return whole
}

// writtenTaskEndIDs reads the ids of every task-finished row of issue that the outbox was given since
// recordOutboxWrites, each once: a row the roll-forward puts back is written again under its own id.
func writtenTaskEndIDs(t *testing.T, pool *store.Pool, issue string) []int64 {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select distinct id from outbox_written
		where issue = $1 and kind = $2 and payload->>'kind' = $3 order by id`, issue, string(record.OutboxKindNotice), taskFinishedKind)
	if err != nil {
		t.Fatalf("read the task-finished rows written for %s: %v", issue, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatalf("read the task-finished rows written for %s: %v", issue, err)
	}
	return ids
}

// taskEndMarkSpent reads whether the mark of a task end (source dispatch-task-finished) is spent.
func taskEndMarkSpent(t *testing.T, pool *store.Pool, records record.Store, mark string) bool {
	t.Helper()
	spent, err := store.ReadOnly(t.Context(), pool, "read the mark of a task end", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		return records.Processed(ctx, tx, "dispatch-task-finished", mark)
	})
	if err != nil {
		t.Fatalf("read the mark %s: %v", mark, err)
	}
	return spent
}

// TestAnEndQueuedAtTheWayBackArrivesAfterTheRollForwardBesideTheNewEndOfItsRestoredSlot queues a
// done end of the check task, whose first send the listener refuses, so its row holds an attempt
// and its first attempt, and the architect is owed the key and bytes of that send. The way back of
// the first-attempt column runs. While the release before runs, Dispatch removes the task, restores
// it, and the restored task runs to a new pass: a second done end of the same slot, under a new
// attempt. The release before tells no task end. At the roll-forward the daemon's read of Dispatch
// shows the new pass alone. The architect receives both ends once: the first, which the daemon
// recorded before the way back, under the key and bytes of its first send, and the new one under a
// key of its own. A stale read of the first end and a read of the new end again then queue nothing
// more. A way back that deleted the first end's row and unspent its mark loses the first end here,
// since no read after the roll-forward shows it; a way back that parked the row and unspent its
// mark tells it twice at the stale read.
func TestAnEndQueuedAtTheWayBackArrivesAfterTheRollForwardBesideTheNewEndOfItsRestoredSlot(t *testing.T) {
	t.Parallel()
	d := newArchitectDelivery(t, 14)
	servesProjectOf(d.pool, d.issue.Key)
	issue := d.issue.Key
	first := restoredSlotRead(d.issue, 11, restoredSlotFinished)
	second := restoredSlotRerun(d.issue, 14, true)
	// Each mark is spelled out, not built the way the daemon builds it (settledEndMark): the slot
	// key, then the attempt whose pass stands.
	firstMark := issue + "/done/" + restoredSlotKey + "/run-check"
	secondMark := issue + "/done/" + restoredSlotKey + "/run-check-again"

	d.read(first, first.Revision)
	queued := d.rows()
	if len(queued) != 1 || queued[0].TaskFinished == nil || queued[0].TaskFinished.Mark != firstMark || d.pending() != 1 ||
		!taskEndMarkSpent(t, d.pool, d.records, firstMark) {
		t.Fatalf("the first done end wrote %+v with %d queued, want one notice under the spent mark %s", queued, d.pending(), firstMark)
	}
	ids := writtenTaskEndIDs(t, d.pool, issue)
	if len(ids) != 1 {
		t.Fatalf("the first done end wrote the rows %v, want one", ids)
	}
	id := ids[0]
	var createdAt time.Time
	if err := d.pool.QueryRow(t.Context(), `select created_at from outbox where id = $1`, id).Scan(&createdAt); err != nil {
		t.Fatalf("read when the first end's row was queued: %v", err)
	}
	firstKey := record.OutboxPublishKey(id, createdAt)
	d.listener.refuseFirstOf(d.topic, noticeSummary(record.TaskFinishedNotice, issue), 1)
	d.clock = time.Now().UTC()
	d.run("for the first end's first send")
	refused := d.listener.refusedOn(d.topic)
	if accepted := d.listener.acceptedOn(d.topic); len(refused) != 1 || len(accepted) != 0 || refused[0].DedupeKey != firstKey {
		t.Fatalf("the first send was refused as %+v and accepted as %+v, want one refused send under %s", refused, accepted, firstKey)
	}
	var attempted bool
	if err := d.pool.QueryRow(t.Context(), `select attempts = 1 and first_attempt_at is not null from outbox where id = $1`,
		id).Scan(&attempted); err != nil || !attempted {
		t.Fatalf("after its refused send the first end's row records attempted=%t (%v), want one attempt and its first attempt", attempted, err)
	}
	before := outboxRowWhole(t, d.pool, id)

	warned := parkedWarnings(runFirstAttemptWayBack(t, d.pool))
	want := fmt.Sprintf("%s%d of %s: task check ended done, under mark %s, which stays spent; the release before cannot read it",
		parkedTaskEndWarning, id, issue, firstMark)
	if len(warned) != 1 || !strings.HasPrefix(warned[0], want) {
		t.Errorf("the way back warned %q, want one warning that begins %q", warned, want)
	}
	if parked := parkedRowWhole(t, d.pool, id); d.pending() != 0 || parked != before {
		t.Errorf("after the way back %d task ends are queued and the parked row reads %s, want none queued and the row parked whole as %s",
			d.pending(), parked, before)
	}
	if !taskEndMarkSpent(t, d.pool, d.records, firstMark) {
		t.Errorf("after the way back the first end's mark %s is unspent, want it spent: the end is parked, not lost", firstMark)
	}

	// The release before runs while Dispatch removes the task, restores it and the restored task
	// passes; that release tells no task end, so the daemon reads none of it until the roll-forward
	// and the boot step that follows it.
	logged := restoredLines(rollForwardOverFirstAttempt(t, d.pool))
	if len(logged) != 1 || !strings.Contains(logged[0], fmt.Sprintf("row=%d issue=%s task=check ended=done mark=%s", id, issue, firstMark)) {
		t.Errorf("the boot after the roll-forward logged %q, want one line that puts back the row %d of %s, task check, ended done, mark %s",
			logged, id, issue, firstMark)
	}
	if back := outboxRowWhole(t, d.pool, id); back != before {
		t.Errorf("the boot after the roll-forward put the first end's row back as %q, want it as it was parked, %s", back, before)
	}
	if parked := parkedRowWhole(t, d.pool, id); parked != "" {
		t.Errorf("after the boot the parking table still holds %s, want the table dropped", parked)
	}

	d.read(second, second.Revision)
	d.read(second, second.Revision)
	// A notice of the architect waits behind its earlier row while that row is due (the outbox's
	// recheck of a notice behind another), so each run is on a later clock.
	deliver := func(what string) {
		t.Helper()
		for range 3 {
			if now := time.Now().UTC(); now.After(d.clock) {
				d.clock = now
			}
			d.clock = d.clock.Add(fault.BackoffMost + time.Second)
			d.run(what)
		}
	}
	deliver("after the roll-forward")
	received := func() map[string]listenerPublish {
		t.Helper()
		byMark := map[string]listenerPublish{}
		for _, published := range d.listener.acceptedOn(d.topic) {
			var notice record.Notice
			if err := json.Unmarshal([]byte(published.Payload), &notice); err != nil {
				t.Fatal(err)
			}
			if notice.TaskFinished == nil {
				t.Fatalf("the architect received %+v, want task ends alone", notice)
			}
			if _, twice := byMark[notice.TaskFinished.Mark]; twice {
				t.Fatalf("the architect received the end under %s twice: %+v", notice.TaskFinished.Mark, d.listener.acceptedOn(d.topic))
			}
			byMark[notice.TaskFinished.Mark] = published
		}
		return byMark
	}
	got := received()
	if len(got) != 2 || got[firstMark].DedupeKey != firstKey || got[firstMark].Payload != refused[0].Payload ||
		got[secondMark].DedupeKey == "" || got[secondMark].DedupeKey == firstKey {
		t.Fatalf("after the roll-forward the architect received %+v, want the end under %s once with the key %s and the bytes of its first send %s, and the end under %s once under a key of its own",
			d.listener.acceptedOn(d.topic), firstMark, firstKey, refused[0].Payload, secondMark)
	}

	d.read(first, first.Revision)
	d.read(second, second.Revision)
	deliver("after the replays")
	if written := writtenTaskEndIDs(t, d.pool, issue); len(received()) != 2 || d.pending() != 0 || len(written) != 2 || written[0] != id {
		t.Fatalf("after the replays the architect received %+v with %d task ends waiting and the rows %v written, want the two ends received, none waiting and two rows, the first the row %d put back",
			d.listener.acceptedOn(d.topic), d.pending(), written, id)
	}
	if !taskEndMarkSpent(t, d.pool, d.records, secondMark) {
		t.Fatalf("the new end's mark %s is unspent after it was told", secondMark)
	}
}

// queuedFirstEnd queues the done end of the check task in a delivery rig, still undelivered, and
// gives its row's id.
func queuedFirstEnd(t *testing.T, d *architectDelivery) int64 {
	t.Helper()
	first := restoredSlotRead(d.issue, 11, restoredSlotFinished)
	d.read(first, first.Revision)
	ids := writtenTaskEndIDs(t, d.pool, d.issue.Key)
	if len(ids) != 1 || d.pending() != 1 {
		t.Fatalf("the done end wrote the rows %v with %d queued, want one row queued", ids, d.pending())
	}
	return ids[0]
}

// deliverOnLaterClocks runs the outbox twice, each time past the longest backoff.
func deliverOnLaterClocks(d *architectDelivery, what string) {
	d.t.Helper()
	for range 2 {
		if now := time.Now().UTC(); now.After(d.clock) {
			d.clock = now
		}
		d.clock = d.clock.Add(fault.BackoffMost + time.Second)
		d.run(what)
	}
}

// TestABootThatFollowsNoRollbackFindsNoParkedTaskEndAndChangesNothing boots over a store that no way
// back parked a task end in, as every boot does that follows no such rollback. The boot step finds
// no parking table, logs nothing and leaves the queued end's row as it was.
func TestABootThatFollowsNoRollbackFindsNoParkedTaskEndAndChangesNothing(t *testing.T) {
	t.Parallel()
	d := newArchitectDelivery(t, 14)
	id := queuedFirstEnd(t, d)
	before := outboxRowWhole(t, d.pool, id)
	logged, err := bootOverParkedTaskEnds(t.Context(), d.pool)
	if err != nil || logged != "" {
		t.Fatalf("a boot with no parking table logged %q (%v), want nothing", logged, err)
	}
	if after := outboxRowWhole(t, d.pool, id); after != before || d.pending() != 1 || parkedRowWhole(t, d.pool, id) != "" {
		t.Fatalf("a boot with no parking table left the row as %s with %d queued, want it as it was, %s, and one queued", after, d.pending(), before)
	}
}

// TestAParkedTaskEndWhoseIssueIsGoneComesBackWithoutStoppingTheBootAndRunsAsAnyEndOfAGoneIssue
// parks a task end whose issue the store no longer records by the time the daemon rolls forward:
// the row names an issue key that no issue holds. The boot step puts it back as any parked row and
// boots. Beside it the outbox holds the same end in an ordinary row, which no rollback parked, of
// another issue key that no issue holds. After the same runs of the outbox the two rows are in the
// same state, queued or finished, with the same attempts and the same last error, and no one is
// told: the row the boot put back takes the path of any task end that has no architect.
func TestAParkedTaskEndWhoseIssueIsGoneComesBackWithoutStoppingTheBootAndRunsAsAnyEndOfAGoneIssue(t *testing.T) {
	t.Parallel()
	d := newArchitectDelivery(t, 14)
	servesProjectOf(d.pool, d.issue.Key)
	id := queuedFirstEnd(t, d)
	if warned := parkedWarnings(runFirstAttemptWayBack(t, d.pool)); len(warned) != 1 {
		t.Fatalf("the way back warned %q, want the end parked", warned)
	}
	const gone, plain = "LEGION-990001", "LEGION-990002"
	for _, key := range []string{gone, plain} {
		var recorded bool
		if err := d.pool.QueryRow(t.Context(), `select exists (select 1 from issues where key = $1)`, key).Scan(&recorded); err != nil || recorded {
			t.Fatalf("the issue %s is recorded=%t (%v), want it absent: the case's premise", key, recorded, err)
		}
	}
	if _, err := d.pool.Exec(t.Context(), `update outbox_task_finished_parked set issue = $2 where id = $1`, id, gone); err != nil {
		t.Fatalf("name the gone issue %s on the parked row: %v", gone, err)
	}
	logged := restoredLines(rollForwardOverFirstAttempt(t, d.pool))
	if len(logged) != 1 || !strings.Contains(logged[0], fmt.Sprintf("row=%d issue=%s task=check ended=done", id, gone)) {
		t.Errorf("the boot logged %q, want one line that puts back the row %d of the gone issue %s", logged, id, gone)
	}
	var back string
	var payload []byte
	if err := d.pool.QueryRow(t.Context(), `select issue, payload from outbox where id = $1`, id).Scan(&back, &payload); err != nil || back != gone {
		t.Fatalf("after the boot the row %d names %q (%v), want it back in the outbox under %s", id, back, err, gone)
	}
	decoded, err := record.DecodeOutboxPayload(record.OutboxRow{ID: id, Kind: record.OutboxKindNotice, Issue: gone, Payload: payload})
	end, ok := decoded.(record.Notice)
	if err != nil || !ok || end.TaskFinished == nil {
		t.Fatalf("the row %d put back reads as %+v (%v), want a task end", id, decoded, err)
	}
	var ordinary int64
	if err := store.Transact(t.Context(), d.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		ordinary, err = d.records.EnqueueID(ctx, tx, mustOutboxRow(t, plain, end, d.clock))
		return err
	}); err != nil {
		t.Fatalf("queue the same end in an ordinary row of the gone issue %s: %v", plain, err)
	}
	untouched := endRowState(t, d.pool, ordinary, plain)
	deliverOnLaterClocks(d, "over the ends of gone issues")
	restored, unparked := endRowState(t, d.pool, id, gone), endRowState(t, d.pool, ordinary, plain)
	t.Logf("after the same runs the row %d the boot put back is %s; the ordinary row %d is %s", id, restored, ordinary, unparked)
	if unparked == untouched {
		t.Fatalf("the outbox's runs left the ordinary row %d as it was queued, %s, want it run: a pair of rows no run took compares nothing", ordinary, untouched)
	}
	if restored != unparked {
		t.Fatalf("after the outbox ran, the row %d the boot put back is %s, want it as the ordinary row %d of a gone issue is: %s", id, restored, ordinary, unparked)
	}
	if accepted := d.listener.acceptedOn(d.topic); len(accepted) != 0 {
		t.Fatalf("the end of a gone issue reached the architect of %s as %+v, want no one told", d.issue.Key, accepted)
	}
}

// endRowState reads what the outbox's runs left of the row id of issue: finished, or queued with
// its attempts and its last error, which names the issue's key as <issue> and the row's id as <row>
// so that the rows of two issues compare.
func endRowState(t *testing.T, pool *store.Pool, id int64, issue string) string {
	t.Helper()
	var attempts int
	var lastError string
	err := pool.QueryRow(t.Context(), `select attempts, last_error from outbox where id = $1`, id).Scan(&attempts, &lastError)
	if errors.Is(err, pgx.ErrNoRows) {
		return "finished"
	}
	if err != nil {
		t.Fatalf("read the outbox row %d: %v", id, err)
	}
	shown := strings.NewReplacer(issue, "<issue>", fmt.Sprintf("notice row %d:", id), "notice row <row>:").Replace(lastError)
	return fmt.Sprintf("queued after %d attempts, last error %q", attempts, shown)
}

// The projects of the second daemon's pool and of the write that holds its barrier while both boot
// steps start, beside the rig's project (the key prefix of its issue, servesProjectOf).
const (
	secondBootProject  = "OTHER"
	heldBarrierProject = "THIRD"
)

// TestConcurrentRestoresAtTheBootsOfDaemonsOfTwoProjectsPutAParkedTaskEndBackOnce rolls forward
// over a parked end and runs the boot step of two daemons at once, each on a pool of its own over
// the one database: one daemon of the rig's project and one of another, since two daemons of one
// project do not boot together (the second waits on the first's hold of the project and then
// stops). A write of a third project holds that project's exclusive tree barrier while both boot
// steps start. Each boot step finds the parking table and waits on that write: its restore takes
// its own project's barrier, which also takes legion.apply_fact, one lock for the whole database
// (legion_take_exclusive). Once the write ends, the two restores take that lock one after the
// other. The restore of the rig's project puts the row back and drops the table, whichever goes
// first; the restore of the other project puts nothing back, and keeps the table if it goes first,
// since the row there is not its own, or finds the table gone if it goes second. Both boot, one
// logs the row, the row reads as it was parked, and the architect takes the end once; a daemon
// that boots later, and a stale read of the end, queue nothing more.
func TestConcurrentRestoresAtTheBootsOfDaemonsOfTwoProjectsPutAParkedTaskEndBackOnce(t *testing.T) {
	t.Parallel()
	d := newArchitectDelivery(t, 14)
	servesProjectOf(d.pool, d.issue.Key)
	id := queuedFirstEnd(t, d)
	before := outboxRowWhole(t, d.pool, id)
	if warned := parkedWarnings(runFirstAttemptWayBack(t, d.pool)); len(warned) != 1 {
		t.Fatalf("the way back warned %q, want the end parked", warned)
	}
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	if applied, err := d.pool.PG().Migrate(t.Context(), all); err != nil || applied != 1 {
		t.Fatalf("roll forward: %d migrations (%v), want the first-attempt migration alone", applied, err)
	}
	raw, err := pgxpool.NewWithConfig(t.Context(), d.pool.Config().Copy())
	if err != nil {
		t.Fatalf("open the second daemon's pool: %v", err)
	}
	second := store.NewPool(raw)
	t.Cleanup(second.Close)
	second.UseProject(secondBootProject)

	holder, err := pgx.ConnectConfig(t.Context(), d.pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Close(context.Background()) }()
	write, err := holder.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = write.Rollback(context.Background()) }()
	if err := treelock.HoldExclusiveForTests(t.Context(), write, heldBarrierProject); err != nil {
		t.Fatal(err)
	}
	var writer int32
	if err := write.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&writer); err != nil {
		t.Fatal(err)
	}

	type booted struct {
		logged string
		err    error
	}
	boots := make(chan booted, 2)
	for _, pool := range []*store.Pool{d.pool, second} {
		go func() {
			logged, err := bootOverParkedTaskEnds(t.Context(), pool)
			boots <- booted{logged, err}
		}()
	}
	waiting := testwait.Until(t, "both restores to wait on the third project's write, or one to return", func() (int, bool) {
		var n int
		if err := d.pool.QueryRow(t.Context(), `select count(*) from pg_stat_activity where datname = current_database()
			and $1::int = any(pg_blocking_pids(pid)) and query like '%legion_take_exclusive%'`, writer).Scan(&n); err != nil {
			t.Fatalf("read the restores that wait on the third project's write: %v", err)
		}
		return n, n == 2 || len(boots) != 0
	})
	if returned := len(boots); returned != 0 || waiting != 2 {
		t.Fatalf("while a write of a third project held its barrier, %d restores waited on it and %d returned, want both waiting on it: each restore's barrier takes the lock of the whole database, legion.apply_fact",
			waiting, returned)
	}
	if err := write.Rollback(t.Context()); err != nil {
		t.Fatalf("end the third project's write: %v", err)
	}
	var restored []string
	var errs []error
	for range 2 {
		boot := testwait.Receive(t, "a restore after the third project's write ended", boots)
		restored = append(restored, restoredLines(boot.logged)...)
		if boot.err != nil {
			errs = append(errs, boot.err)
		}
	}
	if len(errs) != 0 || len(restored) != 1 || !strings.Contains(restored[0], fmt.Sprintf("row=%d ", id)) {
		t.Errorf("two restores at once gave the errors %v and logged %q, want both booted and the row %d put back once", errs, restored, id)
	}
	if back, parked := outboxRowWhole(t, d.pool, id), parkedRowWhole(t, d.pool, id); back != before || parked != "" {
		t.Errorf("after two restores at once the row reads %q and the parking table holds %q, want the row as it was parked, %s, and the table dropped", back, parked, before)
	}
	deliverOnLaterClocks(d, "after two restores at once")
	if accepted := d.listener.acceptedOn(d.topic); len(accepted) != 1 || d.pending() != 0 {
		t.Fatalf("after two restores at once the architect received %+v with %d waiting, want the end once", accepted, d.pending())
	}

	later, err := bootOverParkedTaskEnds(t.Context(), d.pool)
	if lines := restoredLines(later); err != nil || len(lines) != 0 {
		t.Errorf("a later boot logged %q (%v), want nothing put back", lines, err)
	}
	first := restoredSlotRead(d.issue, 11, restoredSlotFinished)
	d.read(first, first.Revision)
	deliverOnLaterClocks(d, "after a later boot and a stale read")
	if accepted, written := d.listener.acceptedOn(d.topic), writtenTaskEndIDs(t, d.pool, d.issue.Key); len(accepted) != 1 || d.pending() != 0 || len(written) != 1 {
		t.Fatalf("after a later boot and a stale read the architect received %+v with %d waiting and the rows %v written, want the end once and one row",
			accepted, d.pending(), written)
	}
}
