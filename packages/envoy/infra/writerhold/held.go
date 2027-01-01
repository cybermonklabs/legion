package writerhold

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/holdrecord"
)

// HeldCommand is a command that runs inside a hold, each admitted by the workflow's row of
// holdrecord's table: `envoy-infra buckets recreate` and `restore`, and `envoy-infra streams
// update`, which change the hub's protected streams; `envoy-infra streams census`, which writes on the
// hub only the hold's own barrier key and barrier stream; and `envoy-infra buckets backup`, which
// changes no stream and writes only its archive.
type HeldCommand struct {
	// Workflow is the workflow it runs in, and the one RunHeld prepares when HoldID is empty.
	// Empty with a HoldID, it runs in that hold's own workflow, the table admitting it or not (a
	// census runs in a streams-census, cutover or hub-restore hold).
	Workflow holdrecord.Workflow
	// Command is its name in the workflow's table.
	Command string
	// HoldID is the hold it runs in; empty, RunHeld prepares and sets a new hold of Workflow.
	HoldID string
	// Reason is the hold row's reason when RunHeld prepares the hold, and its intent's.
	Reason string
	// Absent are the protected streams the command's targets may be missing: the preflight and
	// the command's own reading record an absent one as expected absence, and stop on any other.
	Absent []string
	// Inputs are its intent's inputs.
	Inputs map[string]string
	// Change makes the change on nc, the operator's connection under the held grant, in the hold
	// holdID, and says what it did to each protected stream it changed (a stream it does not name
	// is kept, unwritten) and its done entry's outputs.
	Change func(ctx context.Context, nc *nats.Conn, holdID string) (map[string]Change, map[string]string, error)
	// Reads, when set, is what Change has read so far, which a stop after an UNKNOWN names
	// (unknownLeft) beside RunHeld's own readings.
	Reads func() []string
}

// RunHeld runs c inside its hold and returns the hold's id. With no HoldID it prepares a hold of
// c's workflow (startHold) and sets it (Set), its preflight recording c's targets as expected
// absence; with one whose `hold set` has no done entry, it runs Set on it, the set of a hold `hold
// prepare` made or `hold set`'s rerun, which reads the row first and refuses one that is not
// prepared or held under that id. Before that set it asks the table whether it would admit c once the
// set is done (holdrecord.Decide), and refuses c with the hold as it was when it would not: the set
// stops every writer, and then c would only be refused. Then, on
// the operator's connection under the held grant: its admission (holdrecord.Admit:
// the row held under the hold id, c's command admitted in the workflow, its intent written), the
// protected streams read, c's change, the postcheck (Postcheck) against what the change says it
// did, and its done entry, which records each stream that the hold found absent and that is there
// now, whichever run made it (holdrecord.MadeOutputs). A step after the intent that fails writes a
// stop entry naming why when the command is Stoppable, and else leaves its intent pending; either way
// the command's rerun is admitted. The hold stays set: `envoy-infra hold release` ends it.
func RunHeld(ctx context.Context, records *holdrecord.Client, op *Operator, c HeldCommand, stdout io.Writer) (string, error) {
	id := c.HoldID
	if id == "" && c.Workflow == "" {
		return "", refusef(StepPreflight, "%s names no hold and no workflow to set one of", c.Command)
	}
	if id == "" {
		var err error
		if id, err = startHold(ctx, records, op, c.Workflow, c.Reason); err != nil {
			return id, err
		}
		fmt.Fprintf(stdout, "prepared hold %s (%s)\n", id, c.Workflow)
	}
	if _, err := records.HoldRow(ctx, id); err != nil {
		return id, err
	}
	d, _, err := records.Journal(ctx, id)
	if err != nil {
		return id, err
	}
	if c.Workflow != "" && d.Workflow != c.Workflow {
		return id, refusef(StepPreflight, "hold %s is a %s hold: %s runs only in a %s hold", id, d.Workflow, c.Command, c.Workflow)
	}
	if !latestIs(d, holdrecord.CommandSet, holdrecord.StateDone) {
		set := d
		set.Ops = append(slices.Clip(d.Ops), holdrecord.Operation{Command: holdrecord.CommandSet, State: holdrecord.StateDone})
		if err := holdrecord.Decide(set, holdrecord.Request{Command: c.Command}); err != nil {
			return id, refusef(StepPreflight, "hold %s is not set, and %s does not set it: the %s hold would then refuse it: %v", id, c.Command, d.Workflow, err)
		}
		reading, err := Set(ctx, records, op, id, c.Reason, c.Absent, nil, nil)
		if err != nil {
			return id, err
		}
		printReport(stdout, id, reading)
	}

	// A Stoppable command's failure after its intent writes a stop entry recording what it left
	// (holdrecord.AppendStopLeft): every change its runs made and did not undo, LeftUnchanged only
	// when neither this run nor an earlier one changed anything outside the journal. After an
	// UNKNOWN the record is `unknown: read <what this run read since its intent>; unread <what it
	// could not read>; <what the runs changed>` (unknownLeft), never LeftUnchanged: a reading that
	// is not whole cannot say what it left, so release stays refused and abort is the way out. A
	// rerun of a command killed after its intent writes that stop at its exits before its own
	// admission too, so every exit after an intent writes its stop and none leaves one pending that
	// refuses `hold abort` busy.
	prior := priorLeft(d, c.Command)
	pending := latestIs(d, c.Command, holdrecord.StateIntent)
	var reads, found []string
	stop := func(cause error, left string) error {
		if !pending || !holdrecord.Stoppable(d.Workflow, c.Command) {
			return cause
		}
		if c.Reads != nil {
			reads = append(reads, c.Reads()...)
		}
		reason, left := stopTexts(prior, reads, cause, left)
		if err := records.AppendStopLeft(ctx, id, c.Command, reason, left, found...); err != nil {
			return errors.Join(cause, err)
		}
		return cause
	}
	nc, err := op.Connect(ctx)
	if err != nil {
		return id, stop(unknownf(StepPostcheck, err, "connect to the hub as the operator under the held grant"), holdrecord.LeftUnchanged)
	}
	defer nc.Close()
	if _, err := records.Admit(ctx, id, holdrecord.Request{Command: c.Command}, c.Inputs); err != nil {
		return id, stop(err, holdrecord.LeftUnchanged)
	}
	pending = true
	admitted, _, err := records.Journal(ctx, id)
	if err != nil {
		return id, stop(err, holdrecord.LeftUnchanged)
	}
	own, _ := admitted.Latest(c.Command, holdrecord.StateIntent)
	prior = priorLeft(holdrecord.Done{Ops: admitted.Ops[:own.Index]}, c.Command)
	before, err := ReadProtectedStreams(ctx, nc, c.Absent)
	found = presentStreams(before)
	if err == nil {
		var listed []string
		listed, err = confirmAbsent(ctx, nc, StepPreflight, op.waits.orProduction().replies, before, MissingAccepted(d.Workflow))
		found = append(found, listed...)
	}
	if err != nil {
		return id, stop(err, holdrecord.LeftUnchanged)
	}
	reads = append(reads, "the protected streams")
	changes, outputs, err := c.Change(ctx, nc, id)
	if err != nil {
		left := holdrecord.LeftUnchanged
		var changed *Left
		if errors.As(err, &changed) {
			left = changed.What
		}
		return id, stop(err, left)
	}
	after, err := Postcheck(ctx, nc, before, changes)
	if err != nil {
		return id, stop(err, describeChanges(changes))
	}
	recorded := holdrecord.MadeOutputs(admitted, presentStreams(after))
	maps.Copy(recorded, outputs)
	if err := records.AppendDone(ctx, id, c.Command, recorded); err != nil {
		return id, stop(err, describeChanges(changes))
	}
	fmt.Fprintf(stdout, "%s done in hold %s: release it with envoy-infra hold release --hold %s --reason R --nats URL...\n", c.Command, id, id)
	return id, nil
}

// Left is a held command's failure that names what the command changed before it failed, outside
// the journal ("deleted KV_envoy_sessions"), which RunHeld's stop entry records. A change's error
// that is no *Left says the change left everything as it was.
type Left struct {
	What string
	Err  error
}

func (l *Left) Error() string { return l.Err.Error() }

func (l *Left) Unwrap() error { return l.Err }

// unknownLeftPrefix begins every stop's record of what its command left after an UNKNOWN.
const unknownLeftPrefix = "unknown: "

// recordedLimit is the most bytes of one text that a stop's entry takes, and listedLimit the most of
// a list in it (recordedList), which leaves room for the text around the list. The broker refuses a
// journal over 1 MiB, and with it the stop, without which neither `hold release` nor `hold abort` is
// admitted.
const (
	recordedLimit = 4 << 10
	listedLimit   = 3 << 10
)

// cutText is text, or its first limit bytes when it is longer, and says so.
func cutText(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return fmt.Sprintf("%s (cut at %d bytes)", strings.ToValidUTF8(text[:limit], ""), limit)
}

// recordedList is parts, joined, as far as listedLimit takes them whole, and the count of the others,
// which the command prints. A first part over the limit is cut.
func recordedList(parts []string) string {
	kept, size := 0, 0
	for kept < len(parts) && size+len(parts[kept]) <= listedLimit {
		size += len(parts[kept]) + len("; ")
		kept++
	}
	text := strings.Join(parts[:kept], "; ")
	if kept == 0 && len(parts) > 0 {
		kept, text = 1, cutText(parts[0], listedLimit)
	}
	if others := len(parts) - kept; others > 0 {
		text = fmt.Sprintf("%s; and %d more, which the command printed", text, others)
	}
	return text
}

// stopTexts are what a stop's entry records: why its command stopped, which is cause, and what its
// runs left, which is left and prior, what the earlier runs of it left (priorLeft), and after an
// UNKNOWN the account of what the run read (unknownLeft). The reason and prior are each cut at
// recordedLimit, so a stop's size follows neither what the hub holds nor how many runs came before:
// the command printed the whole reason's list, and the earlier stops in the journal hold prior.
func stopTexts(prior string, reads []string, cause error, left string) (string, string) {
	reason, prior := cutText(cause.Error(), recordedLimit), cutText(prior, recordedLimit)
	switch {
	case prior == "":
	case left == holdrecord.LeftUnchanged:
		left = prior
	default:
		left = prior + "; " + left
	}
	if isUnknown(cause) {
		left = unknownLeft(reads, reason, left)
	}
	return reason, left
}

// unknownLeft is a stop's record of what its command left after reason, an UNKNOWN exit's:
// `unknown: read <reads, or nothing since its intent>; unread <reason, without its UNKNOWN word>;
// <left>`, where left is what the runs changed, or "no change it could see" for LeftUnchanged. It
// is never LeftUnchanged, so holdrecord's release rule does not follow it.
func unknownLeft(reads []string, reason, left string) string {
	read := "nothing since its intent"
	if len(reads) > 0 {
		read = strings.Join(reads, ", ")
	}
	if left == holdrecord.LeftUnchanged {
		left = "no change it could see"
	}
	return unknownLeftPrefix + "read " + read + "; unread " + strings.TrimPrefix(reason, "UNKNOWN ") + "; " + left
}

// priorLeft is what earlier runs of command in d left, or "" when every one recorded
// LeftUnchanged: a run cut after its intent, with no stop or done entry after it (holdrecord's
// CutRun, or an intent still pending, which this run's admission follows), may have changed
// anything its inputs name, and a stop that recorded a change, or nothing, counts as changed
// (holdrecord's Entry.Left).
func priorLeft(d holdrecord.Done, command string) string {
	var left []string
	if d.CutRun(command) || latestIs(d, command, holdrecord.StateIntent) {
		left = append(left, "an earlier run was cut after its intent, and may have changed what its inputs name")
	}
	for i, op := range d.Ops {
		if op.Command != command || op.State != holdrecord.StateStop {
			continue
		}
		items, _ := holdrecord.Entry{Index: i, Operation: op}.Left()
		for _, item := range items {
			switch item.Left {
			case holdrecord.LeftUnchanged:
			case "":
				left = append(left, "an earlier run stopped recording nothing, so counted as changed")
			default:
				left = append(left, "an earlier run left: "+item.Left)
			}
		}
	}
	return strings.Join(left, "; ")
}

// describeChanges names each stream a change stated it made, for a stop whose postcheck failed.
func describeChanges(changes map[string]Change) string {
	if len(changes) == 0 {
		return holdrecord.LeftUnchanged
	}
	names := sortedKeys(changes)
	parts := make([]string, len(names))
	for i, stream := range names {
		change := changes[stream]
		parts[i] = fmt.Sprintf("%s %s with %d writes", stream, change.Kind, change.Writes)
	}
	return strings.Join(parts, ", ")
}
