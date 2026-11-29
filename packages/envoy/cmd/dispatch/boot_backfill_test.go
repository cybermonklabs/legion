package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The lines the boot's run of the backfill logs, as a reader of the process's output matches them:
// the done line is the one lib-tree.sh's tree_backfill_end waits for. They are written out rather
// than built from main.go's bootBackfillDoneLine and bootBackfillSkippedLine, so a change of either
// line's text fails here before it breaks that wait.
const (
	bootBackfillDoneMatch    = `msg="dispatch: boot backfill done"`
	bootBackfillSkippedMatch = `msg="dispatch: boot backfill skipped"`
)

// bootBackfillOutcome is what one call of runBootBackfill did: whether it called the run, whether
// it called what follows a done line (R26's step at a boot), and every line it logged.
// runBootBackfill answers its caller nothing, so no outcome can stop the process.
type bootBackfillOutcome struct {
	ran      bool
	followed bool
	lines    []string
}

// holding is every line of the outcome that holds part.
func (o bootBackfillOutcome) holding(part string) []string {
	var held []string
	for _, line := range o.lines {
		if strings.Contains(line, part) {
			held = append(held, line)
		}
	}
	return held
}

// callBootBackfill calls runBootBackfill with record and a run that answers ran, logging through
// the handler the process logs through, and answers what it did.
func callBootBackfill(t *testing.T, record func(context.Context) error, ran error) bootBackfillOutcome {
	t.Helper()
	var logged bytes.Buffer
	outcome := bootBackfillOutcome{}
	runBootBackfill(context.Background(), slog.New(slog.NewTextHandler(&logged, nil)), record,
		func(context.Context) error {
			outcome.ran = true
			return ran
		}, func(context.Context) { outcome.followed = true })
	for line := range strings.Lines(logged.String()) {
		outcome.lines = append(outcome.lines, strings.TrimRight(line, "\n"))
	}
	t.Logf("logged:\n%s", logged.String())
	return outcome
}

// projectMovedCount is the count of project-moved rows the done line names, or "no count".
var projectMovedCount = regexp.MustCompile(` project_moved=(\d+)\b`)

// The boot's run of the backfill logs what each outcome of the backfill was and answers its caller
// nothing, so the process serves on whatever the backfill answered. The record and the run
// are the test's own, in place of the record of the horizon and the passes. The function's type
// holds no result (reflect.TypeOf(runBootBackfill).NumOut() is 0): a call statement drops whatever
// a call answers, so the calls below could not tell a function that hands its caller the run's
// error, and the test reads the type itself, else it prints `the boot backfill returned <the
// result types> to its caller, which would stop the process`.
//
// The record succeeds in the first four calls. A run with no error logs the done line. A run whose
// error joins two failures, each graphstore.ErrProjectMoved, as Backfill answers rows whose node the
// store holds in another project, logs the done line and the count 2 beside it, as a finding (the
// line's finding attribute). A run that fails otherwise logs its error and no done line, and so
// does a run that answers two project-moved errors joined again with another, the shape Backfill
// answers where a pass fails after project-moved rows (errors.Join(moved, err)), which errors.Is
// alone would read as project-moved. In the fifth call the record fails: the function logs that
// error, calls no run and logs no done line. In the sixth the record ends at its bound, as an error
// that wraps context.DeadlineExceeded and names the oldest writer of the event log, backend pid
// 4242, open 31 s: the function logs the skip line with that pid and that age, calls no run and
// logs no done line.
//
// The shapes the second and the fourth runs answer are graphcensus.Backfill's own
// (backfillOverProjectMovedRows): over a store that holds two rows whose node it holds in another
// project, Backfill answers two errors joined, each wrapping graphstore.ErrProjectMoved, and once a
// pass after the one that leaves those rows fails, it answers that join joined again with the
// pass's error.
func TestTheBootBackfillRunLogsItsOutcome(t *testing.T) {
	if boot := reflect.TypeOf(runBootBackfill); boot.NumOut() != 0 {
		results := make([]string, boot.NumOut())
		for index := range results {
			results[index] = boot.Out(index).String()
		}
		t.Errorf("the boot backfill returned %s to its caller, which would stop the process", strings.Join(results, ", "))
	}
	moved := func(row int) error {
		return fmt.Errorf("write graph node issue/CORE-%d in project CORE, which the store holds in KEY: %w", row, graphstore.ErrProjectMoved)
	}
	other := errors.New("read the comments that name no node: connection reset by peer")
	recorded := func(context.Context) error { return nil }
	doneGoesWithFollow := func(outcome bootBackfillOutcome) {
		t.Helper()
		if done := len(outcome.holding(bootBackfillDoneMatch)) == 1; outcome.followed != done {
			t.Errorf("the boot backfill called what follows a done line %v, and logged a done line %v: the two go together", outcome.followed, done)
		}
	}

	succeeded := callBootBackfill(t, recorded, nil)
	doneGoesWithFollow(succeeded)
	if !succeeded.ran || len(succeeded.holding(bootBackfillDoneMatch)) != 1 {
		t.Errorf("the boot backfill logged no done line after a run that succeeded")
	}

	movedRows := callBootBackfill(t, recorded, errors.Join(moved(1), moved(2)))
	doneGoesWithFollow(movedRows)
	if done := movedRows.holding(bootBackfillDoneMatch); len(done) != 1 {
		t.Errorf("the boot backfill logged no done line after a run that left 2 project-moved rows")
	} else if count := projectMovedCount.FindStringSubmatch(done[0]); count == nil || count[1] != "2" {
		n := "no count"
		if count != nil {
			n = count[1]
		}
		t.Errorf("the boot backfill logged the count %s, want 2", n)
	} else if !strings.Contains(done[0], " finding=") {
		t.Errorf("the boot backfill logged the count %s with no finding beside it, want 2 as a finding: %s", count[1], done[0])
	}

	failed := callBootBackfill(t, recorded, other)
	doneGoesWithFollow(failed)
	if len(failed.holding(bootBackfillDoneMatch)) != 0 {
		t.Errorf("the boot backfill logged a done line after a run that failed")
	}
	if len(failed.holding(other.Error())) != 1 {
		t.Errorf("the boot backfill logged no line naming the error of a run that failed")
	}

	failedBeside := callBootBackfill(t, recorded, errors.Join(errors.Join(moved(1), moved(2)), other))
	doneGoesWithFollow(failedBeside)
	if len(failedBeside.holding(bootBackfillDoneMatch)) != 0 {
		t.Errorf("the boot backfill logged a done line after a run that failed beside 2 project-moved rows")
	}
	if len(failedBeside.holding(other.Error())) != 1 {
		t.Errorf("the boot backfill logged no line naming the error of a run that failed beside 2 project-moved rows")
	}

	refused := errors.New("record the event log's horizon the backfill began at: connection refused")
	unrecorded := callBootBackfill(t, func(context.Context) error { return refused }, nil)
	doneGoesWithFollow(unrecorded)
	if unrecorded.ran {
		t.Errorf("the boot backfill ran its passes after its record of the horizon failed")
	}
	if len(unrecorded.holding(bootBackfillDoneMatch)) != 0 {
		t.Errorf("the boot backfill logged a done line after its record of the horizon failed")
	}
	if len(unrecorded.holding(refused.Error())) != 1 {
		t.Errorf("the boot backfill logged no line naming the error of its record of the horizon")
	}

	bound := fmt.Errorf("record the event log's horizon the backfill began at: %w", &graphcensus.HorizonBoundError{Pid: 4242, Age: 31 * time.Second})
	if !errors.Is(bound, context.DeadlineExceeded) {
		t.Fatalf("the record's error at its bound, %v, wraps no context.DeadlineExceeded, so this call proves nothing", bound)
	}
	skipped := callBootBackfill(t, func(context.Context) error { return bound }, nil)
	doneGoesWithFollow(skipped)
	if skip := skipped.holding(bootBackfillSkippedMatch); len(skip) != 1 || !strings.Contains(skip[0], " pid=4242 ") || !strings.Contains(skip[0], " age=31s") {
		t.Errorf("the boot backfill logged no skip after its record of the horizon reached its bound")
	}
	if skipped.ran {
		t.Errorf("the boot backfill ran its passes after its record of the horizon reached its bound")
	}
	if len(skipped.holding(bootBackfillDoneMatch)) != 0 {
		t.Errorf("the boot backfill logged a done line after its record of the horizon reached its bound")
	}

	movedBackfill, besideBackfill := backfillOverProjectMovedRows(t)
	t.Logf("graphcensus.Backfill over two project-moved rows answered %q; once a later pass failed, %q", movedBackfill, besideBackfill)
	if count, only := graphcensus.OnlyProjectMoved(movedBackfill); !only || count != 2 {
		t.Errorf("graphcensus.Backfill answered %v over two rows whose node the store holds in another project, want two errors joined, each wrapping graphstore.ErrProjectMoved", movedBackfill)
	}
	if !movedJoinedWithAnother(besideBackfill) {
		t.Errorf("graphcensus.Backfill answered %v where a later pass failed after two project-moved rows, want errors.Join(moved, err): the two project-moved errors joined, joined again with that pass's error", besideBackfill)
	}
}

// backfillOverProjectMovedRows is what graphcensus.Backfill answers over a store of its own that
// holds two rows whose node it holds in another project - the documents a-md and c-md of ORPH-1,
// in project ORPH, whose nodes stand gone in project ELSEWHERE, as graphcensus'
// TestTheBackfillRunsEveryPassPastARowWhoseNodeStandsInAnotherProject seeds one - and then what it
// answers over the same store once a pass after the object pass fails: the Keep pass, whose table,
// decision_keeps, the test renames first.
func backfillOverProjectMovedRows(t *testing.T) (moved, failedBeside error) {
	t.Helper()
	database := storetest.Open(t)
	ctx := context.Background()
	alice := model.Actor{Kind: "user", ID: "alice"}
	at := time.Now().UTC().Add(-time.Hour)
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			insert into projects (key, name, default_assignee) values ('ORPH', 'Orphans', 'alice'), ('ELSEWHERE', 'Elsewhere', 'alice');
			insert into issues (key, project_key, number, title, created_by, rank)
			values ('ORPH-1', 'ORPH', 1, 'One', '{"kind":"user","id":"alice"}', 'U')
		`); err != nil {
			return err
		}
		if err := graphstore.Write(ctx, tx, []graphstore.Node{graphstore.IssueNode("ORPH-1", "ORPH", alice, at)}, nil); err != nil {
			return err
		}
		for _, slug := range []string{"a-md", "c-md"} {
			elsewhere := graphstore.ArtifactNode("ORPH-1/"+slug, "ELSEWHERE", "", alice, at)
			if err := graphstore.Write(ctx, tx, []graphstore.Node{elsewhere}, nil); err != nil {
				return err
			}
			elsewhere.State, elsewhere.MadeAt = graphstore.StateGone, at.Add(time.Minute)
			if err := graphstore.Write(ctx, tx, []graphstore.Node{elsewhere}, nil); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ('ORPH-1', 'ORPH', 'a-md', 'A', 'doc', '{"kind":"user","id":"alice"}'),
			       ('ORPH-1', 'ORPH', 'c-md', 'C', 'doc', '{"kind":"user","id":"alice"}')
		`)
		return err
	}); err != nil {
		t.Fatalf("seed two rows whose node the store holds in another project: %v", err)
	}
	_, moved = graphcensus.Backfill(ctx, database, io.Discard)
	if _, err := database.Pool.Exec(ctx, `alter table decision_keeps rename to decision_keeps_set_aside`); err != nil {
		t.Fatalf("set aside the table the Keep pass reads: %v", err)
	}
	_, failedBeside = graphcensus.Backfill(ctx, database, io.Discard)
	return moved, failedBeside
}

// movedJoinedWithAnother reports whether err is errors.Join(moved, other): a join of two errors,
// the first two errors joined, each wrapping graphstore.ErrProjectMoved, and the second none.
func movedJoinedWithAnother(err error) bool {
	joined, ok := err.(interface{ Unwrap() []error })
	if !ok || len(joined.Unwrap()) != 2 {
		return false
	}
	members := joined.Unwrap()
	count, only := graphcensus.OnlyProjectMoved(members[0])
	return only && count == 2 && !errors.Is(members[1], graphstore.ErrProjectMoved)
}

// A prepared transaction holds no backend, so the read of the oldest writer of the event log
// answers it with pid 0 and the time it was prepared (events.OldestEventWriter's second arm, as
// events.StallHolderSQL reports one). The skip line built from the record's error at its bound over
// that answer names the writer a prepared transaction, pid 0, and its age. No test database of this
// repository can hold a prepared transaction (its max_prepared_transactions is 0), so the answer is
// the test's own, turned into the record's error as the record turns it (NewHorizonBoundError).
func TestTheBootSkipLogsAPreparedWriterAsPidZero(t *testing.T) {
	now := time.Date(2026, 11, 20, 9, 30, 0, 0, time.UTC)
	prepared := now.Add(-47 * time.Second)
	bound := graphcensus.NewHorizonBoundError(0, prepared, now)
	if !errors.Is(bound, context.DeadlineExceeded) {
		t.Fatalf("the record's error at its bound, %v, wraps no context.DeadlineExceeded", bound)
	}
	skipped := callBootBackfill(t, func(context.Context) error { return bound }, nil)
	skip := skipped.holding(bootBackfillSkippedMatch)
	if len(skip) != 1 {
		t.Fatalf("the boot backfill logged no skip after its record of the horizon reached its bound over a prepared transaction")
	}
	for _, want := range []string{` writer="prepared transaction"`, " pid=0 ", " age=47s"} {
		if !strings.Contains(skip[0], want) {
			t.Errorf("the skip line over a prepared transaction prepared 47 s ago holds no %q: %s", want, skip[0])
		}
	}
	if skipped.ran || len(skipped.holding(bootBackfillDoneMatch)) != 0 {
		t.Errorf("the boot backfill ran its passes or logged a done line after its record of the horizon reached its bound")
	}
}

// bootBackfillSigningKey is the one cookie key every process of the readiness test takes, as every
// process of a deployment does, so no process waits out a live window of the one before it
// (processes.Register).
const bootBackfillSigningKey = "boot-backfill-key"

// No pod's readiness waits for the boot's backfill. A process booted with its passes held
// (DISPATCH_TEST_HOLD_BOOT_BACKFILL) is healthy, serves a write of a project and an issue, holds the
// horizon its boot recorded before the passes in graph_backfill_horizon, the row of this build's
// marking rule (refs.BlockIndexMarkingRule, the table's key), and logs no done line. A process
// booted without the hold over the same database logs the done line once its passes end.
//
// Then the bound of the record. With a transaction of the test's own holding an event insert open,
// a third process whose bound is 2 s (DISPATCH_TEST_BOOT_BACKFILL_HORIZON_WAIT) logs the skip,
// naming the test's backend pid, before its listening line, becomes healthy, and logs no done line.
// The test ends its transaction only once that process is healthy.
func TestTheBootBackfillHoldsNoPodsReadiness(t *testing.T) {
	database := storetest.Open(t)
	databaseURL := database.Pool.Config().ConnString()
	ctx := context.Background()
	var started time.Time
	if err := database.Pool.QueryRow(ctx, `select now()`).Scan(&started); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	held := startDispatchProcessWith(t, databaseURL, dispatchOptions{SigningKey: bootBackfillSigningKey,
		Env: map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_HOLD_BOOT_BACKFILL": "1"}})
	held.waitHealthy(t)
	held.call(t, http.MethodGet, "/healthz", "", http.StatusOK)
	key, _ := held.createIssue(t)
	var recorded bool
	if err := database.Pool.QueryRow(ctx, `
		select exists (select 1 from graph_backfill_horizon where marking_rule = $2 and recorded_at >= $1)
	`, started, refs.BlockIndexMarkingRule).Scan(&recorded); err != nil {
		t.Fatalf("read graph_backfill_horizon: %v", err)
	}
	if !recorded {
		t.Fatalf("the boot recorded no backfill horizon of rule %d before its passes:\n%s", refs.BlockIndexMarkingRule, held.Output.String())
	}
	if done := held.logLines(bootBackfillDoneMatch); len(done) > 0 {
		t.Fatalf("the boot backfill ended while its passes were held: %s", done[0])
	}
	stopProcess(t, held)

	unheld := startDispatchProcessWith(t, databaseURL, dispatchOptions{SigningKey: bootBackfillSigningKey,
		Env: map[string]string{"DISPATCH_TEST_HOOKS": "1"}})
	unheld.waitHealthy(t)
	for deadline := time.Now().Add(300 * time.Second); !unheld.logged(bootBackfillDoneMatch); {
		select {
		case <-unheld.Exited:
			if !unheld.logged(bootBackfillDoneMatch) {
				t.Fatalf("the boot backfill logged no done line within 300 s: the process exited:\n%s", unheld.Output.String())
			}
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("the boot backfill logged no done line within 300 s:\n%s", unheld.Output.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Logf("the process without the hold: %s", unheld.logLines(bootBackfillDoneMatch)[0])
	// Its issue room step takes that run as its first backfill and runs none of its own, so the boot
	// runs the backfill once. The step's two lines are written out, as the backfill's own are above
	// (docs' issueRoomStepBootBackfillLine and issueRoomStepBackfillLine).
	unheld.waitForLog(t, 60*time.Second, `msg="dispatch: the issue room step takes this boot's run of the backfill as its first"`)
	if own := unheld.logLines(`msg="dispatch: the issue room step runs the backfill"`); len(own) > 0 {
		t.Fatalf("the issue room step ran a backfill of its own after the boot's run logged done, so the boot ran the backfill twice: %s", own[0])
	}
	stopProcess(t, unheld)

	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open the test's own connection: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	writer, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the test's writer of the event log: %v", err)
	}
	t.Cleanup(func() { _ = writer.Rollback(context.Background()) })
	var pid int32
	if err := writer.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("read the writer's backend pid: %v", err)
	}
	if _, err := writer.Exec(ctx, `
		insert into events (issue_key, seq, type, actor, payload, notify, published_at)
		values ($1, (select coalesce(max(seq), 0) + 1 from events where issue_key = $1), 'issue.updated',
			'{"kind":"system","id":"boot-backfill-test"}', '{}'::jsonb, false, now())
	`, key); err != nil {
		t.Fatalf("insert an event of %s and hold it open: %v", key, err)
	}

	bounded := startDispatchProcessWith(t, databaseURL, dispatchOptions{SigningKey: bootBackfillSigningKey,
		Env: map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_BOOT_BACKFILL_HORIZON_WAIT": "2s"}})
	bounded.waitHealthy(t)
	output := bounded.Output.String()
	skip := strings.Index(output, bootBackfillSkippedMatch)
	if skip < 0 {
		t.Fatalf("the boot logged no skip of the backfill while a writer of the event log stayed open past the bound:\n%s", output)
	}
	line, _, _ := strings.Cut(output[skip:], "\n")
	if named := regexp.MustCompile(` pid=(\d+)\b`).FindStringSubmatch(line); named == nil || named[1] != strconv.Itoa(int(pid)) {
		got := "none"
		if named != nil {
			got = named[1]
		}
		t.Fatalf("the boot's skip names pid %s, want %d: %s", got, pid, line)
	}
	t.Logf("the process bounded at 2 s, beside the test's writer of the event log, backend pid %d: %s", pid, line)
	if listening := strings.Index(output, bounded.listeningLine()); listening < skip {
		t.Fatalf("the boot logged its skip of the backfill after its listening line, so the bound held its readiness:\n%s", output)
	}
	if done := bounded.logLines(bootBackfillDoneMatch); len(done) > 0 {
		t.Fatalf("the boot backfill ended while a writer of the event log stayed open: %s", done[0])
	}
	if err := writer.Rollback(ctx); err != nil {
		t.Fatalf("end the test's writer of the event log: %v", err)
	}
}
