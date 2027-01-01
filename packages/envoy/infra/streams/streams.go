// Package streams is envoy-infra's streams commands: every JetStream stream Envoy declares
// (internal/streamset) is made at deploy time by the operator, or, for the topology table's, by
// the topology Job too, since beside the NATS auth service whose broker's
// BROKER_NATS_STREAMS_OPERATOR_MADE is true no other client may create or change one
// (natsgrant.ForCallout) and every other start there only reads its streams
// (bus.StreamsOperatorMadeEnvVar). Three functions, one per word of `envoy-infra streams`.
// Check is this package's own word (Command). Update and Census run inside a hold: the writer hold
// registers `streams update` and `streams census` as its held commands, runs these functions
// inside a hold of their workflow, and writes the hold journal's intent, done and stop entries.
//
//   - Check, run by each deploy, unattended, as the measurement job's user: it reads each declared
//     stream and reports what drifted, naming the stream, and sends no create and no update.
//   - Update, as the operator inside a hold: it applies each stream of the topology table by the
//     topology service's own rules (internal/topology.Apply), makes every other missing declared
//     stream with the build's configuration and raises one by today's reconcile rules, and stops
//     on any other difference.
//   - Census, as the operator inside a hold: it lists every stream and consumer and reports what the
//     declared set does not name or what differs from it. It changes and deletes none of them.
//
// Each operator command reads the hold's phase first and refuses, naming it, any phase but its own
// (ErrWrongPhase), so a deploy during a hold changes nothing.
package streams

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/streamset"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// Phase reads the hold row's phase, verified (the operator's hold client, holdrecord.Client.Row):
// the one input that admits an operator command.
type Phase func(ctx context.Context) (natsgrant.OperatorPhase, error)

// ErrWrongPhase is an operator command refused because the hold row is not in the command's phase:
// Update and Census run only while it is held.
var ErrWrongPhase = errors.New("the hold row is not in this command's phase")

// requirePhase reads the row through phase and refuses, naming both phases, unless it is want.
func requirePhase(ctx context.Context, command string, phase Phase, want natsgrant.OperatorPhase) error {
	if phase == nil {
		return fmt.Errorf("%s: %w: no reader of the hold row", command, ErrWrongPhase)
	}
	got, err := phase(ctx)
	if err != nil {
		return fmt.Errorf("%s: read the hold row: %w", command, err)
	}
	if got != want {
		return fmt.Errorf("%s: %w: the row is %s, and %s runs only while it is %s", command, ErrWrongPhase, got, command, want)
	}
	return nil
}

// Finding is one thing a command found: a stream or consumer, named, and what is wrong with it or
// what the command did to it.
type Finding struct {
	// Stream is the stream's name, and Consumer the consumer's, empty for a stream's finding.
	Stream, Consumer string
	// What is the finding: "missing", a setting's difference, "made", "raised" and so on.
	What string
	// Family is the family of a cutover row that the census left, with no Stream, and empty for any
	// other finding.
	Family string
	// Subjects are the subjects of an undeclared stream, and nil for any other finding.
	Subjects []string
	// Info is a consumer the census left, as the hub answered its configuration and its position, and
	// nil for any other finding.
	Info *nats.ConsumerInfo
	// Err is the error a failure came from, kept whole so a caller can read the hub's own answer
	// with errors.As, and nil for a finding no error made. An update's failure holds one of the
	// types answered reads: *nats.APIError, *reconcile.APIError or *reconcile.Refusal. What already
	// holds its text; String prints What alone.
	Err error
}

func (f Finding) String() string {
	switch {
	case f.Family != "":
		return "cutover row " + f.Family + ": " + f.What
	case f.Subjects != nil:
		return fmt.Sprintf("%s: %s; its subjects: %q", f.Stream, f.What, f.Subjects)
	case f.Consumer == "":
		return f.Stream + ": " + f.What
	}
	line := fmt.Sprintf("%s consumer %s: %s", f.Stream, f.Consumer, f.What)
	if f.Info == nil {
		return line
	}
	info, err := json.Marshal(f.Info)
	if err != nil {
		return line + "; its info: " + err.Error()
	}
	return line + "; its info: " + string(info)
}

const briefSubjects = 5

// Brief is a stream's finding as the stop of a hold records it: String with the first few subjects of
// an undeclared stream and the count of the others, since the broker refuses a journal over its limit.
func (f Finding) Brief() string {
	others := len(f.Subjects) - briefSubjects
	if others <= 0 {
		return f.String()
	}
	f.Subjects = f.Subjects[:briefSubjects]
	return fmt.Sprintf("%s and %d more", f, others)
}

// Report is what one command found and did.
type Report struct {
	// Failures are what makes the run fail, each named: a missing stream, a drift, an undeclared
	// stream made since the hold began.
	Failures []Finding
	// Changes are what the run made or raised.
	Changes []Finding
	// Unknown is what the run could not read, each naming why: a run with any is UNKNOWN, never
	// clean.
	Unknown []string
	// Left are what the census found outside the declared set and left as it was, each named with why
	// and with what puts it right: an undeclared stream older than the hold, each consumer of an
	// undeclared stream, a consumer of a declared one that is undeclared or differs from its
	// declaration, and a cutover row of a retired family. They are neither a change nor a failure.
	Left []Finding
}

// ExitCode is the command's exit code for r: 2 when it read something it could not read (UNKNOWN),
// 1 when it found a failure, and 0 for a clean run.
func (r Report) ExitCode() int {
	switch {
	case len(r.Unknown) > 0:
		return 2
	case len(r.Failures) > 0:
		return 1
	}
	return 0
}

// Lines are r as the command prints it: one line for each change, thing left, failure and unknown
// read, and a last line, CLEAN, FAIL or UNKNOWN.
func (r Report) Lines() []string {
	var lines []string
	for _, change := range r.Changes {
		lines = append(lines, "CHANGED "+change.String())
	}
	for _, left := range r.Left {
		lines = append(lines, "LEFT "+left.String())
	}
	for _, failure := range r.Failures {
		lines = append(lines, "FAIL "+failure.String())
	}
	for _, unknown := range r.Unknown {
		lines = append(lines, "UNKNOWN "+unknown)
	}
	switch r.ExitCode() {
	case 2:
		return append(lines, "UNKNOWN")
	case 1:
		return append(lines, "FAIL")
	}
	return append(lines, "CLEAN")
}

// copiedMissing is the finding of a missing copied bucket (streamset.Stream.Copied), which no
// command here makes.
const copiedMissing = "missing: a copied bucket, which update does not make: `envoy-infra buckets create` makes it where the hub admits a user that may create it; anywhere else, as on every hub that the writer hold runs on, only `envoy-infra buckets restore` makes it again, from a backup"

// missingFinding is the finding of stream, missing from the account.
func missingFinding(stream streamset.Stream) Finding {
	if stream.Copied {
		return Finding{Stream: stream.Name, What: copiedMissing}
	}
	return Finding{Stream: stream.Name, What: "missing"}
}

// presentStreams is the set of the account's stream names, from STREAM.NAMES (ListStreamNames),
// and a non-empty unknown naming why the listing is not complete. A command reads it first and asks
// the info only of a stream it names: in a cluster only the meta leader answers an info of a stream
// that does not exist, so during a meta election that ask draws no answer until its wait ends,
// while a missing stream read from the names is a fast, named result.
func presentStreams(ctx context.Context, conn Requester) (map[string]bool, string) {
	names, err := ListStreamNames(ctx, conn)
	if err != nil {
		return nil, err.Error()
	}
	present := make(map[string]bool, len(names))
	for _, name := range names {
		present[name] = true
	}
	return present, ""
}

// presentInfo is stream name's info (StreamInfo), which STREAM.NAMES listed, and a non-empty unknown
// for a read that failed, or that answers the stream absent.
func presentInfo(ctx context.Context, conn Requester, name string) (streamset.Info, string) {
	info, found, err := StreamInfo(ctx, conn, name)
	switch {
	case err != nil:
		return streamset.Info{}, err.Error()
	case !found:
		return streamset.Info{}, "STREAM.INFO of " + name + " answers stream not found, while STREAM.NAMES lists it"
	}
	return info, ""
}

// Check reads each declared stream under settings on conn and reports, naming the stream, one that
// is missing, one with fewer copies than the deployment's count, and every other difference from
// the build's configuration (streamset.Drift). A missing stream is read from the account's stream
// names (presentStreams), not asked for its info; a missing copied bucket's line names the commands
// that can make it (copiedMissing). The hold's barrier, which the hold makes and removes, is not
// read, and a missing opt-in store (streamset.Stream.OptIn) is no failure. It sends no
// create and no update: it runs, unattended, as the measurement job's user (natsgrant.Measure,
// answered through ForCallout), whose grant holds the stream names, every stream's info and no
// write. A read that draws no answer, or that the grant refuses, is UNKNOWN, never a pass.
func Check(ctx context.Context, conn Requester, settings streamset.Settings) Report {
	present, unknown := presentStreams(ctx, conn)
	if unknown != "" {
		return Report{Unknown: []string{unknown}}
	}
	var report Report
	for _, stream := range streamset.Declared(settings) {
		if stream.Transient || (stream.OptIn() && !present[stream.Name]) {
			continue
		}
		if !present[stream.Name] {
			report.Failures = append(report.Failures, missingFinding(stream))
			continue
		}
		info, unknown := presentInfo(ctx, conn, stream.Name)
		if unknown != "" {
			report.Unknown = append(report.Unknown, unknown)
			continue
		}
		for _, difference := range streamset.Drift(stream, info) {
			report.Failures = append(report.Failures, Finding{Stream: stream.Name, What: difference.String()})
		}
	}
	return report
}

// Update makes every declared stream that is missing on conn and updates each that is there, but
// the hold's barrier, which is not its, and an opt-in store (streamset.Stream.OptIn), which it only
// updates. A stream of the topology table (streamset.Stream.Row) it
// applies by the topology service's own rules (internal/topology.Apply), and makes none of its
// consumers: it makes a missing one with the row's configuration, raises a limit or a replica
// count below the row's, sets the row's subjects, metadata and fixed settings, and removes a
// source, a mirror, a republish and a subject transform; a difference Apply leaves as the hub holds
// it, a limit above the row's or a retention among them, stops it with Apply's refusal, after the
// changes Apply made. Every other stream it makes with the build's configuration and raises by today's
// reconcile rules (streamset.Ensure): the notification stream's subjects only added, its limits
// only raised and its envoy_stream_id kept; a bucket's copies raised and the session bucket's age
// set. A missing copied bucket (streamset.Stream.Copied) it does not make: it reports it missing,
// naming the commands that can (copiedMissing), and goes on. At the first
// other stream with any other difference
// (streamset.Difference.Raise) it stops, naming the stream and the setting, and leaves that stream
// as it is. An error that stops a create or update is a failure or UNKNOWN as Report.stop reads
// it. A stream of the topology table is missing when Apply's own read of its info finds none; an
// opt-in one and any other is read from the account's stream names (presentStreams). It runs as the operator inside a
// hold, whose grant holds those creates and updates, and refuses to run unless phase reads the hold
// row held (ErrWrongPhase). Outside a hold, beside an auth service whose broker's
// BROKER_NATS_STREAMS_OPERATOR_MADE is true, only the topology service's grant holds a stream
// create or update, each naming a stream of its table (natsgrant.Topology): a create or an update
// carries a configuration of the caller's choosing, whose republish could write any subject. So
// Update and the topology Job are the makers of the table's streams, by the same rules.
func Update(ctx context.Context, conn *nats.Conn, settings streamset.Settings, phase Phase) (Report, error) {
	if err := requirePhase(ctx, "streams update", phase, natsgrant.OperatorPhaseHeld); err != nil {
		return Report{}, err
	}
	js, err := conn.JetStream(nats.MaxWait(RequestWait))
	if err != nil {
		return Report{}, err
	}
	present, unknown := presentStreams(ctx, conn)
	if unknown != "" {
		return Report{Unknown: []string{unknown}}, nil
	}
	var report Report
	for _, stream := range streamset.Declared(settings) {
		if stream.Transient || (stream.OptIn() && !present[stream.Name]) {
			continue
		}
		if stream.Row != nil {
			if !applyRow(ctx, conn, *stream.Row, &report) {
				return report, nil
			}
			continue
		}
		before, unknown := readStream(ctx, conn, stream, present)
		if unknown != "" {
			report.Unknown = append(report.Unknown, unknown)
			return report, nil
		}
		if before.missing && stream.Copied {
			report.Failures = append(report.Failures, missingFinding(stream))
			continue
		}
		for _, difference := range before.drift {
			if !difference.Raise {
				report.Failures = append(report.Failures, Finding{Stream: stream.Name, What: difference.String() + ": streams update does not change this setting"})
				return report, nil
			}
		}
		if !before.missing && len(before.drift) == 0 {
			continue
		}
		if err := streamset.Ensure(ctx, conn, js, stream); err != nil {
			report.stop(stream.Name, err, &write{before: before, read: func() (reading, string) { return readAgain(ctx, conn, stream) }})
			return report, nil
		}
		report.Changes = append(report.Changes, changeFrom(stream.Name, before, reading{}))
	}
	return report, nil
}

// applyRow applies row, a store of the topology table, on conn by the topology service's own rules
// (reconcile.Apply), with no consumer, and adds to report each change Apply made, a stream it made
// as Made, then each error Apply joined (reconcile.Errors) as Report.stop reads it. It reports
// whether update goes on past the row.
func applyRow(ctx context.Context, conn *nats.Conn, row topology.Store, report *Report) bool {
	row.Consumers = nil
	changes, err := reconcile.Apply(ctx, conn, []topology.Store{row})
	for _, change := range changes {
		what := change.String()
		if change == (reconcile.Change{Stream: row.Name()}) {
			what = Made
		}
		report.Changes = append(report.Changes, Finding{Stream: change.Stream, What: what})
	}
	for _, failure := range reconcile.Errors(err) {
		report.stop(row.Name(), failure, nil)
	}
	return err == nil
}

// reading is how update reads a stream: missing from the account's stream names, or present with
// drift, its differences from the declared stream (streamset.Drift).
type reading struct {
	missing bool
	drift   []streamset.Difference
}

// same reports whether r and other read the stream alike.
func (r reading) same(other reading) bool {
	return r.missing == other.missing && slices.Equal(r.drift, other.drift)
}

// readStream reads stream as update reads it: missing when present, the account's stream names
// (presentStreams), does not hold it, and otherwise its drift, from its info (presentInfo); unknown
// names why a read failed.
func readStream(ctx context.Context, conn *nats.Conn, stream streamset.Stream, present map[string]bool) (reading, string) {
	if !present[stream.Name] {
		return reading{missing: true}, ""
	}
	info, unknown := presentInfo(ctx, conn, stream.Name)
	if unknown != "" {
		return reading{}, unknown
	}
	return reading{drift: streamset.Drift(stream, info)}, ""
}

// readAgain reads stream once more as update read it before its write: the account's stream names,
// then readStream.
func readAgain(ctx context.Context, conn *nats.Conn, stream streamset.Stream) (reading, string) {
	present, unknown := presentStreams(ctx, conn)
	if unknown != "" {
		return reading{}, unknown
	}
	return readStream(ctx, conn, stream, present)
}

// Made is the finding of a stream update made, which the writer hold's postcheck reads as the
// stream recreated.
const Made = "made"

// changeFrom is the change a write made to stream, read as before ahead of it and as now after it:
// Made for a stream that was missing, and for one that was present, "raised: " each difference
// before held that now no longer holds.
func changeFrom(stream string, before, now reading) Finding {
	if before.missing {
		return Finding{Stream: stream, What: Made}
	}
	var raised []streamset.Difference
	for _, difference := range before.drift {
		if !slices.Contains(now.drift, difference) {
			raised = append(raised, difference)
		}
	}
	return Finding{Stream: stream, What: "raised: " + differences(raised)}
}

// write is a write streamset.Ensure sent: the stream as update read it before (before), and read,
// which reads it again the same way (readAgain).
type write struct {
	before reading
	read   func() (reading, string)
}

// PlacementCode is JetStream's error code for a stream it cannot place (nats-server's
// JSClusterNoPeersErrF, "no suitable peers for placement"), which it answers to the create or the
// raise itself, never to a read after it. stop fails it without reading the stream again, which
// rests on streamset.Ensure sending no request that can draw it after a write streamset.Drift
// reads: the session bucket's age update keeps the copies, and a start's move of the role lanes
// touches only consumers and messages.
const PlacementCode = 10005

// answered reports whether err holds the hub's own answer refusing a request (*nats.APIError from
// streamset.Ensure, *reconcile.APIError from Apply) or Apply's refusal of a difference
// (*reconcile.Refusal), and no request that drew no answer (bus.Unanswered): bus joins an update
// that drew none with the answer to the read after it exactly when bus.Unanswered holds. Apply's
// write answered "temporarily unavailable" (*reconcile.UnansweredWrite) is no answer either: the
// leader the hub chooses next can still make it.
func answered(err error) bool {
	var unanswered *reconcile.UnansweredWrite
	if bus.Unanswered(err) || errors.As(err, &unanswered) {
		return false
	}
	var legacy *nats.APIError
	var answer *reconcile.APIError
	var refusal *reconcile.Refusal
	return errors.As(err, &legacy) || errors.As(err, &answer) || errors.As(err, &refusal)
}

// stop adds err, an error that stopped update on stream, to r. It is a failure only when the write
// made nothing that streamset.Drift reads: err is answered, and it is Apply's (w is nil: Apply's
// errors are its write's own answer or a read before it), a placement refusal (PlacementCode), or
// a streamset.Ensure error after which w reads the stream as before. Ensure's error can hold the
// answer to a read made after its write landed (bus waits for a new stream's leader and its
// copies, and wraps that read's answer), so a stream that reads otherwise now was changed: stop
// records the change (changeFrom) and the stop is UNKNOWN. A stream gone after its write, one that
// cannot be read again and an error that is not answered are UNKNOWN, since a write whose answer
// was lost may have landed.
func (r *Report) stop(stream string, err error, w *write) {
	unknown := func(why string) { r.Unknown = append(r.Unknown, stream+": "+err.Error()+why) }
	if !answered(err) {
		unknown("")
		return
	}
	var refused *nats.APIError
	settled := w == nil || (errors.As(err, &refused) && refused.ErrorCode == PlacementCode)
	if !settled {
		now, unread := w.read()
		switch {
		case unread != "":
			unknown("; reading it again: " + unread)
			return
		case now.missing && !w.before.missing:
			unknown("; read again, it is missing")
			return
		case !now.same(w.before):
			r.Changes = append(r.Changes, changeFrom(stream, w.before, now))
			unknown("; read again, it is changed, so the write landed")
			return
		}
	}
	r.Failures = append(r.Failures, Finding{Stream: stream, What: err.Error(), Err: err})
}

func differences(drift []streamset.Difference) string {
	parts := make([]string, len(drift))
	for index, difference := range drift {
		parts[index] = difference.String()
	}
	return strings.Join(parts, "; ")
}
