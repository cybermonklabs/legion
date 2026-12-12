package writerhold

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/natsgrant"
)

// abort is `hold abort`. From prepare, and only while the hold's journal holds no `hold set` done
// entry (a row that reads prepare after it was put back by a database writer, which abort refuses),
// it deletes the hold's cohort record, then moves the row to released under its hold id; it
// changes no stream or consumer. A prepared hold with no journal at all, which startHold leaves
// when its journal insert after the row's move did not land, takes the same path: no journal holds
// no `hold set` entry. A held row is aborted through the hold's table
// (holdrecord.Admit): in every workflow once a command has stopped and no intent is pending, the way
// out of a command that cannot succeed, and refused while a command's intent is pending or before
// any command has stopped ("no command has stopped"). Its intent carries each stop's record of what
// its command left, which it prints, so the operator ends the hold knowing the state. In hub-restore
// it also needs every claim on its expected disk (abortDisks: the newest done prove's, else step
// 1's), and names a proven disk that is gone. Last before its row move it removes the barrier key
// from every bucket (see purgeBarriers). Then the row moves to released, in hub-restore the disks
// are read once more (a restore between the last check and the move is outside any hold, which it
// names), and its done entry follows. On a row already released under this hold id it sends no move:
// while the journal shows prepare (a row lost in prepare and restored released) it is admitted,
// deletes the cohort record
// and writes its done entry, which ends the hold (abortReleasedPrepare); with no journal at all (a
// row lost in prepare before its journal was written) it deletes the cohort record alone and writes
// no entry, which the table admits with no journal (holdrecord's ReleasedNoJournalAbort); otherwise
// it writes the done entry an abort killed after its move left unwritten.
func abort(ctx context.Context, records *holdrecord.Client, op *Operator, stores StreamIDWriter, o options, stdout io.Writer) error {
	row, err := records.Row(ctx)
	if err != nil {
		return err
	}
	if row.HoldID != o.holdID {
		return refusef(StepPreflight, "the hold row is %s under hold %s, not %s", row.Phase, row.HoldID, o.holdID)
	}
	switch row.Phase {
	case natsgrant.OperatorPhasePrepare:
		return abortFromPrepare(ctx, records, row, o, stdout)
	case natsgrant.OperatorPhaseReleased:
		return abortFromReleased(ctx, records, row, o, stdout)
	}
	d, _, err := records.Journal(ctx, o.holdID)
	if err != nil {
		return err
	}
	if _, err := records.Admit(ctx, o.holdID, holdrecord.Request{Command: holdrecord.CommandAbort}, nil); err != nil {
		return err
	}
	// Every exit after the intent writes abort's stop but the two after the row move: there the
	// intent stays pending on purpose, since abort's own rerun is admitted on it and, reading the
	// row released, writes the done entry the move left, and a stop would leave a released row
	// whose journal no command ends (only an abort of a journal in prepare is admitted on it).
	stop := func(cause error) error { return appendStop(ctx, records, o.holdID, holdrecord.CommandAbort, cause) }
	after, _, err := records.Journal(ctx, o.holdID)
	if err != nil {
		return stop(err)
	}
	printStopRecords(stdout, after)
	hub := d.Workflow == holdrecord.WorkflowHubRestore
	var outputs map[string]string
	if hub {
		if err := abortDisks(ctx, op, d); err != nil {
			return stop(err)
		}
		if _, proved := holdrecord.Proven(d); proved {
			if outputs, err = abortReconcile(ctx, records, op, stores, o, stdout); err != nil {
				return stop(err)
			}
		}
	}
	if err := removeBarriers(ctx, op); err != nil {
		return stop(err)
	}
	moved, err := records.MoveRow(ctx, row.Gen, natsgrant.OperatorPhaseReleased, o.holdID, o.reason)
	if err != nil {
		return err
	}
	var changed error
	if hub {
		changed = abortDisks(ctx, op, d)
	}
	if err := records.AppendDone(ctx, o.holdID, holdrecord.CommandAbort, outputs); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "aborted hold %s in %s: row gen %d, released\n", o.holdID, d.Workflow, moved.Gen)
	return disksAfterMove("abort", changed)
}

// abortFromPrepare is abort on a row prepared under o's hold id: abortPrepared, unless the hold's
// journal holds hold set's done entry. A row that reads prepare once that entry is written was
// rolled back by a database writer, not prepared: the journal, not the row, says how far the hold
// got. A hold with no journal (journalIfAny) holds no such entry.
func abortFromPrepare(ctx context.Context, records *holdrecord.Client, row holdrecord.Row, o options, stdout io.Writer) error {
	d, _, err := journalIfAny(ctx, records, o.holdID)
	if err != nil {
		return err
	}
	if latestIs(d, holdrecord.CommandSet, holdrecord.StateDone) {
		return refusef(StepPreflight, "the hold row reads prepare at gen %d, and %s is done in hold %s's journal: the row was put back under the set hold, so abort takes no prepare path", row.Gen, holdrecord.CommandSet, o.holdID)
	}
	return abortPrepared(ctx, records, row, o, stdout)
}

// abortFromReleased is abort on a row already released under o's hold id, which sends no move:
// with no journal, abortReleasedNoJournal; while the journal shows prepare, abortReleasedPrepare;
// after an abort killed between its move and its done entry, that done entry; otherwise nothing,
// since the hold is released already.
func abortFromReleased(ctx context.Context, records *holdrecord.Client, row holdrecord.Row, o options, stdout io.Writer) error {
	d, journaled, err := journalIfAny(ctx, records, o.holdID)
	if err != nil {
		return err
	}
	if !journaled {
		return abortReleasedNoJournal(ctx, records, row, o, stdout)
	}
	// A row restored released with the hold's id while its journal shows prepare (no done hold
	// set, and not ended): a row lost in prepare, or after an abort from prepare. The table
	// admits abort on that row alone (holdrecord's Request.RowReleased, which Admit sets from the
	// row); it deletes the cohort record, which the route deletes on that row too, and its done
	// entry ends the journal. Its rerun after a crash is admitted on its own pending intent.
	if !holdEnded(d) && !latestIs(d, holdrecord.CommandSet, holdrecord.StateDone) {
		return abortReleasedPrepare(ctx, records, row, o, stdout)
	}
	// An abort killed between its move and its done entry left its intent pending: the rerun
	// sends no move and writes the done entry, which completes the record and ends the hold.
	if latestIs(d, holdrecord.CommandAbort, holdrecord.StateIntent) {
		if err := records.AppendDone(ctx, o.holdID, holdrecord.CommandAbort, nil); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "hold %s was aborted (row gen %d) and its abort's done entry is now written\n", o.holdID, row.Gen)
		return nil
	}
	fmt.Fprintf(stdout, "hold %s is already released (row gen %d)\n", o.holdID, row.Gen)
	return nil
}

// journalIfAny reads hold holdID's journal, and reports whether it has one (hasJournal): with
// none it reads nothing and answers an empty journal.
func journalIfAny(ctx context.Context, records *holdrecord.Client, holdID string) (holdrecord.Done, bool, error) {
	journaled, err := hasJournal(ctx, records, holdID)
	if err != nil || !journaled {
		return holdrecord.Done{}, false, err
	}
	d, _, err := records.Journal(ctx, holdID)
	return d, true, err
}

// abortReleasedPrepare ends hold o.holdID, whose row reads released with its hold id and whose
// journal shows prepare: its admission, the cohort record deleted, then its done entry.
func abortReleasedPrepare(ctx context.Context, records *holdrecord.Client, row holdrecord.Row, o options, stdout io.Writer) error {
	if _, err := records.Admit(ctx, o.holdID, holdrecord.Request{Command: holdrecord.CommandAbort}, nil); err != nil {
		return err
	}
	// Every exit after the intent writes abort's stop: its rerun is admitted again on the released
	// row while the journal shows prepare, and the cohort delete answers nil once the record is gone.
	stop := func(cause error) error { return appendStop(ctx, records, o.holdID, holdrecord.CommandAbort, cause) }
	if err := records.DeleteCohort(ctx, o.holdID); err != nil {
		return stop(err)
	}
	if err := records.AppendDone(ctx, o.holdID, holdrecord.CommandAbort, nil); err != nil {
		return stop(err)
	}
	fmt.Fprintf(stdout, "aborted hold %s, whose row reads released (gen %d) and whose journal shows prepare: its cohort record is deleted and the hold has ended\n", o.holdID, row.Gen)
	return nil
}

// abortReleasedNoJournal ends hold o.holdID, whose row reads released with its hold id and which
// has no journal (a row lost in prepare before its journal was written, and restored released): the
// cohort record deleted alone, which the cohort-delete route admits on that row with no journal,
// and no entry, since there is no journal to write it in. A rerun deletes nothing and answers nil.
func abortReleasedNoJournal(ctx context.Context, records *holdrecord.Client, row holdrecord.Row, o options, stdout io.Writer) error {
	if err := records.DeleteCohort(ctx, o.holdID); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "aborted hold %s, whose row reads released (gen %d) and which has no journal: its cohort record is deleted\n", o.holdID, row.Gen)
	return nil
}

// abortPrepared is abort's prepare path on row, prepared under o's hold id: the hold's cohort record
// deleted, then the row moved to released under its hold id.
func abortPrepared(ctx context.Context, records *holdrecord.Client, row holdrecord.Row, o options, stdout io.Writer) error {
	if err := records.DeleteCohort(ctx, o.holdID); err != nil {
		return err
	}
	moved, err := records.MoveRow(ctx, row.Gen, natsgrant.OperatorPhaseReleased, o.holdID, o.reason)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "aborted hold %s from prepare: row gen %d, released\n", o.holdID, moved.Gen)
	return nil
}

// abortReconcile is hub-restore's abort's reconcile of the daemon stores after a done prove: the
// restore put ENVOY_NOTIFICATIONS back, so each daemon store's recorded stream identity is checked
// before the release admits the daemons. Its families are the cutover rows' daemon/<P> families;
// each store is read at the address its one source names (KubeDaemonDeployments, on the hold's own
// Kubernetes client, Operator.Kube: its daemon's Deployment, or a retired project's entry of
// RetiredStoresConfigMap), with the operator's own --daemon-database entries, by stores, the
// writer Deps.Readers.Stores names (none in this build: CensusReaders). The abort goes on only when
// the writer's result places every daemon family in exactly one list (StreamIDResult.Covers), each
// store it places at an address exactly one source names, and leaves none unreconciled
// (reconcileStreamIDs); any other answer, a writer missing among them, is UNKNOWN or a refusal
// naming each store, and the abort writes its stop, whose reason names each store found gone with
// the server's answer and its address. Otherwise it returns the abort's done outputs:
// stream_id.daemon/<P> for each store it rewrote and gone.daemon/<P> for each found gone, as the
// census records them. A rerun of a crashed abort runs it again from the start, trusting nothing
// the crashed run wrote.
func abortReconcile(ctx context.Context, records *holdrecord.Client, op *Operator, stores StreamIDWriter, o options, stdout io.Writer) (map[string]string, error) {
	cutovers, err := records.Cutovers(ctx)
	if err != nil {
		return nil, err
	}
	families := daemonFamilies(cutovers)
	if len(families) == 0 {
		return nil, nil
	}
	nc, err := op.Connect(ctx)
	if err != nil {
		return nil, unknownf(StepPreflight, err, "connect to reconcile the daemon stores")
	}
	defer nc.Close()
	return reconcileStreamIDs(ctx, nc, stores, op.daemonDeployments(), families, o.daemonDatabases, stdout)
}

// printStopRecords prints what each stopped command left, as abort's latest intent carries it, in
// the journal's order of the stops (holdrecord's Entry.Left).
func printStopRecords(stdout io.Writer, d holdrecord.Done) {
	intent, ok := d.Latest(holdrecord.CommandAbort, holdrecord.StateIntent)
	if !ok {
		return
	}
	items, _ := intent.Left()
	for _, item := range items {
		left := item.Left
		if left == "" {
			left = "nothing recorded, so counted as changed"
		}
		fmt.Fprintf(stdout, "left by a stopped command: %s: %s\n", item.Command, left)
	}
	for _, key := range sortedKeys(intent.Inputs) {
		if strings.HasPrefix(key, "restore_intent.") {
			fmt.Fprintf(stdout, "recorded by a restore intent: %s = %s\n", key, intent.Inputs[key])
		}
	}
}

// abortDisks is hub-restore's abort check: every target on its expected disk (holdrecord.Expected:
// the newest done prove's for each target it proved, step 1's for every other). A proven target on
// another disk is read by the proven disk's name (in its current disk's project and location, where
// a restore puts it): when that name answers 404, or another numeric id than the prove recorded, the
// proven disk is gone, and the refusal names it, so the stop it writes records the gone disk and the
// operator restores the target onto another disk and proves it again; when the proven disk is still
// there, the refusal says to restore the target back onto it. Any other answer, and a hub whose
// Host has no persistent disks (Operator.disks), is UNKNOWN.
func abortDisks(ctx context.Context, op *Operator, d holdrecord.Done) error {
	want, ok := holdrecord.Expected(d)
	if !ok {
		return unknownf(StepPreflight, nil, "the hold's journal holds no step-1 map")
	}
	disks, err := op.disks()
	if err != nil {
		return err
	}
	read, bindings, err := readDisks(ctx, op)
	if err != nil {
		return err
	}
	proof, proved := holdrecord.Proven(d)
	var gone []string
	for _, t := range sortedKeys(want) {
		name, recorded := proof.Disks[t]
		if !proved || !recorded || read[t] == want[t] {
			continue
		}
		ref := bindings[t].Disk
		ref.Name = name
		id, err := disks.DiskID(ctx, ref)
		switch {
		case errors.Is(err, ErrDiskNotFound):
			gone = append(gone, fmt.Sprintf("the done prove's disk of %s is gone: %s answers 404", t, ref))
		case err != nil:
			return unknownf(StepPreflight, err, "read the done prove's disk %s of %s", ref, t)
		case strconv.FormatUint(id, 10) != want[t]:
			gone = append(gone, fmt.Sprintf("the done prove's disk of %s is gone: %s now has id %d, not the proven %s", t, ref, id, want[t]))
		default:
			return refusef(StepPreflight, "%s is on disk %s, not the done prove's %s (id %s), which is still there: restore %s back onto it", t, read[t], ref, want[t], t)
		}
	}
	if len(gone) > 0 {
		return refusef(StepPreflight, "%s; restore each onto another disk and prove it, then abort again", strings.Join(gone, "; "))
	}
	return sameDisks(StepPreflight, "the disk the newest done prove, or step 1, records", want, read)
}
