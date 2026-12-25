// Package streams is envoy-infra's streams commands: every JetStream stream Envoy declares
// (internal/streamset) is made at deploy time by the operator, since beside the NATS auth service
// whose broker's BROKER_NATS_STREAMS_OPERATOR_MADE is true no other client may create or change
// one (natsgrant.ForCallout) and every start there only reads its streams
// (bus.StreamsOperatorMadeEnvVar). Three functions, one per word of `envoy-infra streams`.
// Check is this package's own word (Command). Update and Census run inside a hold: the writer hold
// registers `streams update` and `streams census` as its held commands, runs these functions
// inside a hold of their workflow, and writes the hold journal's intent, done and stop entries.
//
//   - Check, run by each deploy, unattended, as the measurement job's user: it reads each declared
//     stream and reports what drifted, naming the stream, and sends no create and no update.
//   - Update, as the operator inside a hold: it applies each stream of the topology table by the
//     topology service's own rules (internal/topology.Apply), makes every other missing declared
//     bucket with the build's configuration and raises its copies, and stops on any other
//     difference.
//   - Census, as the operator inside a hold: it lists every stream and consumer and removes what the
//     declared set does not name, a consumer only from a stream at limits retention, and updates each
//     declared stream the hold's preflight does not read back to the build's configuration when the
//     server writes it with no client; one the preflight reads it updates only to limits retention,
//     since the preflight refuses such a stream before any held command runs (Census).
//
// Each operator command reads the hold's phase first and refuses, naming it, any phase but its own
// (ErrWrongPhase), so a deploy during a hold changes nothing.
package streams

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nats-io/nats.go"

	deny "github.com/sjawhar/envoy/infra/topology"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/holdrecord"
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
	// What is the finding: "missing", a setting's difference, "made", "raised", "removed" and so on.
	What string
	// Err is the error a failure came from, kept whole so a caller can read the hub's own answer
	// with errors.As, and nil for a finding no error made. An update's failure holds one of the
	// types answered reads: *nats.APIError, *reconcile.APIError or *reconcile.Refusal. What already
	// holds its text; String prints What alone.
	Err error
}

func (f Finding) String() string {
	if f.Consumer != "" {
		return fmt.Sprintf("%s consumer %s: %s", f.Stream, f.Consumer, f.What)
	}
	return f.Stream + ": " + f.What
}

// Report is what one command found and did.
type Report struct {
	// Failures are what makes the run fail, each named: a missing stream, a drift, an undeclared
	// stream.
	Failures []Finding
	// Changes are what the run made, raised, updated or removed.
	Changes []Finding
	// Unknown is what the run could not read, each naming why: a run with any is UNKNOWN, never
	// clean.
	Unknown []string
	// Left are what the run left as it was on purpose, each named with why: what a row of the
	// topology table leaves owed to its owner or to another step, a stream of its retired list, and
	// each consumer a census does not delete (Census). They are neither a change nor a failure.
	Left []Finding
	// Pages are what needs a person though it fails no run, such as the lanes an update was given and
	// could not capture. Lines leaves them out: the command prints them on its standard error.
	Pages []Finding
	// Infos are the hub's own CONSUMER.INFO answers of the declared consumers a census deletes, each
	// read before the delete, which leaves no other record of the consumer's settings and position.
	Infos []Finding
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

// Lines are r as the command prints it: one line for each consumer's info, change, thing left,
// failure and unknown read, and a last line, CLEAN, FAIL or UNKNOWN.
func (r Report) Lines() []string {
	var lines []string
	for _, info := range r.Infos {
		lines = append(lines, "INFO "+info.String())
	}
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
const copiedMissing = "missing: a copied bucket, which only `envoy-infra buckets create` makes; update makes none"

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
// is missing and every difference from the build's configuration: a row of the topology table's by
// the topology service's own rules (internal/topology.Check), any other stream's by
// streamset.Drift. What a row leaves owed (reconcile.Difference.Owed) is Report.Left's, and no
// failure, but for a missing stream the writer hold protects (owedMissing). A missing stream is
// read from the account's stream names (presentStreams), not asked for its info; a missing copied
// bucket's line names `envoy-infra buckets create`. The hold's barrier, which the hold makes and
// removes, is not read, nor is a row's consumer, which `envoy-infra topology check` reads. It sends
// no create and no update: it runs, unattended, as the measurement job's user (natsgrant.Measure,
// answered through ForCallout), whose grant holds the stream names, every stream's info and no
// write. A read that draws no answer, or that the grant refuses, is UNKNOWN, never a pass.
func Check(ctx context.Context, conn Requester, settings streamset.Settings) Report {
	present, unknown := presentStreams(ctx, conn)
	if unknown != "" {
		return Report{Unknown: []string{unknown}}
	}
	var report Report
	for _, stream := range streamset.Declared(settings) {
		switch {
		case stream.Transient:
		case !present[stream.Name]:
			if stream.Row != nil && stream.Row.Unresolved() {
				report.owedMissing(stream.Name, "missing: owed, "+reconcile.UnresolvedReason(*stream.Row))
				continue
			}
			report.Failures = append(report.Failures, missingFinding(stream))
		case stream.Row != nil:
			checkRow(ctx, conn, *stream.Row, &report)
		default:
			info, unknown := presentInfo(ctx, conn, stream.Name)
			if unknown != "" {
				report.Unknown = append(report.Unknown, unknown)
				continue
			}
			for _, difference := range streamset.Drift(stream, info) {
				report.Failures = append(report.Failures, Finding{Stream: stream.Name, What: difference.String()})
			}
		}
	}
	return report
}

// owedMissing adds stream, missing while its row waits for an input, to what the run left, but a
// stream the writer hold protects (streamset.HoldStreams) to its failures: a hub holds each of those,
// so a missing one is a lost stream, whatever its row waits for.
func (r *Report) owedMissing(stream, what string) {
	finding := Finding{Stream: stream, What: what}
	if slices.Contains(streamset.HoldStreams(), stream) {
		r.Failures = append(r.Failures, finding)
		return
	}
	r.Left = append(r.Left, finding)
}

func checkRow(ctx context.Context, conn Requester, row topology.Store, report *Report) {
	row.Consumers = nil
	differences, err := reconcile.Check(ctx, conn, []topology.Store{row})
	for _, difference := range differences {
		finding := Finding{Stream: difference.Stream, What: difference.String()}
		if difference.Owed != "" {
			report.Left = append(report.Left, finding)
			continue
		}
		report.Failures = append(report.Failures, finding)
	}
	if err != nil {
		report.Unknown = append(report.Unknown, err.Error())
	}
}

// Update makes every stream of declared that is missing on conn and updates each that is there, but
// the hold's barrier, which is not its. A stream of the topology table (streamset.Stream.Row) it
// applies by the topology service's own rules as held provisioning (internal/topology.Apply), its
// consumers left to the census: it makes a missing one with the row's configuration, a reserved
// one included, raises a limit or a replica count below the row's, sets the row's subjects,
// metadata and fixed settings, and removes a source, a mirror, a subject transform and a republish
// the row does not declare; a difference Apply leaves as the hub holds it, a limit above the row's
// or a retention among them, stops it with Apply's refusal, after the changes Apply made. What
// Apply leaves owed is Report.Left's, but for a missing stream the writer hold protects
// (owedMissing). The one other kind of stream, a bucket the table does not
// declare, it makes with the build's configuration and raises to the deployment's copies
// (streamset.Ensure); at any other difference of it (streamset.Difference.Raise) it stops, naming
// the stream and the setting, and leaves that stream as it is. A missing copied bucket
// (streamset.Stream.Copied) it does not make: it reports it missing, naming `envoy-infra buckets
// create`, and goes on, since only that command makes one, with no hold, and only the hold's
// `buckets recreate` and `buckets restore` make one again.
//
// It lowers no limit. Before it sends any create or update it refuses the run where a declaration
// lowers a limit below the last ledger records (loweredDeclarations), as `streams lower` alone may,
// and where a row adds a capture of a protected family (gatedCaptures). It records in ledger the
// limits it is about to set before the first of them, and those of each stream it applied whole
// once the hub has taken them.
//
// An error that stops a create or update is a failure or UNKNOWN as Report.stop reads it. A stream
// of the topology table is missing when Apply's own read of its info finds none; any other is read
// from the account's stream names (presentStreams). It runs as the operator inside a hold, whose
// grant holds those creates and updates, and refuses to run unless phase reads the hold row held
// (ErrWrongPhase). No grant outside a hold holds a stream create or update, ENVOY_MEASURE's
// included: a create or an update carries a configuration of the caller's choosing, whose republish
// could write any subject, so once the topology service loses its stream calls
// (natsgrant.ForCallout) this is the one maker of the table's streams.
func Update(ctx context.Context, conn *nats.Conn, declared []streamset.Stream, phase Phase, ledger Ledger) (report Report, err error) {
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
	recorded, err := ledger.Limits(ctx)
	if err != nil {
		return Report{}, fmt.Errorf("streams update: read the limits the hold journals record: %w", err)
	}
	refused, unknown := gatedCaptures(ctx, conn, declared)
	if unknown != "" {
		return Report{Unknown: []string{unknown}}, nil
	}
	report = Report{Failures: append(refused, loweredDeclarations(declared, present, recorded)...)}
	if len(report.Failures) > 0 {
		return report, nil
	}
	intended, confirmed := map[string]holdrecord.Limits{}, map[string]holdrecord.Limits{}
	for _, stream := range declared {
		left := !present[stream.Name] && (stream.Copied || stream.Row != nil && stream.Row.Unresolved())
		if !stream.Transient && !left {
			intended[stream.Name] = DeclaredLimits(stream)
		}
	}
	if err := ledger.Intend(ctx, intended); err != nil {
		return Report{}, fmt.Errorf("streams update: record the limits it is about to set: %w", err)
	}
	defer func() {
		if recording := ledger.Applied(ctx, confirmed); recording != nil {
			err = errors.Join(err, fmt.Errorf("streams update: record the limits it set: %w", recording))
		}
	}()
	for _, stream := range declared {
		if stream.Transient {
			continue
		}
		if stream.Row != nil {
			switch applyRow(ctx, conn, *stream.Row, &report) {
			case rowStopped:
				return report, nil
			case rowApplied:
				confirmed[stream.Name] = DeclaredLimits(stream)
			}
			continue
		}
		before, unknown := readStream(ctx, conn, stream, present)
		if unknown != "" {
			report.Unknown = append(report.Unknown, unknown)
			return report, nil
		}
		for _, difference := range before.drift {
			if !difference.Raise {
				report.Failures = append(report.Failures, Finding{Stream: stream.Name, What: difference.String() + ": streams update does not change this setting"})
				return report, nil
			}
		}
		if before.missing || len(before.drift) > 0 {
			if err := streamset.Ensure(ctx, conn, js, stream); err != nil {
				report.stop(stream.Name, err, &write{before: before, read: func() (reading, string) { return readAgain(ctx, conn, stream) }})
				return report, nil
			}
			report.Changes = append(report.Changes, changeFrom(stream.Name, before, reading{}))
		}
		confirmed[stream.Name] = DeclaredLimits(stream)
	}
	return report, nil
}

// provision is how update applies the table's rows: the stack's held provisioning, which makes a
// reserved row's missing stream and updates one the hub holds.
var provision = reconcile.Options{Provision: true}

// gatedCaptures are the failures of the rows of declared that update would add a capture of a
// protected family to (deny.GatedBy), read from the hub as Apply reads it (reconcile.AddedCaptures),
// and a non-empty unknown for a read that failed. The topology Job adds one only after it has read
// the family's deny back; update has no such read, so it adds none.
func gatedCaptures(ctx context.Context, conn *nats.Conn, declared []streamset.Stream) (refused []Finding, unknown string) {
	var rows []topology.Store
	for _, stream := range declared {
		if stream.Row != nil {
			rows = append(rows, *stream.Row)
		}
	}
	added, err := reconcile.AddedCaptures(ctx, conn, rows, provision)
	if err != nil {
		return nil, err.Error()
	}
	for _, capture := range added {
		if families := deny.GatedBy(capture.Subjects); len(families) > 0 {
			refused = append(refused, Finding{Stream: capture.Stream, What: "its row adds captures of " + strings.Join(families, ", ") +
				", and streams update reads no deny of these families, so it adds none and sends no create or update"})
		}
	}
	return refused, ""
}

type rowOutcome int

const (
	rowStopped rowOutcome = iota
	rowAbsent
	rowApplied
)

// applyRow applies row, a store of the topology table, on conn by the topology service's own rules
// (reconcile.Apply), with no consumer, and adds to report each change Apply made, each it left owed
// (Report.Left), then each error Apply joined (reconcile.Errors) as Report.stop reads it. An error
// that is no refusal beside a change Apply made is a read after the write landed, so it is UNKNOWN,
// whatever the hub answered it. Update goes on past an absent store: a missing copied bucket, and one
// whose limits are owed.
func applyRow(ctx context.Context, conn *nats.Conn, row topology.Store, report *Report) rowOutcome {
	row.Consumers = nil
	changes, err := reconcile.Apply(ctx, conn, []topology.Store{row}, provision)
	landed, outcome := false, rowApplied
	for _, change := range changes {
		finding := Finding{Stream: change.Stream, What: change.String()}
		switch {
		case change.Owed != "" && change.Field == "":
			report.owedMissing(change.Stream, change.String())
			outcome = rowAbsent
			continue
		case change.Owed != "":
			report.Left = append(report.Left, finding)
			continue
		case change.Field == "":
			finding.What = Made
		}
		landed = true
		report.Changes = append(report.Changes, finding)
	}
	for _, failure := range reconcile.Errors(err) {
		var missing *reconcile.MissingBucket
		if errors.As(failure, &missing) {
			report.Failures = append(report.Failures, Finding{Stream: row.Name(), What: copiedMissing})
			return rowAbsent
		}
		outcome = rowStopped
		var refusal *reconcile.Refusal
		if landed && !errors.As(failure, &refusal) {
			report.Unknown = append(report.Unknown, row.Name()+": "+failure.Error()+"; its write landed")
			continue
		}
		report.stop(row.Name(), failure, nil)
	}
	return outcome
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
// raise itself, never to a read after it, so stop fails it without reading the stream again.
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
// made nothing that streamset.Drift reads: err is answered, and it is Apply's (w is nil: applyRow
// hands stop only its write's own answer or a read before it), a placement refusal (PlacementCode),
// or a streamset.Ensure error after which w reads the stream as before. Ensure's error can hold the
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
