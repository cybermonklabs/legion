package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// meaningFillUsage is what `envoy-dispatch meaning-fill` prints for -h and after a usage error, so
// the one place its operations are explained is the command itself.
const meaningFillUsage = `usage: envoy-dispatch meaning-fill [status]
       envoy-dispatch meaning-fill resume [--backup-ref <backup identifier and time>]
       envoy-dispatch meaning-fill pause

Reads or changes the meaning vector fill's progress row, public.meaning_vectors_fill, in the
database DATABASE_URL names. It migrates nothing and writes no other row.

  status    (the default) prints the row's done, paused, requires_backup and backup_ref, and the
            cursor's kind and id, with one sentence that says what state the fill is in and what
            the next step is.
  resume --backup-ref <backup identifier and time>
            the first start: records the backup the fill starts after and unpauses the fill, in
            one statement. Refused unless the fill is paused and records no backup: a recorded
            reference is never overwritten, not even by the same value. --backup-ref is given
            once, and its value may not start with "-", which reads as a flag.
  resume    the resume after a pause: unpauses a fill that records a backup or requires none.
            Refused when the fill requires a backup and records none.
  pause     pauses the paced fill and each partition's first graph build. A batch stops at its
            next boundary; a concurrent index build already sent runs to its end.

resume and pause lock the row first, so they wait for a fill batch under way to commit. They print
the row before and after the change, and a refusal by the row prints the row it found.

Exit 0 when the read or the change was made; 1 when resume was refused, naming the state it found
and the next step, or a blank --backup-ref, with nothing written; 2 when it could not run (an
operation, flag or argument it does not take, no DATABASE_URL, a database it could not reach, or
no progress row).
`

// meaningFill is `envoy-dispatch meaning-fill`, the operator's route to the meaning vector fill's
// progress row: its read, the first start that records a backup, the resume after a pause, and the
// pause (store.ReadMeaningVectorsFill, RecordBackupAndResumeMeaningVectorsFill,
// ResumeMeaningVectorsFill and PauseMeaningVectorsFill, which hold the rules). It migrates nothing:
// the row it reads and writes is the deployment's own, read from DATABASE_URL.
func meaningFill(ctx context.Context, args []string, databaseURL string, out, errOut io.Writer) int {
	operation := "status"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		operation, args = args[0], args[1:]
	}
	if operation != "status" && operation != "resume" && operation != "pause" {
		fmt.Fprintf(errOut, "meaning-fill: unknown operation %q; the operations are status, resume and pause\n\n%s", operation, meaningFillUsage)
		return 2
	}
	flags := flag.NewFlagSet("meaning-fill "+operation, flag.ContinueOnError)
	flags.SetOutput(errOut)
	flags.Usage = func() { fmt.Fprint(errOut, meaningFillUsage) }
	var backupRef backupRefFlag
	if operation == "resume" {
		flags.Var(&backupRef, "backup-ref", "the backup the fill starts after: its identifier and time")
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(errOut, "meaning-fill %s: unexpected argument %q\n\n%s", operation, flags.Arg(0), meaningFillUsage)
		return 2
	}
	// A --backup-ref given empty is a first start with a blank reference, which the store refuses,
	// and never the resume after a pause.
	recordBackup := backupRef.given
	if strings.TrimSpace(databaseURL) == "" {
		fmt.Fprintln(errOut, "meaning-fill: DATABASE_URL is required")
		return 2
	}
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		fmt.Fprintf(errOut, "meaning-fill: open the database: %v\n", err)
		return 2
	}
	defer database.Pool.Close()

	if operation == "status" {
		row, err := database.ReadMeaningVectorsFill(ctx)
		if err != nil {
			fmt.Fprintf(errOut, "meaning-fill: %s\n", meaningFillFailure(err))
			return 2
		}
		writeMeaningFillRow(out, "", row)
		fmt.Fprintf(out, "meaning-fill: %s\n", meaningFillState(row))
		return 0
	}
	var change store.MeaningVectorsFillChange
	switch {
	case operation == "pause":
		change, err = database.PauseMeaningVectorsFill(ctx)
	case recordBackup:
		change, err = database.RecordBackupAndResumeMeaningVectorsFill(ctx, backupRef.value)
	default:
		change, err = database.ResumeMeaningVectorsFill(ctx)
	}
	if refusal := meaningFillRefusal(change.Before, backupRef.value, err); refusal != "" {
		if !errors.Is(err, store.ErrMeaningVectorsFillBackupRefBlank) {
			writeMeaningFillRow(out, "found ", change.Before)
		}
		fmt.Fprintf(errOut, "meaning-fill %s: refused: %s\n", operation, refusal)
		return 1
	}
	if err != nil {
		fmt.Fprintf(errOut, "meaning-fill %s: %s\n", operation, meaningFillFailure(err))
		return 2
	}
	writeMeaningFillRow(out, "before ", change.Before)
	writeMeaningFillRow(out, "after ", change.After)
	fmt.Fprintf(out, "meaning-fill: %s\n", meaningFillState(change.After))
	return 0
}

// backupRefFlag is --backup-ref. Go's flag package takes the argument after a flag as its value even
// when it starts with "-", so `resume --backup-ref -h` would record "-h" as the backup and start the
// fill; a value that starts with "-" is refused as a usage error instead, and so is a second
// --backup-ref, which would otherwise replace the first without a word.
type backupRefFlag struct {
	value string
	given bool
}

func (f *backupRefFlag) String() string { return f.value }

func (f *backupRefFlag) Set(value string) error {
	switch {
	case f.given:
		return errors.New("--backup-ref is given more than once; give it once")
	case strings.HasPrefix(value, "-"):
		return errors.New(`the value starts with "-", which reads as a flag; give the backup's identifier and time`)
	}
	f.value, f.given = value, true
	return nil
}

// meaningFillFirstStart is the next step of a fill that requires a backup and records none.
const meaningFillFirstStart = "take a backup, then record it and start the fill with " +
	"`envoy-dispatch meaning-fill resume --backup-ref '<backup identifier and time>'`"

// meaningFillRefusal is what an operator reads of a refusal of resume: the state the command found
// and the next step. It is empty for an error that is no refusal.
func meaningFillRefusal(found store.MeaningVectorsFillRow, backupRef string, err error) string {
	carries := ""
	if found.BackupRef != "" {
		carries = fmt.Sprintf("; it carries the backup reference %q, which is never overwritten", found.BackupRef)
	}
	switch {
	case errors.Is(err, store.ErrMeaningVectorsFillBackupRefBlank):
		return fmt.Sprintf("--backup-ref %q is empty or holds only spaces; give the backup's identifier and the time it was taken", backupRef)
	case errors.Is(err, store.ErrMeaningVectorsFillNotPaused) && found.Done:
		return "the fill is done and not paused, so there is nothing to resume" + carries
	case errors.Is(err, store.ErrMeaningVectorsFillNotPaused):
		return "the fill is already running; `envoy-dispatch meaning-fill pause` pauses it" + carries
	case errors.Is(err, store.ErrMeaningVectorsFillBackupRecorded):
		return fmt.Sprintf("the fill already carries a backup reference (%q), which is never overwritten; "+
			"resume it with `envoy-dispatch meaning-fill resume`, with no --backup-ref", found.BackupRef)
	case errors.Is(err, store.ErrMeaningVectorsFillBackupRequired):
		return "the fill requires a backup and carries no reference; " + meaningFillFirstStart
	}
	return ""
}

// meaningFillFailure is what an operator reads of an error that stopped the command. A progress
// row or table that is gone is named once, with its cause, rather than through the store's wraps,
// which also serve the server's fill.
func meaningFillFailure(err error) string {
	if !errors.Is(err, store.ErrMeaningVectorsFillProgressGone) {
		return err.Error()
	}
	cause := err.Error()
	var pgErr *pgconn.PgError
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		cause = "public.meaning_vectors_fill holds no row"
	case errors.As(err, &pgErr):
		cause = pgErr.Message
	}
	return "the database has no meaning vector fill progress row to read or change (" + cause + "); " +
		"migration 20261212052520 makes the table and its row, and the server's fill stops for good without them"
}

func meaningFillState(row store.MeaningVectorsFillRow) string {
	switch {
	case row.Paused && row.RequiresBackup && row.BackupRef == "":
		return "The fill is paused until a backup is recorded: " + meaningFillFirstStart + "."
	case row.Paused && row.Done:
		return "The fill is done and paused, so no partition's first graph build starts until " +
			"`envoy-dispatch meaning-fill resume` resumes it."
	case row.Paused:
		return "The fill is paused; `envoy-dispatch meaning-fill resume` resumes it from its cursor."
	case row.Done:
		return "The fill is done, and each partition's first graph build runs in the background until every partition has one; " +
			"`envoy-dispatch meaning-fill pause` pauses those builds."
	default:
		return "The fill is running: watch the `dispatch: meaning vector fill is running` log, replication lag and free storage, " +
			"and `envoy-dispatch meaning-fill pause` pauses it."
	}
}

// writeMeaningFillRow prints row on one line after label: backup_ref as null where the column is
// null, and each text quoted, so a reference with spaces in it reads as one value.
func writeMeaningFillRow(out io.Writer, label string, row store.MeaningVectorsFillRow) {
	backupRef := "null"
	if row.BackupRef != "" {
		backupRef = fmt.Sprintf("%q", row.BackupRef)
	}
	fmt.Fprintf(out, "meaning-fill: %sdone=%t paused=%t requires_backup=%t backup_ref=%s kind=%q id=%q\n",
		label, row.Done, row.Paused, row.RequiresBackup, backupRef, row.Kind, row.ID)
}
