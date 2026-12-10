package main

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/longtx"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// heldRoomSpan is how long the test's other session keeps the document's room once
// backfill-block-ids waits for it: more than 8 s, as the short-transactions recipe holds the room
// of its room-backfill-block-ids site after the waiter appears, so a wait inside the backfill's
// transaction keeps that transaction open past 5 s, and the observer covers the wait at least
// twice (longtx.CoverageInterval).
const heldRoomSpan = 8500 * time.Millisecond

// backfillLogSource names the command's log for the transaction log's reader.
const backfillLogSource = "backfill-block-ids"

// backfillLogEnd is past every line the command's log holds.
var backfillLogEnd = time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)

// `envoy-dispatch backfill-block-ids` writes the transaction log as a serving process does, and
// keeps every transaction within 5 s while another session holds the room of the document it
// stamps for more than 8 s, with the recipe's own statement. The backfill waits behind that
// holder and stores its stamp once the room is released. The command's log, read by the
// transaction log's reader (longtx.Judge) from its observer's started line to its stopped line,
// is fully covered, with at least two acknowledgements, no long transaction, no coverage line and
// nothing unresolved; the observer starts before the backfill waits and stops after the release.
// A sampler of pg_stat_activity, 50 ms apart from before the holder takes the room until the
// command answers, sees no transaction on the database open 5 s or longer.
//
// Where the command opens no observer, the reader over the command's run names its log a source
// with no observer, and the test fails saying so. Where the backfill waits for the room inside its
// transaction, the reader holds that transaction's line, written before its end, and its end line,
// and the sampler sees it open past 5 s.
func TestABackfillBehindAHeldRoomIsObservedAndOpensNoTransactionPast5s(t *testing.T) {
	// Not parallel: the command's observer writes to the process's default logger, which logtest.SetDefault replaces, and backfill-block-ids installs pmdoc's process-wide block schema.
	ctx := context.Background()
	database := storetest.Open(t)
	artifactID := seedUnstampedDocument(t, database)
	head := backfillStoredHead(t, database, artifactID)
	logs := &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewTextHandler(logs, nil))

	sample := sampleTransactionAges(t, database)
	holder := backfillTestConnection(t, database, "backfill-observer-test-holder")
	if _, err := holder.Exec(ctx, `select pg_advisory_lock(hashtext($1::text))`, artifactID); err != nil {
		t.Fatalf("hold the document's room: %v", err)
	}
	holderPID := holder.PgConn().PID()

	env := envGetter(map[string]string{
		"DATABASE_URL":    database.Pool.Config().ConnString(),
		"XDG_CONFIG_HOME": t.TempDir(),
	})
	type answer struct {
		code           int
		stdout, stderr string
		ended          time.Time
	}
	answered := make(chan answer, 1)
	begun := time.Now()
	go func() {
		var stdout, stderr bytes.Buffer
		code := runSubcommand(ctx, []string{"backfill-block-ids"}, env, &stdout, &stderr)
		answered <- answer{code: code, stdout: stdout.String(), stderr: stderr.String(), ended: time.Now()}
	}()
	waiter := testwait.Until(t, "backfill-block-ids to queue behind the held room", func() ([]uint32, bool) {
		select {
		case early := <-answered:
			t.Fatalf("backfill-block-ids answered %+v before it queued behind the held room", early)
		default:
		}
		var pids []uint32
		if err := database.Pool.QueryRow(ctx, `
			select coalesce(array_agg(pid), '{}') from pg_locks
			where locktype = 'advisory' and not granted and $1::int = any(pg_blocking_pids(pid))
		`, holderPID).Scan(&pids); err != nil {
			t.Fatalf("read the sessions queued behind the held room: %v", err)
		}
		return pids, len(pids) > 0
	})
	reached := time.Now()
	t.Logf("backends %v queued behind the room's holder %d", waiter, holderPID)
	hold := time.NewTimer(heldRoomSpan)
	defer hold.Stop()
	select {
	case early := <-answered:
		t.Fatalf("backfill-block-ids answered %+v while its document's room was held", early)
	case <-hold.C:
	}
	if _, err := holder.Exec(ctx, `select pg_advisory_unlock(hashtext($1::text))`, artifactID); err != nil {
		t.Fatalf("release the document's room: %v", err)
	}
	released := time.Now()
	result := testwait.Receive(t, "backfill-block-ids to answer once the room was released", answered)
	ages := sample()

	stamped := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(artifactID) + ` stamped=[1-9][0-9]*$`)
	if result.code != 0 || !stamped.MatchString(result.stdout) {
		t.Errorf("backfill-block-ids exited %d, stdout %q, stderr %q; want exit 0 and %s stamped", result.code, result.stdout, result.stderr, artifactID)
	}
	if after := backfillStoredHead(t, database, artifactID); after <= head {
		t.Errorf("the document's stored head is %d after the backfill; want the stamp stored past %d", after, head)
	}
	if ages.err != nil || ages.Samples == 0 || ages.Longest >= longtx.After {
		t.Errorf("pg_stat_activity, sampled %d times from before the room was held until the command answered: longest transaction %v (%s), error %v; want each under %v",
			ages.Samples, ages.Longest, ages.Backend, ages.err, longtx.After)
	}

	logged := logs.String()
	lines, err := longtx.Read(strings.NewReader(logged), backfillLogSource, time.Time{}, backfillLogEnd)
	if err != nil {
		t.Fatalf("read the command's log: %v", err)
	}
	var started, stopped []longtx.Line
	for _, line := range lines {
		switch line.Kind {
		case longtx.StartedLine:
			started = append(started, line)
		case longtx.StoppedLine:
			stopped = append(stopped, line)
		}
	}
	if len(started) != 1 || len(stopped) != 1 {
		whole := judgeBackfillLog(t, logged, begun, result.ended)
		t.Fatalf("the command's log holds %d observer started lines and %d stopped lines, want one of each; "+
			"the transaction log's reader over the command's run, %s to %s, finds gaps %+v, long transactions %+v and coverage lines %+v:\n%s",
			len(started), len(stopped), begun.Format(time.RFC3339Nano), result.ended.Format(time.RFC3339Nano),
			whole.Gaps, whole.Transactions, whole.Coverage, logged)
	}
	from, to := started[0], stopped[0]
	if from.Process != to.Process || to.Unresolved != 0 || !from.Time.Before(reached) || !to.Time.After(released) {
		t.Errorf("the observer of process %s started at %s, and that of process %s stopped at %s with %d unresolved; "+
			"want one process, started before the backfill queued (%s) and stopped after the room was released (%s), with nothing unresolved",
			from.Process, from.Time.Format(time.RFC3339Nano), to.Process, to.Time.Format(time.RFC3339Nano), to.Unresolved,
			reached.Format(time.RFC3339Nano), released.Format(time.RFC3339Nano))
	}
	verdict := judgeBackfillLog(t, logged, from.Time, to.Time)
	for _, long := range verdict.Transactions {
		t.Errorf("long transaction %s on %s, opened by %s: %s, ended %t (%s, seen %s, %d to %d ms)",
			long.Tx, long.Application, long.Path, backfillTransactionRecords(verdict, long), long.Ended, long.End, long.Seen, long.LengthMinMs, long.LengthMs)
	}
	if !verdict.Pass || len(verdict.Gaps) > 0 || len(verdict.Coverage) > 0 || verdict.Acknowledgements < 2 {
		t.Errorf("the transaction log's reader from the observer's start to its stop: pass %t, %d acknowledgements, gaps %+v, coverage lines %+v, %d long transactions; "+
			"want full coverage with at least two acknowledgements, no coverage line and no long transaction:\n%s",
			verdict.Pass, verdict.Acknowledgements, verdict.Gaps, verdict.Coverage, len(verdict.Transactions), logged)
	}
	t.Logf("observer %s from %s to %s (backfill queued at %s, room released at %s): pass %t, %d acknowledgements, %d long transactions, %d coverage lines, %d gaps, %d unresolved; "+
		"pg_stat_activity sampled %d times, longest transaction %v (%s)",
		from.Process, from.Time.Format(time.RFC3339Nano), to.Time.Format(time.RFC3339Nano), reached.Format(time.RFC3339Nano), released.Format(time.RFC3339Nano),
		verdict.Pass, verdict.Acknowledgements, len(verdict.Transactions), len(verdict.Coverage), len(verdict.Gaps), to.Unresolved,
		ages.Samples, ages.Longest, ages.Backend)
}

// judgeBackfillLog is the transaction log's reader's verdict on the command's log over [from, to].
func judgeBackfillLog(t *testing.T, logged string, from, to time.Time) longtx.Verdict {
	t.Helper()
	verdict, err := longtx.Judge([]longtx.Log{{Source: backfillLogSource, Reader: strings.NewReader(logged)}}, from, to, nil)
	if err != nil {
		t.Fatalf("judge the command's log: %v", err)
	}
	return verdict
}

// backfillTransactionRecords is each record of long that verdict holds in its span, by kind, time
// and age or length, in the order written.
func backfillTransactionRecords(verdict longtx.Verdict, long longtx.Transaction) string {
	var records []string
	for _, record := range verdict.Records {
		if record.Tx != long.Tx || record.Process != long.Process {
			continue
		}
		switch record.Kind {
		case longtx.OpenLine:
			records = append(records, fmt.Sprintf("open line at %s, age %d ms", record.Time.Format(time.RFC3339Nano), record.AgeMs))
		case longtx.EndLine:
			records = append(records, fmt.Sprintf("end line at %s, length %d ms", record.Time.Format(time.RFC3339Nano), record.LengthMs))
		}
	}
	return strings.Join(records, ", then ")
}

// seedUnstampedDocument stores BACKFILL-1's notes, a document whose one paragraph carries no block
// id, as a release before block ids wrote it: backfill-block-ids owes it a stamp, which it stores
// under the document's room lock. Its version holds every update it has and it owes no
// settlement, so the room's load arms none, and the stamp's store is the backfill's one write
// that waits for the room. It returns the document's id.
func seedUnstampedDocument(t *testing.T, database *store.Store) string {
	t.Helper()
	ctx := context.Background()
	const markdown = "Unstamped.\n"
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('BACKFILL', 'Backfill', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank)
			values ('BACKFILL-1', 'BACKFILL', 1, 'Backfill', '{"kind":"user","id":"alice"}', 'U')`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed the document's issue: %v", err)
		}
	}
	var artifactID string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('BACKFILL-1', 'BACKFILL', 'notes', 'notes.md', 'doc', '{"kind":"user","id":"alice"}')
		returning id::text
	`).Scan(&artifactID); err != nil {
		t.Fatalf("create the document: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 1, $2, '[{"kind":"user","id":"alice"}]')
	`, artifactID, markdown); err != nil {
		t.Fatalf("create version 1: %v", err)
	}
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("parse the document: %v", err)
	}
	withoutBlockIDs(tree)
	if repairs := pmdoc.BlockIDRepairCount(tree); repairs == 0 {
		t.Fatal("the seeded document owes no block id; want its paragraph without one")
	}
	document := crdt.New()
	fragment := document.GetXmlFragment("prosemirror")
	if err := document.TransactE(func(txn *crdt.Transaction) error { return pmdoc.Update(txn, fragment, tree) }); err != nil {
		t.Fatalf("write the document: %v", err)
	}
	if _, err := docs.NewPgVersioned(database).AppendUpdate(ctx, artifactID, crdt.EncodeStateAsUpdateV1(document, nil)); err != nil {
		t.Fatalf("store the document: %v", err)
	}
	for _, statement := range []string{
		`update artifact_versions set doc_update_version = (select max(version) from doc_updates where artifact_id = $1)
			where artifact_id = $1 and number = 1`,
		`delete from doc_settlements_pending where artifact_id = $1`,
	} {
		if _, err := database.Pool.Exec(ctx, statement, artifactID); err != nil {
			t.Fatalf("leave the document owing no settlement: %v", err)
		}
	}
	return artifactID
}

// withoutBlockIDs clears the block id of node and of every node under it.
func withoutBlockIDs(node *pmdoc.Node) {
	node.Attrs.BlockID = pmdoc.Attr[string]{}
	for _, child := range node.Children {
		withoutBlockIDs(child)
	}
}

// backfillStoredHead is the version of the document's latest stored update.
func backfillStoredHead(t *testing.T, database *store.Store, artifactID string) int64 {
	t.Helper()
	var head int64
	if err := database.Pool.QueryRow(context.Background(),
		`select coalesce(max(version), 0) from doc_updates where artifact_id = $1`, artifactID).Scan(&head); err != nil {
		t.Fatalf("read the document's stored head: %v", err)
	}
	return head
}

// backfillTestConnection is a connection of the test's own to database, named application, closed
// when the test ends.
func backfillTestConnection(t *testing.T, database *store.Store, application string) *pgx.Conn {
	t.Helper()
	config := database.Pool.Config().ConnConfig.Copy()
	config.RuntimeParams["application_name"] = application
	conn, err := pgx.ConnectConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open the %s connection: %v", application, err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// transactionAges is what a sampler of pg_stat_activity saw: the longest transaction open on the
// database, with its backend, and how many samples it took.
type transactionAges struct {
	Longest time.Duration
	Backend string
	Samples int
	err     error
}

// sampleTransactionAges samples every transaction open on database, other than its own reads,
// 50 ms apart on a connection of its own, until the function it returns is called, which answers
// what it saw. The test's end stops it too.
func sampleTransactionAges(t *testing.T, database *store.Store) func() transactionAges {
	t.Helper()
	conn := backfillTestConnection(t, database, "backfill-observer-test-sampler")
	stopped, ended := make(chan struct{}), make(chan transactionAges, 1)
	go func() {
		var ages transactionAges
		tick := time.NewTicker(50 * time.Millisecond)
		defer tick.Stop()
		for {
			if err := sampleTransactions(conn, &ages); err != nil && ages.err == nil {
				ages.err = err
			}
			select {
			case <-stopped:
				ended <- ages
				return
			case <-tick.C:
			}
		}
	}()
	stop := sync.OnceValue(func() transactionAges {
		close(stopped)
		return testwait.Receive(t, "the transaction sampler to stop", ended)
	})
	t.Cleanup(func() { stop() })
	return stop
}

// sampleTransactions reads every transaction open on conn's database but its own read into ages.
func sampleTransactions(conn *pgx.Conn, ages *transactionAges) error {
	rows, err := conn.Query(context.Background(), `
		select pid, coalesce(application_name, ''), coalesce(state, ''), coalesce(query, ''), clock_timestamp() - xact_start
		from pg_stat_activity
		where datname = current_database() and backend_type = 'client backend' and pid <> pg_backend_pid()
			and xact_start is not null
	`)
	if err != nil {
		return fmt.Errorf("sample pg_stat_activity: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var pid int32
		var application, state, query string
		var age time.Duration
		if err := rows.Scan(&pid, &application, &state, &query, &age); err != nil {
			return fmt.Errorf("read a sample of pg_stat_activity: %w", err)
		}
		if age > ages.Longest {
			ages.Longest = age
			ages.Backend = fmt.Sprintf("pid %d, application %q, %s, %q", pid, application, state, query)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("sample pg_stat_activity: %w", err)
	}
	ages.Samples++
	return nil
}
