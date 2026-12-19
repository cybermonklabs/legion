package main

import (
	"bytes"
	"context"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// meaningFillRow is the meaning vector fill's progress row as these tests write it and read it, by
// statements of their own, apart from the store's read the command prints.
type meaningFillRow struct {
	Done, Paused, RequiresBackup bool
	BackupRef                    *string
	Kind, ID                     string
}

func (row meaningFillRow) String() string {
	backupRef := "null"
	if row.BackupRef != nil {
		backupRef = fmt.Sprintf("%q", *row.BackupRef)
	}
	return fmt.Sprintf("done=%t paused=%t requires_backup=%t backup_ref=%s kind=%q id=%q",
		row.Done, row.Paused, row.RequiresBackup, backupRef, row.Kind, row.ID)
}

// awaitingBackup is the row production holds while the fill waits for its backup: paused,
// requiring a backup, and recording none.
var awaitingBackup = meaningFillRow{Paused: true, RequiresBackup: true}

type meaningFillRun struct {
	code           int
	stdout, stderr string
}

func (run meaningFillRun) String() string {
	return fmt.Sprintf("exit %d, stdout %q, stderr %q", run.code, run.stdout, run.stderr)
}

func runMeaningFill(ctx context.Context, env settingValues, args ...string) meaningFillRun {
	var stdout, stderr bytes.Buffer
	code := runSubcommand(ctx, append([]string{"meaning-fill"}, args...), env, &stdout, &stderr)
	return meaningFillRun{code: code, stdout: stdout.String(), stderr: stderr.String()}
}

// meaningFillRig is a migrated database of its own and `envoy-dispatch meaning-fill` pointed at it
// through the command table the binary dispatches on.
type meaningFillRig struct {
	t        *testing.T
	ctx      context.Context
	database *store.Store
	env      settingValues
}

func newMeaningFillRig(t *testing.T) meaningFillRig {
	t.Helper()
	database := storetest.Open(t)
	return meaningFillRig{t: t, ctx: testwait.Context(t), database: database,
		env: envGetter(map[string]string{"DATABASE_URL": database.Pool.Config().ConnString()})}
}

func (rig meaningFillRig) run(args ...string) meaningFillRun {
	rig.t.Helper()
	return runMeaningFill(rig.ctx, rig.env, args...)
}

func (rig meaningFillRig) set(row meaningFillRow) {
	rig.t.Helper()
	if _, err := rig.database.Pool.Exec(rig.ctx,
		`update meaning_vectors_fill set done = $1, paused = $2, requires_backup = $3, backup_ref = $4, kind = $5, id = $6`,
		row.Done, row.Paused, row.RequiresBackup, row.BackupRef, row.Kind, row.ID); err != nil {
		rig.t.Fatalf("set the fill's progress row to %v: %v", row, err)
	}
}

func (rig meaningFillRig) read() meaningFillRow {
	rig.t.Helper()
	var row meaningFillRow
	if err := rig.database.Pool.QueryRow(rig.ctx,
		`select done, paused, requires_backup, backup_ref, kind, id from meaning_vectors_fill`).
		Scan(&row.Done, &row.Paused, &row.RequiresBackup, &row.BackupRef, &row.Kind, &row.ID); err != nil {
		rig.t.Fatalf("read the fill's progress row: %v", err)
	}
	return row
}

func (rig meaningFillRig) expect(what string, want meaningFillRow) {
	rig.t.Helper()
	if got := rig.read(); got.String() != want.String() {
		rig.t.Fatalf("after %s the row reads %v, want %v", what, got, want)
	}
}

func (rig meaningFillRig) expectRefused(what string, run meaningFillRun, found meaningFillRow, words ...string) {
	rig.t.Helper()
	if run.code != 1 || !strings.Contains(run.stderr, "refused: ") {
		rig.t.Fatalf("%s: %v, want exit 1 and a refusal", what, run)
	}
	for _, word := range words {
		if !strings.Contains(run.stderr, word) {
			rig.t.Errorf("%s: the refusal %q does not say %q", what, run.stderr, word)
		}
	}
	rig.expect(what, found)
}

func (rig meaningFillRig) expectChanged(what string, run meaningFillRun, from, to meaningFillRow) {
	rig.t.Helper()
	if run.code != 0 || !strings.Contains(run.stdout, "meaning-fill: before "+from.String()+"\n") ||
		!strings.Contains(run.stdout, "meaning-fill: after "+to.String()+"\n") {
		rig.t.Fatalf("%s: %v, want exit 0 with the row before as %v and after as %v", what, run, from, to)
	}
	rig.expect(what, to)
}

// `meaning-fill` and `meaning-fill status` print the row and one sentence that names the state and
// the next step, and write nothing. An operation, a flag or an argument it does not take, a
// missing DATABASE_URL and a missing progress row exit 2; the control for each is the status read
// that exits 0 in the same test, and the pause that takes no flag.
func TestMeaningFillStatusSaysWhereTheFillStandsAndWritesNothing(t *testing.T) {
	t.Parallel()
	rig := newMeaningFillRig(t)
	for _, state := range []struct {
		name     string
		row      meaningFillRow
		sentence string
		not      string
	}{
		{"production's row, paused for its backup", awaitingBackup, "resume --backup-ref '<backup identifier and time>'", ""},
		{"a fill paused after its first start", meaningFillRow{Paused: true, RequiresBackup: true,
			BackupRef: new("snapshot-1 at 2026-12-19T01:00:00Z"), Kind: "issue", ID: "ACME-7"},
			"The fill is paused; `envoy-dispatch meaning-fill resume` resumes it", "--backup-ref"},
		{"a running fill", meaningFillRow{RequiresBackup: true, BackupRef: new("snapshot-1"), Kind: "comment_block", ID: "c-1#2"},
			"The fill is running", ""},
		{"a fill done", meaningFillRow{Done: true}, "The fill is done, and each partition's first graph build runs", ""},
		{"a fill done and paused", meaningFillRow{Done: true, Paused: true}, "The fill is done and paused", "--backup-ref"},
	} {
		rig.set(state.row)
		for _, args := range [][]string{nil, {"status"}} {
			run := rig.run(args...)
			if run.code != 0 || !strings.Contains(run.stdout, "meaning-fill: "+state.row.String()+"\n") ||
				!strings.Contains(run.stdout, state.sentence) || (state.not != "" && strings.Contains(run.stdout, state.not)) {
				t.Errorf("meaning-fill %v on %s: %v, want exit 0, the row %v and a sentence holding %q and not %q",
					args, state.name, run, state.row, state.sentence, state.not)
			}
			rig.expect(fmt.Sprintf("meaning-fill %v on %s", args, state.name), state.row)
		}
	}

	running := meaningFillRow{RequiresBackup: true, BackupRef: new("snapshot-1")}
	rig.set(running)
	for _, args := range [][]string{{"frobnicate"}, {"status", "extra"}, {"pause", "--backup-ref", "snapshot-2"}, {"--backup-ref", "snapshot-2"}} {
		if run := rig.run(args...); run.code != 2 || !strings.Contains(run.stderr, "usage: envoy-dispatch meaning-fill") {
			t.Errorf("meaning-fill %v: %v, want exit 2 and the usage", args, run)
		}
		rig.expect(fmt.Sprintf("meaning-fill %v", args), running)
	}
	if run := runMeaningFill(rig.ctx, envGetter(nil), "status"); run.code != 2 || !strings.Contains(run.stderr, "DATABASE_URL is required") {
		t.Errorf("meaning-fill status with no DATABASE_URL: %v, want exit 2 naming DATABASE_URL", run)
	}
	paused := running
	paused.Paused = true
	rig.expectChanged("meaning-fill pause, the control of pause --backup-ref", rig.run("pause"), running, paused)

	if _, err := rig.database.Pool.Exec(rig.ctx, `delete from meaning_vectors_fill`); err != nil {
		t.Fatal(err)
	}
	if run := rig.run("status"); run.code != 2 || !strings.Contains(run.stderr, "progress row") {
		t.Errorf("meaning-fill status with no progress row: %v, want exit 2 naming the progress row", run)
	}
}

// From production's row, `resume --backup-ref` records the reference and unpauses the fill, and
// prints the row before and after.
func TestMeaningFillResumeRecordsTheBackupAndUnpauses(t *testing.T) {
	t.Parallel()
	rig := newMeaningFillRig(t)
	rig.set(awaitingBackup)
	const reference = "snapshot-1 at 2026-12-19T01:00:00Z"
	started := awaitingBackup
	started.Paused, started.BackupRef = false, new(reference)
	run := rig.run("resume", "--backup-ref", reference)
	rig.expectChanged("resume --backup-ref from production's row", run, awaitingBackup, started)
	if !strings.Contains(run.stdout, "The fill is running") {
		t.Errorf("resume --backup-ref from production's row: stdout %q does not say the fill is running", run.stdout)
	}
}

// Either form of resume refuses a fill that is not paused and writes nothing. The control: the
// same command succeeds once the one column that differs, paused, is true.
func TestMeaningFillResumeRefusesAFillThatIsNotPaused(t *testing.T) {
	t.Parallel()
	rig := newMeaningFillRig(t)
	for _, running := range []meaningFillRow{
		{RequiresBackup: false},
		{RequiresBackup: true, BackupRef: new("first"), Kind: "issue", ID: "ACME-7"},
	} {
		for _, args := range [][]string{{"resume", "--backup-ref", "second"}, {"resume"}} {
			rig.set(running)
			rig.expectRefused(fmt.Sprintf("meaning-fill %v on the running row %v", args, running), rig.run(args...), running, "already running")
		}
	}
	done := meaningFillRow{Done: true}
	rig.set(done)
	rig.expectRefused("meaning-fill resume on a fill done and not paused", rig.run("resume"), done, "nothing to resume")

	paused := meaningFillRow{Paused: true}
	started := meaningFillRow{BackupRef: new("second")}
	rig.set(paused)
	rig.expectChanged("the control, resume --backup-ref on the same row paused", rig.run("resume", "--backup-ref", "second"), paused, started)
	rig.set(paused)
	rig.expectChanged("the control, resume on the same row paused", rig.run("resume"), paused, meaningFillRow{})
}

// `resume --backup-ref` never overwrites a recorded reference, not even with the same value: it
// refuses, names the reference it found and the next step, and the reference is unchanged. The
// control: the same command succeeds from production's row, which differs only in recording none.
func TestMeaningFillResumeNeverOverwritesARecordedBackup(t *testing.T) {
	t.Parallel()
	rig := newMeaningFillRig(t)
	recorded := meaningFillRow{Paused: true, RequiresBackup: true, BackupRef: new("first")}
	for _, value := range []string{"second", "first"} {
		rig.set(recorded)
		rig.expectRefused(fmt.Sprintf("resume --backup-ref %q on a row that records \"first\"", value),
			rig.run("resume", "--backup-ref", value), recorded, `("first")`, "with no --backup-ref")
	}
	rig.set(awaitingBackup)
	started := awaitingBackup
	started.Paused, started.BackupRef = false, new("second")
	rig.expectChanged("the control, resume --backup-ref from production's row", rig.run("resume", "--backup-ref", "second"), awaitingBackup, started)
}

// `resume` with no `--backup-ref` refuses a row that requires a backup and records none, naming the
// first start, and writes nothing. The control: it succeeds once a reference is recorded, which is
// the resume after a pause, and on a row that requires no backup.
func TestMeaningFillResumeWithNoBackupRefNeedsARecordedBackup(t *testing.T) {
	t.Parallel()
	rig := newMeaningFillRig(t)
	rig.set(awaitingBackup)
	rig.expectRefused("resume with no --backup-ref on production's row", rig.run("resume"), awaitingBackup,
		"requires a backup and carries no reference", "resume --backup-ref")

	started := awaitingBackup
	started.Paused, started.BackupRef = false, new("snapshot-1")
	rig.expectChanged("the first start", rig.run("resume", "--backup-ref", "snapshot-1"), awaitingBackup, started)
	paused := started
	paused.Paused = true
	rig.expectChanged("the pause", rig.run("pause"), started, paused)
	rig.expectChanged("the control, resume with no --backup-ref after the pause", rig.run("resume"), paused, started)

	none := meaningFillRow{Paused: true, Kind: "document_block", ID: "d-1#4"}
	resumed := none
	resumed.Paused = false
	rig.set(none)
	rig.expectChanged("resume with no --backup-ref on a row that requires no backup", rig.run("resume"), none, resumed)
}

// `pause` pauses a running fill, keeps its reference and its cursor, prints the row before and
// after, and refuses nothing: a second pause succeeds too.
func TestMeaningFillPausePausesARunningFill(t *testing.T) {
	t.Parallel()
	rig := newMeaningFillRig(t)
	running := meaningFillRow{RequiresBackup: true, BackupRef: new("snapshot-1"), Kind: "issue", ID: "ACME-7"}
	paused := running
	paused.Paused = true
	rig.set(running)
	run := rig.run("pause")
	rig.expectChanged("pause on a running fill", run, running, paused)
	if !strings.Contains(run.stdout, "`envoy-dispatch meaning-fill resume` resumes it") {
		t.Errorf("pause on a running fill: stdout %q does not name the resume", run.stdout)
	}
	rig.expectChanged("pause on a paused fill", rig.run("pause"), paused, paused)
}

// A blank `--backup-ref`, the empty one among them, is refused before the command reads or writes
// the row: it answers while another transaction holds the row's lock. The control: under the same
// lock the same command with a reference has its own backend queue behind it, so a command that
// reached the row could not have answered, and it succeeds once the lock is let go.
func TestMeaningFillRefusesABlankBackupRefBeforeAnyWrite(t *testing.T) {
	t.Parallel()
	rig := newMeaningFillRig(t)
	ctx := rig.ctx
	rig.set(awaitingBackup)
	holder, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if _, err := holder.Exec(ctx, `select 1 from meaning_vectors_fill where singleton for update`); err != nil {
		t.Fatal(err)
	}
	for _, blank := range []string{"", " ", "\t \n"} {
		var run meaningFillRun
		testwait.Returns(t, fmt.Sprintf("resume --backup-ref %q to answer while the row is locked", blank), func() {
			run = runMeaningFill(ctx, rig.env, "resume", "--backup-ref", blank)
		})
		rig.expectRefused(fmt.Sprintf("resume --backup-ref %q", blank), run, awaitingBackup, "--backup-ref", "nothing but spaces")
		if run.stdout != "" {
			t.Errorf("resume --backup-ref %q printed %q, want no row, since it read none", blank, run.stdout)
		}
	}

	// The control's connections carry an application name of their own, so the wait below watches
	// the control's backend and no other session.
	const application = "meaning-fill-control"
	controlURL, err := url.Parse(rig.database.Pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	query := controlURL.Query()
	query.Set("application_name", application)
	controlURL.RawQuery = query.Encode()
	answered := make(chan meaningFillRun, 1)
	go func() {
		answered <- runMeaningFill(ctx, envGetter(map[string]string{"DATABASE_URL": controlURL.String()}), "resume", "--backup-ref", "snapshot-1")
	}()
	testwait.Until(t, "the control's backend to queue behind the row's lock", func() ([]uint32, bool) {
		select {
		case run := <-answered:
			t.Fatalf("the control answered while the row was locked, so it never reached the row: %v", run)
		default:
		}
		rows, err := rig.database.Pool.Query(ctx,
			`select pid from pg_stat_activity where datname = current_database() and application_name = $1`, application)
		if err != nil {
			t.Fatal(err)
		}
		pids, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
		if err != nil {
			t.Fatal(err)
		}
		for _, pid := range pids {
			queued, err := storetest.QueuedBehind(ctx, holder, pid)
			if err != nil {
				t.Fatal(err)
			}
			if queued {
				return pids, true
			}
		}
		return pids, false
	})
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	started := awaitingBackup
	started.Paused, started.BackupRef = false, new("snapshot-1")
	rig.expectChanged("the control, resume --backup-ref once the lock is let go", testwait.Receive(t, "the control to answer", answered), awaitingBackup, started)
}
