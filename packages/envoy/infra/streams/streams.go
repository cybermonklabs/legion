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
//   - Update, as the operator inside a hold: it applies each stream of the topology table and its
//     declared consumers by the topology service's own rules (internal/topology.Apply), makes every
//     other missing declared bucket with the build's configuration and raises its copies, and stops
//     on any other difference.
//   - Census, as the operator inside a hold: it lists every stream and consumer and removes what the
//     declared set does not name, and updates each declared stream the hold's preflight does not
//     read back to the build's configuration when the server writes it with no client; one the
//     preflight reads it updates nowhere, since the preflight refuses such a stream before any held
//     command runs (Census).
//
// Each operator command reads the hold's phase first and refuses, naming it, any phase but its own
// (ErrWrongPhase), so a deploy during a hold changes nothing.
package streams

import (
	"github.com/sjawhar/envoy/internal/mutant"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nats-io/nats.go"

	deny "github.com/sjawhar/envoy/infra/topology"
	"github.com/sjawhar/envoy/infra/topologyrecord"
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
	// stream or consumer.
	Failures []Finding
	// Changes are what the run made, raised, updated or removed.
	Changes []Finding
	// Unknown is what the run could not read, each naming why: a run with any is UNKNOWN, never
	// clean.
	Unknown []string
	// Left are what the run left as it was on purpose, each named with why: what a row of the
	// topology table leaves owed to its owner or to another step, and a consumer of a family whose
	// store is gone (the gone names CensusInput.RecordedFreshNames reads). They are neither a change
	// nor a failure.
	Left []Finding
	// Pages are what needs a person though it fails no run, such as the lanes an update was given and
	// could not capture. Lines leaves them out: the command prints them on its standard error.
	Pages []Finding
	// Applied are the streams an update left as their declarations have them, but for what is owed and
	// a consumer's difference.
	Applied []string

	// owed and refused are an update's owed changes and the consumers' differences it refused, which
	// Left holds as text.
	owed    []reconcile.Change
	refused []error
}

// Outcome is how an update that ended with r ended as the topology record holds it: what it refused,
// what it left owed, and as failures what it could not read, each failure that is no refusal, and err,
// what ended the command after the update, nil for nothing.
func (r Report) Outcome(err error) topologyrecord.Outcome {
	ended := slices.Clone(r.refused)
	for _, failure := range r.Failures {
		if failure.Err == nil || mutant.On("text-outcome") {
			failure.Err = errors.New(failure.String())
		}
		ended = append(ended, failure.Err)
	}
	for _, unknown := range r.Unknown {
		ended = append(ended, errors.New(unknown))
	}
	return topologyrecord.OutcomeOf(r.owed, errors.Join(append(ended, err)...))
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
	finding := Finding{Stream: stream, What: what, Err: &reconcile.Refusal{Difference: reconcile.Difference{Stream: stream}, Reason: what}}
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

const updateCommand = "streams update"

// UpdateInput is what Update runs on.
type UpdateInput struct {
	Declared []streamset.Stream
	Phase    Phase
	Ledger   Ledger
	// Publishes reports whether the hold's connection may publish on subject, which decides the
	// declared consumers Update makes.
	Publishes func(subject string) bool
	// RetentionRow names the declared stream whose live retention Update sets to its row's, never
	// ENVOY_NOTIFICATIONS; empty for none.
	RetentionRow string
	// Lanes has Update capture the keyed lanes its rows declare (topology.Store.HeldSubjects). Without
	// it each stream keeps the lanes it holds and gains none.
	Lanes bool
	// LaneDeny reads whether lanes may be captured: whether the hub's static users and the deployed
	// auth service refuse each of them to every client but its own publisher. Lanes needs it.
	LaneDeny func(ctx context.Context, lanes []string) error
}

// Update makes every stream of in.Declared that is missing on conn and updates each that is there, but
// the hold's barrier, which is not its. A stream of the topology table (streamset.Stream.Row) it
// applies by the topology service's own rules as held provisioning (internal/topology.Apply): it makes
// a missing one with the row's configuration, a reserved one included, raises a limit or a replica
// count below the row's, sets the row's subjects, metadata and fixed settings, and removes a source, a
// mirror, a subject transform and a republish the row does not declare; a difference Apply leaves as
// the hub holds it, a limit above the row's or a retention among them, stops it with Apply's refusal,
// after the changes Apply made. What Apply leaves owed is Report.Left's, but for a missing stream the
// writer hold protects (owedMissing). The one other kind of stream, a bucket the table does not
// declare, it makes with the build's configuration and raises to the deployment's copies
// (streamset.Ensure); at any other difference of it (streamset.Difference.Raise) it stops, naming the
// stream and the setting, and leaves that stream as it is. A missing copied bucket
// (streamset.Stream.Copied) it does not make: it reports it missing, naming `envoy-infra buckets
// create`, and goes on, since only that command makes one, with no hold, and only the hold's `buckets
// recreate` and `buckets restore` make one again.
//
// It makes each declared consumer the hub lacks, from its declared start, and updates one it holds, by
// the same rules. A consumer's refused difference is Report.Left's and stops nothing, since no command
// makes a consumer again on a stream that stays. A consumer that is not the held operator's to make
// (UpdateInput.makes) it only reads: a missing one is owed to the topology Job.
//
// It changes a stream's retention in two cases, each by one update that is read back (SetRetention):
// ENVOY_NOTIFICATIONS', which a listener's setting can move, before anything else on that stream; and
// that of in.RetentionRow's row, once every consumer the row declares exists. It adds the keyed lanes
// only where in.Lanes is set (captureLanes).
//
// It lowers no limit. Before it sends any create or update it refuses the run where a declaration
// lowers a limit below the last in.Ledger records (loweredDeclarations), as `streams lower` alone may,
// and where a row adds a capture of a protected family (gate). It records in in.Ledger the limits it
// is about to set before the first of them, and those of each stream it applied whole once the hub
// has taken them.
//
// An error that stops a create or update is a failure or UNKNOWN as Report.stop reads it. A stream
// of the topology table is missing when Apply's own read of its info finds none; any other is read
// from the account's stream names (presentStreams). It runs as the operator inside a hold, whose
// grant holds those creates and updates, and refuses to run unless in.Phase reads the hold row held
// (ErrWrongPhase). No grant outside a hold holds a stream create or update, ENVOY_MEASURE's
// included: a create or an update carries a configuration of the caller's choosing, whose republish
// could write any subject, so once the topology service loses its stream calls
// (natsgrant.ForCallout) this is the one maker of the table's streams.
func Update(ctx context.Context, conn *nats.Conn, in UpdateInput) (report Report, err error) {
	declared, ledger := in.Declared, in.Ledger
	if err := requirePhase(ctx, updateCommand, in.Phase, natsgrant.OperatorPhaseHeld); err != nil {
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
	report.gate(ctx, conn, declared)
	report.Failures = append(report.Failures, loweredDeclarations(declared, present, recorded)...)
	if len(report.Unknown)+len(report.Failures) > 0 {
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
	if at := slices.IndexFunc(declared, func(stream streamset.Stream) bool { return stream.Name == in.RetentionRow }); at > 0 && !mutant.On("table-order") {
		// A row that fails ends the run, so the named one comes first.
		declared = slices.Concat(declared[at:at+1], declared[:at], declared[at+1:])
	}
	for _, stream := range declared {
		if stream.Transient {
			continue
		}
		if stream.Row != nil {
			switch applyRow(ctx, conn, *stream.Row, in, &report) {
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
				what := difference.String() + ": streams update does not change this setting"
				report.Failures = append(report.Failures, Finding{Stream: stream.Name, What: what, Err: &reconcile.Refusal{
					Difference: reconcile.Difference{Stream: stream.Name, Field: difference.Setting, Declared: difference.Want, Deployed: difference.Got}, Reason: what}})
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
		report.Applied = append(report.Applied, stream.Name)
	}
	return report, nil
}

// provision is how update applies the table's rows: the stack's held provisioning, which makes a
// reserved row's missing stream and updates one the hub holds.
var provision = reconcile.Options{Provision: true}

// gate adds to r a failure for each row of declared that update would add a capture of a protected
// family to (deny.GatedBy), read from the hub as Apply reads it (reconcile.AddedCaptures). The
// topology Job adds one only after it has read the family's deny back; update has no such read but the
// lanes' (UpdateInput.LaneDeny), and Apply adds no lane, so update adds none here.
func (r *Report) gate(ctx context.Context, conn *nats.Conn, declared []streamset.Stream) {
	var rows []topology.Store
	for _, stream := range declared {
		if stream.Row != nil {
			rows = append(rows, *stream.Row)
		}
	}
	added, err := reconcile.AddedCaptures(ctx, conn, rows, provision)
	if err != nil {
		r.Unknown = append(r.Unknown, err.Error())
		return
	}
	for _, capture := range added {
		families := strings.Join(deny.GatedBy(capture.Subjects), ", ")
		if families == "" {
			continue
		}
		why := "its row adds captures of " + families + ", and streams update reads no deny of these families, so it adds none and sends no create or update"
		difference := reconcile.Difference{Stream: capture.Stream, Field: "subjects", Declared: families, Deployed: "absent"}
		r.owed = append(r.owed, reconcile.Change{Stream: capture.Stream, Field: difference.Field, From: difference.Deployed, To: families, Owed: why, Owing: reconcile.OwedAdmissionRefused})
		r.Failures = append(r.Failures, Finding{Stream: capture.Stream, What: why, Err: &reconcile.Refusal{Difference: difference, Reason: why}})
	}
}

type rowOutcome int

const (
	rowStopped rowOutcome = iota
	rowAbsent
	rowApplied
)

// applyRow applies row, a store of the topology table, on conn by the topology service's own rules
// (reconcile.Apply), and adds to report each change Apply made, each it left owed (Report.Left), then
// each error Apply joined (reconcile.Errors) as Report.stop reads it. An error that is no refusal
// beside a change Apply made is a read after the write landed, so it is UNKNOWN, whatever the hub
// answered it. Update goes on past an absent store, a missing copied bucket or one whose limits are
// owed, and past a consumer's refused difference.
//
// Before Apply it sets ENVOY_NOTIFICATIONS back to its row's retention, and after it the retention of
// in.RetentionRow's row and the row's keyed lanes (captureLanes). The consumers that are not the held
// operator's to make it leaves out of the row Apply takes, and reads after it (leftConsumers).
func applyRow(ctx context.Context, conn *nats.Conn, row topology.Store, in UpdateInput, report *Report) rowOutcome {
	name, left := row.Name(), row
	made := func(consumer topology.Consumer) bool { return in.makes(name, consumer) }
	left.Consumers = slices.DeleteFunc(slices.Clone(row.Consumers), made)
	row.Consumers = slices.DeleteFunc(slices.Clone(row.Consumers), func(consumer topology.Consumer) bool { return !made(consumer) })
	if mutant.On("drop-consumers") {
		row.Consumers, left.Consumers = nil, nil
	}
	if mutant.On("every-retention") && name != bus.Stream {
		in.RetentionRow = name
	}
	switch {
	case name == bus.Stream && !mutant.On("leave-notifications"):
		if changed, ok := report.setRetention(ctx, conn, name, row.Config().Retention); !ok && !mutant.On("past-refused-retention") {
			return rowStopped
		} else if changed {
			report.Pages = append(report.Pages, Finding{Stream: name, What: "it stood at another retention than its row's, which a session listener's " +
				bus.NotificationsRetentionEnvVar + " (notificationsRetention) sets again unless it is changed"})
		}
	case name == in.RetentionRow && !report.consumersFor(ctx, conn, left):
		return rowStopped
	}
	if mutant.On("retention-first") && name == in.RetentionRow {
		report.setRetention(ctx, conn, name, row.Config().Retention)
	}
	changes, err := reconcile.Apply(ctx, conn, []topology.Store{row}, provision)
	failures := reconcile.Errors(err)
	if name == in.RetentionRow {
		failures = slices.DeleteFunc(failures, func(failure error) bool {
			var refusal *reconcile.Refusal
			return errors.As(failure, &refusal) && refusal.Consumer == "" && refusal.Field == retentionField
		})
	}
	landed, outcome := false, rowApplied
	for _, change := range changes {
		finding := Finding{Stream: change.Stream, Consumer: change.Consumer, What: change.String()}
		switch {
		case change.Owed != "" && change.Field == "":
			report.owed = append(report.owed, change)
			report.owedMissing(change.Stream, change.String())
			outcome = rowAbsent
			continue
		case change.Owed != "":
			report.owed = append(report.owed, change)
			report.Left = append(report.Left, finding)
			continue
		case change.Field == "":
			finding.What = Made
		}
		landed = true
		report.Changes = append(report.Changes, finding)
	}
	for _, failure := range failures {
		var missing *reconcile.MissingBucket
		var refusal *reconcile.Refusal
		switch {
		case errors.As(failure, &missing):
			report.Failures = append(report.Failures, Finding{Stream: name, What: copiedMissing, Err: failure})
			return rowAbsent
		case errors.As(failure, &refusal) && refusal.Consumer != "" && !mutant.On("stop-at-consumer"):
			report.refuseConsumer(refusal)
		case landed && !settled(failure):
			report.Unknown = append(report.Unknown, name+": "+failure.Error()+"; its write landed")
			outcome = rowStopped
		default:
			report.stop(name, failure, nil)
			outcome = rowStopped
		}
	}
	if outcome != rowApplied {
		return outcome
	}
	if name == in.RetentionRow {
		if _, ok := report.setRetention(ctx, conn, name, row.Config().Retention); !ok {
			return rowStopped
		}
	}
	if !report.leftConsumers(ctx, conn, left) || (in.Lanes || mutant.On("lanes-always")) && !report.captureLanes(ctx, conn, row, in.LaneDeny) {
		return rowStopped
	}
	report.Applied = append(report.Applied, name)
	return rowApplied
}

// settled reports whether failure is an answer to the write itself, which then changed nothing.
func settled(failure error) bool {
	var refusal *reconcile.Refusal
	var room *reconcile.RoomRefusal
	var answer *reconcile.APIError
	return errors.As(failure, &refusal) || errors.As(failure, &room) || errors.As(failure, &answer) && answer.ErrCode == PlacementCode
}

// makes reports whether Update makes and changes consumer, a declared consumer of stream. Only the
// topology service makes clickhouse-notifications, though the held grant holds the subject of its
// create, as it holds every consumer's of ENVOY_NOTIFICATIONS.
func (in UpdateInput) makes(stream string, consumer topology.Consumer) bool {
	if mutant.On("make-all") {
		return true
	}
	return (consumer.Config.Durable != topology.ClickHouseNotificationsDurable || mutant.On("apply-clickhouse")) && in.Publishes(reconcile.ConsumerUpdateSubject(stream, consumer.Config))
}

const onlyTheJob = "only the topology Job makes and changes this consumer"

// leftConsumers reads the consumers of left, a row whose stream the hub holds, that Update does not
// make: a missing one is owed to the topology Job, and each difference of one is refused. It reports
// whether the hub answered.
func (r *Report) leftConsumers(ctx context.Context, conn *nats.Conn, left topology.Store) bool {
	if len(left.Consumers) == 0 {
		return true
	}
	differences, err := reconcile.Check(ctx, conn, []topology.Store{left})
	if err != nil {
		r.Unknown = append(r.Unknown, err.Error())
		return false
	}
	for _, difference := range differences {
		switch {
		case difference.Consumer == "":
		case difference.Field == "":
			change := reconcile.Change{Stream: difference.Stream, Consumer: difference.Consumer, Owed: onlyTheJob, Owing: reconcile.OwedStoreUnmade}
			r.owed = append(r.owed, change)
			r.Left = append(r.Left, Finding{Stream: change.Stream, Consumer: change.Consumer, What: change.String()})
		default:
			r.refuseConsumer(&reconcile.Refusal{Difference: difference, Reason: onlyTheJob})
		}
	}
	return true
}

// refuseConsumer adds a consumer's difference that stays as the hub holds it, which ends no run.
func (r *Report) refuseConsumer(refusal *reconcile.Refusal) {
	r.refused = append(r.refused, refusal)
	r.Left = append(r.Left, Finding{Stream: refusal.Stream, Consumer: refusal.Consumer, What: refusal.Error()})
}

const retentionField = "retention"

// setRetention has the hub hold stream at retention want (SetRetention), and reports whether it
// changed it and whether the run goes on.
func (r *Report) setRetention(ctx context.Context, conn Requester, stream string, want nats.RetentionPolicy) (changed, ok bool) {
	read, found, err := reconcile.ReadStream(ctx, conn, stream)
	if err == nil && found {
		changed, err = SetRetention(ctx, conn, stream, want)
	}
	was := read.Config.Retention.String()
	if changed && (err == nil || !mutant.On("hide-landed")) {
		r.Changes = append(r.Changes, Finding{Stream: stream, What: "set retention from " + was + " to " + want.String()})
	}
	switch {
	case err == nil:
		return changed, true
	case !changed && answered(err):
		refusal := &reconcile.Refusal{Difference: reconcile.Difference{Stream: stream, Field: retentionField, Declared: want.String(), Deployed: was}, Reason: err.Error()}
		r.Failures = append(r.Failures, Finding{Stream: stream, What: refusal.Error(), Err: refusal})
	default:
		r.Unknown = append(r.Unknown, err.Error())
	}
	return changed, false
}

// consumersFor fails the run, before any write of left's row, where the row's retention is interest,
// its stream stands at another, and one of left's consumers, which Update does not make, is missing:
// an interest stream drops each message that no consumer wants.
func (r *Report) consumersFor(ctx context.Context, conn *nats.Conn, left topology.Store) bool {
	if mutant.On("no-consumers-for") {
		return true
	}
	stream := left.Name()
	read, found, err := reconcile.ReadStream(ctx, conn, stream)
	if err != nil {
		r.Unknown = append(r.Unknown, "read "+stream+": "+err.Error())
		return false
	}
	if want := left.Config().Retention; !found || want != nats.InterestPolicy || read.Config.Retention == want {
		return true
	}
	for _, consumer := range left.Consumers {
		_, found, err := reconcile.ReadConsumer(ctx, conn, stream, consumer.Config.Durable)
		if err != nil {
			r.Unknown = append(r.Unknown, "read consumer "+consumer.Config.Durable+" on "+stream+": "+err.Error())
			return false
		}
		if !found {
			refusal := &reconcile.Refusal{Difference: reconcile.Difference{Stream: stream, Consumer: consumer.Config.Durable},
				Reason: onlyTheJob + ", and " + stream + "'s retention changes to interest only once it exists"}
			r.Failures = append(r.Failures, Finding{Stream: stream, Consumer: consumer.Config.Durable, What: refusal.Error(), Err: refusal})
		}
	}
	return len(r.Failures) == 0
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
