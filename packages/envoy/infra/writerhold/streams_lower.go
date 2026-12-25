package writerhold

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/kvrecords"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// ErrNoDenyRead is a `streams update --barrier-capture` that would add the barrier's capture in a
// build with no read of the auth service's deny (Deps.BarrierDeny).
var ErrNoDenyRead = errors.New("this build has no read of the deployed auth service's deny of the barrier subject, so it adds no capture of it")

type holdLedger struct {
	records         *holdrecord.Client
	holdID, command string
}

func (l holdLedger) Limits(ctx context.Context) (map[string]holdrecord.StoreLimits, error) {
	d, _, err := l.records.Journal(ctx, l.holdID)
	return d.Limits, err
}

func (l holdLedger) Intend(ctx context.Context, limits map[string]holdrecord.Limits) error {
	return l.records.IntendLimits(ctx, l.holdID, l.command, limits)
}

func (l holdLedger) Applied(ctx context.Context, limits map[string]holdrecord.Limits) error {
	ctx, cancel := uninterrupted(ctx, recordWithin)
	defer cancel()
	return l.records.AppliedLimits(ctx, l.holdID, l.command, limits)
}

func (w *heldWord) capture() HeldCommand {
	return HeldCommand{
		Workflow: holdrecord.WorkflowStreamsUpdate, Command: CommandBarrierCapture,
		HoldID: w.o.holdID, Reason: w.o.reason,
		Absent: streamset.HoldStreams(),
		Next:   func(id string) string { return "run envoy-infra streams lower --hold " + id + " next" },
		Change: func(ctx context.Context, nc *nats.Conn, _ string) (map[string]Change, map[string]string, error) {
			r, err := streams.CaptureBarrier(ctx, nc, w.phase, w.denyRead)
			w.take(r, err)
			return nil, nil, leftBy(r, "", nil, streamsRefusal(r, err))
		},
	}
}

func (w *heldWord) lower() HeldCommand {
	binding := streamsBinding(w.settings)
	return HeldCommand{
		Workflow: holdrecord.WorkflowStreamsUpdate, Command: CommandStreamsLower,
		HoldID: w.o.holdID, Reason: w.o.reason,
		Absent: streamset.HoldStreams(),
		Inputs: binding,
		Next:   func(id string) string { return "run envoy-infra streams update --hold " + id + " next" },
		Change: func(ctx context.Context, nc *nats.Conn, holdID string) (map[string]Change, map[string]string, error) {
			js, err := jetstream.New(nc)
			if err != nil {
				return nil, nil, err
			}
			barriers := &lowerBarriers{nc: nc, js: js, holdID: holdID, changes: map[string]Change{}}
			result, err := streams.Lower(ctx, nc, streams.LowerInput{
				Declared:    w.declared,
				Phase:       w.phase,
				Ledger:      holdLedger{records: w.records, holdID: holdID, command: CommandStreamsLower},
				HasBarrier:  hasBarrier,
				Barrier:     barriers.put,
				Publishes:   heldPublishes(),
				DrainWithin: streams.DrainWait,
			})
			switch drain := result.Drain; {
			case drain.Skipped != "":
				fmt.Fprintln(w.stdout, "NOT DRAINED: "+drain.Skipped)
			case drain.CopySeq > 0:
				fmt.Fprintf(w.stdout, "DRAINED %s%s through %s: the sync record at %d, its copy at %d in %s\n",
					kvStreamPrefix, native.ContextRecordsBucket, drain.Consumer, drain.SyncSeq, drain.CopySeq, bus.Stream)
			}
			for _, reading := range result.Readings {
				fmt.Fprintln(w.stdout, lowerLine(reading))
			}
			for _, lowered := range result.Consumers {
				fmt.Fprintln(w.stdout, "LOWERED "+lowered.String())
			}
			for _, left := range result.Left {
				fmt.Fprintln(w.stdout, "LEFT "+left.String())
			}
			if err != nil {
				return barriers.changes, nil, lowerLeft(result, barriers, lowerFailure(err))
			}
			return barriers.changes, lowerOutputs(binding, result), nil
		},
	}
}

func heldPublishes() func(subject string) bool {
	held := natsgrant.Operator(natsgrant.OperatorPhaseHeld)
	return func(subject string) bool {
		return slices.ContainsFunc(held.Publish, func(entry string) bool { return bus.SubjectContains(entry, subject) })
	}
}

// lowerFailure makes every error but a refusal an UNKNOWN, since an update whose answer was an error
// or none may have landed.
func lowerFailure(err error) error {
	if errors.Is(err, streams.ErrLowerRefused) || errors.Is(err, streams.ErrWrongPhase) {
		return err
	}
	return unknownf(StepPostcheck, err, "%s", CommandStreamsLower)
}

func hasBarrier(stream string) bool {
	if bucket, ok := strings.CutPrefix(stream, kvStreamPrefix); ok {
		return slices.Contains(BarrierBuckets(), bucket)
	}
	_, _, ok := holdrecord.BarrierMessage(stream)
	return ok
}

// lowerBarriers counts each barrier before its put, since one whose answer is lost may have landed.
type lowerBarriers struct {
	nc      *nats.Conn
	js      jetstream.JetStream
	holdID  string
	changes map[string]Change
	streams []string
}

func (b *lowerBarriers) put(ctx context.Context, stream string) (uint64, error) {
	replaced := uint64(0)
	if bucket, ok := strings.CutPrefix(stream, kvStreamPrefix); ok {
		existed, err := barrierExists(ctx, b.nc, bucket)
		if err != nil {
			return 0, err
		}
		if existed {
			replaced = 1
		}
	}
	b.streams = append(b.streams, stream)
	if slices.Contains(streamset.HoldStreams(), stream) {
		b.changes[stream] = Change{Kind: ChangeKept, Writes: 1, Replaced: replaced}
	}
	ctx, cancel := context.WithTimeout(ctx, streams.RequestWait)
	defer cancel()
	return holdrecord.StreamBarrier(ctx, b.js, stream, b.holdID)
}

func lowerLeft(result streams.LowerResult, barriers *lowerBarriers, err error) error {
	var left []string
	for _, stream := range barriers.streams {
		left = append(left, fmt.Sprintf("%s (hold %s) in %s", kvrecords.HoldBarrierKey, barriers.holdID, stream))
	}
	if result.Drain.Sent {
		left = append(left, fmt.Sprintf("%s (hold %s) in %s", native.ContextSyncKey, barriers.holdID, kvStreamPrefix+native.ContextRecordsBucket))
	}
	for _, reading := range result.Readings {
		if len(reading.Lowered) > 0 {
			left = append(left, reading.Store+" lowered: "+strings.Join(reading.Lowered, ", "))
		}
		if len(reading.Unconfirmed) > 0 {
			left = append(left, reading.Store+"'s lowering of "+strings.Join(reading.Unconfirmed, ", ")+" was not confirmed, and may have landed")
		}
	}
	for _, lowered := range result.Consumers {
		left = append(left, lowered.String())
	}
	if len(left) == 0 {
		return err
	}
	return &Left{What: strings.Join(left, "; "), Err: err}
}

func lowerLine(r streams.LowerReading) string {
	if len(r.Lowered) == 0 && len(r.Unconfirmed) == 0 && r.Floor == 0 {
		return "KEPT " + r.Store
	}
	verdict := "KEPT "
	if len(r.Lowered) > 0 {
		verdict = "LOWERED "
	}
	line := verdict + r.Store + ": " + strings.Join(append(slices.Clone(r.Lowered), r.Unconfirmed...), ", ")
	if r.Floor > 0 {
		line += fmt.Sprintf("; stored %d bytes, %d messages at last_seq %d, the barrier at %d; reserve %d bytes, %d messages",
			r.Bytes, r.Msgs, r.LastSeq, r.Floor, r.ReserveBytes, r.ReserveMsgs)
	}
	return line
}

const (
	topologyVersionKey = "topology_version"
	topologyInputsKey  = "topology_inputs"
	contextDrainKey    = "context_drain"
	lowerReadingPrefix = "reading."
)

func streamsBinding(settings streamset.Settings) map[string]string {
	return map[string]string{
		topologyVersionKey: topology.Version,
		topologyInputsKey:  topology.InputsDigest(topology.Inputs{SessionMaxAge: settings.SessionMaxAge}),
	}
}

func lowerOutputs(binding map[string]string, result streams.LowerResult) map[string]string {
	outputs := maps.Clone(binding)
	record := func(key string, value any) {
		encoded, err := json.Marshal(value)
		if err != nil {
			panic(err) // numbers and strings always encode
		}
		outputs[key] = string(encoded)
	}
	record(contextDrainKey, result.Drain)
	for _, reading := range result.Readings {
		record(lowerReadingPrefix+reading.Store, reading)
	}
	return outputs
}

// boundToLower holds the final `streams update` to the topology the hold's done `streams lower`
// applied, since the limits that lower proved to fit are that topology's.
func (w *heldWord) boundToLower(ctx context.Context, holdID string) error {
	d, _, err := w.records.Journal(ctx, holdID)
	if err != nil {
		return err
	}
	lowered, ok := d.Latest(CommandStreamsLower, holdrecord.StateDone)
	if !ok {
		return nil
	}
	binding := streamsBinding(w.settings)
	var differ []string
	for _, key := range slices.Sorted(maps.Keys(binding)) {
		if binding[key] != lowered.Outputs[key] {
			differ = append(differ, fmt.Sprintf("%s %q, and the done %s records %q", key, binding[key], CommandStreamsLower, lowered.Outputs[key]))
		}
	}
	if len(differ) > 0 {
		return refusef(StepPreflight, "hold %s's %s applies %s: run it with the settings %s ran with", holdID, CommandStreamsUpdate, strings.Join(differ, "; "), CommandStreamsLower)
	}
	return nil
}

// holdEndWithin bounds the release or the abort by which a command ends the hold it began, whose
// longest step removes the barrier key from each bucket.
const holdEndWithin = 5 * time.Minute

// lowerRoute ends its hold on a failure and on an interrupt too, so neither leaves a writer held.
func (w *heldWord) lowerRoute(ctx context.Context, stores StreamIDWriter) error {
	commands := []HeldCommand{w.capture(), w.lower(), w.update()}
	id, at := "", 0
	var failed error
	for i, c := range commands {
		at, c.HoldID = i, id
		c.Next = func(string) string { return "the route goes on" }
		if i == len(commands)-1 {
			c.Next = func(string) string { return "the route releases it" }
		}
		if id, failed = w.run(ctx, c); failed != nil {
			break
		}
	}
	if id == "" {
		return failed
	}
	if err := w.endHold(ctx, stores, id, commands[at], failed); err != nil {
		return errors.Join(failed, w.unrecorded, err)
	}
	if w.unrecorded != nil {
		return errors.Join(failed, w.unrecorded)
	}
	return failed
}

// A canceled command must still release or abort the hold it began.
func (w *heldWord) endHold(ctx context.Context, stores StreamIDWriter, id string, c HeldCommand, failed error) error {
	ending, cancel := uninterrupted(ctx, holdEndWithin)
	defer cancel()
	end := options{holdID: id, reason: w.o.reason}
	if failed == nil {
		return release(ending, w.records, w.op, end, w.stdout)
	}
	if err := w.abortRoute(ending, stores, end, c, failed); err != nil {
		return fmt.Errorf("hold %s is still set, since its abort failed: end it with envoy-infra hold abort --hold %s --reason R --nats URL...: %w", id, id, err)
	}
	return nil
}

// abortRoute aborts end's hold after c failed with cause. The table admits the abort of a set hold
// only once a command has stopped, and a c that failed before its intent wrote no stop, so abortRoute
// writes its entries first.
func (w *heldWord) abortRoute(ctx context.Context, stores StreamIDWriter, end options, c HeldCommand, cause error) error {
	row, err := w.records.Row(ctx)
	if err != nil {
		return err
	}
	if row.HoldID != end.holdID {
		return nil // the move to prepare never landed
	}
	if row.Phase == natsgrant.OperatorPhaseHeld {
		d, _, err := w.records.Journal(ctx, end.holdID)
		if err != nil {
			return err
		}
		stopped := slices.ContainsFunc(d.Ops, func(o holdrecord.Operation) bool { return o.State == holdrecord.StateStop })
		if !stopped && latestIs(d, holdrecord.CommandSet, holdrecord.StateDone) {
			if _, err := w.records.Admit(ctx, end.holdID, holdrecord.Request{Command: c.Command}, c.Inputs); err != nil {
				return err
			}
			if err := w.records.AppendStopLeft(ctx, end.holdID, c.Command, cause.Error(), holdrecord.LeftUnchanged); err != nil {
				return err
			}
		}
	}
	return abort(ctx, w.records, w.op, stores, end, w.stdout)
}
