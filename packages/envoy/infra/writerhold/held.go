package writerhold

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/holdrecord"
)

// HeldCommand is a command that runs inside a hold, each admitted by the workflow's row of
// holdrecord's table: `envoy-infra buckets create`, `recreate` and `restore`, `envoy-infra
// streams update` and `census`, and `envoy-infra store restore` and `new-epoch`, which change the
// hub's protected streams, `envoy-infra hold selection-ttl-rewrite`, which writes records of
// KV_envoy_session_consumers again with their TTL, and `envoy-infra buckets backup`, which changes
// no stream and writes only its archive.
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
	// One of ExtraStreams is the command's own reading's alone: Set's preflight, which does not
	// read it, is not given it.
	Absent []string
	// ExtraStreams are protected streams outside streamset.HoldStreams that the command changes,
	// whose STREAM.INFO the held grant alone holds, as `envoy-infra store restore` names the CI
	// events stream it restores (topology.CIEventsStream). Set's preflight, under the prepare
	// grant, reads none of them; the command's own reading, under the held grant, reads each after
	// streamset.HoldStreams, so the postcheck reads and compares it too (heldStreamNames, Postcheck).
	ExtraStreams []string
	// Inputs are its intent's inputs.
	Inputs map[string]string
	// PrepareInputs optionally reads the held connection before Admit persists the intent.
	// It must not mutate the hub. Its result replaces Inputs for this invocation.
	// A failure writes no new intent and closes any pending crash run through the usual stop.
	PrepareInputs func(ctx context.Context, nc *nats.Conn, holdID string) (map[string]string, error)
	// Change makes the change on nc, the operator's connection under the held grant, in the hold
	// holdID, and says what it did to each protected stream it changed (a stream it does not name
	// is kept, unwritten) and its done entry's outputs.
	Change func(ctx context.Context, nc *nats.Conn, holdID string) (map[string]Change, map[string]string, error)
	// Reads, when set, is what Change has read so far, which a stop after an UNKNOWN names
	// (unknownLeft) beside RunHeld's own readings.
	Reads func() []string
	// Left, when set, supplements the change account in a stop after Postcheck or AppendDone
	// fails. It names facts Change recorded that Change's stream-kind/write counts do not hold,
	// such as restored stream ids. It must distinguish observed results from planned ids.
	// A Change error still supplies its own *Left, as before.
	Left func() string
}

// preflightAbsent are the streams of c.Absent that Set's preflight records as expected absence:
// each but c's ExtraStreams, which the preflight, under the prepare grant, does not read.
func (c HeldCommand) preflightAbsent() []string {
	return slices.DeleteFunc(slices.Clone(c.Absent), func(name string) bool { return slices.Contains(c.ExtraStreams, name) })
}

// RunHeld runs c inside its hold and returns the hold's id. With no HoldID it prepares a hold of
// c's workflow (startHold) and sets it (Set), its preflight recording c's targets as expected
// absence; with one whose `hold set` has no done entry, it runs Set on it, the set of a hold `hold
// prepare` made or `hold set`'s rerun, which reads the row first and refuses one that is not
// prepared or held under that id. Then, on the operator's connection under the held grant,
// PrepareInputs optionally reads the inputs without mutation. Admission (holdrecord.Admit) checks
// the held row and workflow and persists those inputs in the intent. The runner then reads the
// protected streams with ExtraStreams after them (heldStreamNames) and proves each declared
// consumer source drained (readBeforeChange), makes c's change, runs the
// postcheck (Postcheck) of the same streams against what the change says it did, and its done
// entry. An extra stream heldStreamNames refuses stops c before it prepares or sets anything. A
// step after the intent that fails writes a stop entry naming why when the command is Stoppable,
// and else leaves its intent pending; either way the command's rerun is
// admitted. The hold stays set: `envoy-infra hold release` ends it once the record is complete, so
// its done line names release only after a final command, and after any other the command that
// completes the record (nextCommand).
func RunHeld(ctx context.Context, records *holdrecord.Client, op *Operator, c HeldCommand, stdout io.Writer) (string, error) {
	id := c.HoldID
	if id == "" && c.Workflow == "" {
		return "", refusef(StepPreflight, "%s names no hold and no workflow to set one of", c.Command)
	}
	names, err := heldStreamNames(ctx, c.ExtraStreams)
	if err != nil {
		return id, err
	}
	if id == "" {
		if id, err = startHold(ctx, records, op, c.Workflow, c.Reason); err != nil {
			return id, err
		}
		fmt.Fprintf(stdout, "prepared hold %s (%s)\n", id, c.Workflow)
	}
	d, _, err := records.Journal(ctx, id)
	if err != nil {
		return id, err
	}
	if c.Workflow != "" && d.Workflow != c.Workflow {
		return id, refusef(StepPreflight, "hold %s is a %s hold: %s runs only in a %s hold", id, d.Workflow, c.Command, c.Workflow)
	}
	if !latestIs(d, holdrecord.CommandSet, holdrecord.StateDone) {
		reading, err := Set(ctx, records, op, id, c.Reason, c.preflightAbsent(), nil, nil)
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
	if holdrecord.UnresolvedRestore(d.Ops) && prior == "" {
		prior = "an earlier store restore is unresolved. Its journal records the planned and preflight ids and remaining data"
	}
	pending := latestIs(d, c.Command, holdrecord.StateIntent)
	var reads []string
	stop := func(cause error, left string) error {
		if !pending || !holdrecord.Stoppable(d.Workflow, c.Command) {
			return cause
		}
		if prior != "" {
			if left == holdrecord.LeftUnchanged {
				left = prior
			} else {
				left = prior + "; " + left
			}
		}
		if isUnknown(cause) {
			if c.Reads != nil {
				reads = append(reads, c.Reads()...)
			}
			left = unknownLeft(reads, cause, left)
		}
		if err := records.AppendStopLeft(ctx, id, c.Command, cause.Error(), left); err != nil {
			return errors.Join(cause, err)
		}
		return cause
	}
	nc, err := op.Connect(ctx)
	if err != nil {
		return id, stop(unknownf(StepPostcheck, err, "connect to the hub as the operator under the held grant"), holdrecord.LeftUnchanged)
	}
	defer nc.Close()
	if c.PrepareInputs != nil {
		c.Inputs, err = c.PrepareInputs(ctx, nc, id)
		if err != nil {
			return id, stop(err, holdrecord.LeftUnchanged)
		}
	}
	if _, err := records.Admit(ctx, id, holdrecord.Request{Command: c.Command}, c.Inputs); err != nil {
		return id, stop(err, holdrecord.LeftUnchanged)
	}
	pending = true
	before, err := readBeforeChange(ctx, nc, names, c.Absent)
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
	changed := func() string {
		left := describeChanges(changes)
		if c.Left != nil {
			if detail := c.Left(); detail != "" {
				left += "; " + detail
			}
		}
		return left
	}
	if _, err := Postcheck(ctx, nc, before, changes); err != nil {
		return id, stop(err, changed())
	}
	if err := records.AppendDone(ctx, id, c.Command, outputs); err != nil {
		return id, stop(err, changed())
	}
	if holdrecord.Final(d.Workflow, c.Command) {
		fmt.Fprintf(stdout, "%s done in hold %s: release it with envoy-infra hold release --hold %s --reason R --nats URL...\n", c.Command, id, id)
	} else if next := nextCommand(d.Workflow, c.Command); next != "" {
		fmt.Fprintf(stdout, "%s done in hold %s, which it does not complete: run envoy-infra %s --hold %s next\n", c.Command, id, next, id)
	} else {
		fmt.Fprintf(stdout, "%s done in hold %s, which it does not complete\n", c.Command, id)
	}
	return id, nil
}

// nextCommand is the command that completes workflow w's record after command, which does not:
// the first final command after it in w's table but hold abort, the way out of a failed command,
// and "" when the table names none.
func nextCommand(w holdrecord.Workflow, command string) string {
	commands := holdrecord.Commands(w)
	at := slices.Index(commands, command)
	if at < 0 {
		return ""
	}
	for _, next := range commands[at+1:] {
		if next != holdrecord.CommandAbort && holdrecord.Final(w, next) {
			return next
		}
	}
	return ""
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

// unknownLeft is a stop's record of what its command left after err, an UNKNOWN exit:
// `unknown: read <reads, or nothing since its intent>; unread <err, without its UNKNOWN word>;
// <left>`, where left is what the runs changed, or "no change it could see" for LeftUnchanged. It
// is never LeftUnchanged, so holdrecord's release rule does not follow it.
func unknownLeft(reads []string, err error, left string) string {
	read := "nothing since its intent"
	if len(reads) > 0 {
		read = strings.Join(reads, ", ")
	}
	if left == holdrecord.LeftUnchanged {
		left = "no change it could see"
	}
	return unknownLeftPrefix + "read " + read + "; unread " + strings.TrimPrefix(err.Error(), "UNKNOWN ") + "; " + left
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
