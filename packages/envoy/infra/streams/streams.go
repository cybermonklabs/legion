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
//   - Update, as the operator inside a hold: it makes a missing protected stream, or a missing
//     ENVOY_MEASURE, with the build's configuration and raises one by today's reconcile rules, and
//     stops on any other difference.
//   - Census, as the operator inside a hold: it lists every stream and consumer and removes what the
//     declared set does not name, and updates each declared stream the hold's preflight does not
//     read (ENVOY_MEASURE and the Legion task bucket) back to the build's configuration when the
//     server writes it with no client; one the preflight reads it updates nowhere, since the
//     preflight refuses such a stream before any held command runs (Census).
//
// Each operator command reads the hold's phase first and refuses, naming it, any phase but its own
// (ErrWrongPhase), so a deploy during a hold changes nothing.
package streams

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"

	"github.com/nats-io/nats.go"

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
	// Err is the error a failure came from, kept whole so a caller can read the server's own answer
	// (errors.As to *nats.APIError, its ErrorCode), and nil for a finding no error made. What
	// already holds its text; String prints What alone.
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
	// Left are what the run left as it was on purpose, each named with why: a consumer of a family
	// whose store is gone (the gone names CensusInput.RecordedFreshNames reads). They are neither a
	// change nor a failure.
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
func presentStreams(ctx context.Context, conn *nats.Conn) (map[string]bool, string) {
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
func presentInfo(ctx context.Context, conn *nats.Conn, name string) (streamset.Info, string) {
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
// names (presentStreams), not asked for its info; a missing copied bucket's line names `envoy-infra
// buckets create`. The hold's barrier, which the hold makes and removes, is not read. It sends no
// create and no update: it runs, unattended, as the measurement job's user (natsgrant.Measure,
// answered through ForCallout), whose grant holds the stream names, every stream's info and no
// write. A read that draws no answer, or that the grant refuses, is UNKNOWN, never a pass.
func Check(ctx context.Context, conn *nats.Conn, settings streamset.Settings) Report {
	present, unknown := presentStreams(ctx, conn)
	if unknown != "" {
		return Report{Unknown: []string{unknown}}
	}
	var report Report
	for _, stream := range streamset.Declared(settings) {
		if stream.Transient {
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

// Update makes every store of the declared set that is missing on conn, with its row's
// configuration and the topology stamps the row carries (streamset.Declared takes both from
// topology.DeclaredFor at the settings' session age and copies), and raises each that is there
// (streamset.Ensure): its copies, and its byte, message, per-subject message and age limits
// wherever the row's value raises them, on the notification stream, the buckets and every other
// stream alike; the notification stream's subjects only added and its envoy_stream_id kept. Then it
// stamps each store that is there and does not carry its row's stamps, a store that needed no
// raise among them, with one update of its configuration as read, every other setting and metadata
// key (envoy_stream_id among them) kept: envoy.topology.version (topology.VersionMetadataKey) is
// topology.Version, envoy.topology.inputs (topology.InputsMetadataKey) the digest of the session
// age and the copies settings give (topology.InputsDigest), the pair `streams lower` and `streams
// update` bind to (writerhold's streamsBinding), and on the notification stream
// topology.StreamGeneration, above
// every owning build's generation. Before it sends any store create or update it reads every
// declared store that is there and refuses, naming each store, the setting and both values, every
// limit the build's value would lower, a limit of 0 or less being no limit, above every finite one,
// and every support flag nats-server changes on no update (streamset.Lowerings): a refused run
// changes no store. A missing copied bucket (streamset.Stream.Copied) it does not make: it reports
// it missing, naming `envoy-infra buckets create`, and goes on, since only that command makes one,
// inside its own held workflows. It stops, naming the stream and the setting, at the first stream
// with any other difference (streamset.Difference), which only a census or a restore puts right. A
// missing stream is read from the account's stream names (presentStreams). It runs as the operator
// inside a hold, whose grant holds those creates and updates, and refuses to run unless phase reads
// the hold row held (ErrWrongPhase). No grant outside a hold holds a stream create or update: a
// create or an update carries a configuration of the caller's choosing, whose republish could write
// any subject. The barrier is not its. A row that sets subject_delete_marker_ttl it refuses before
// it sends any store create or update (markerFailures). Rows that include the mailbox also require
// a complete, runtime-disjoint inventory (mailboxProof) before any row is made, raised or stamped.
// Its exact republish and declared message TTL are preserved. Each create carries its row's
// allow_atomic, and each raise or stamp keeps the allow_atomic the store holds
// (streamset.Stream.CreateConfig, streamset.Info.UpdateConfig), and each keeps every source the
// store holds whole, a durable source's consumer among it. Once every row is made and raised, it
// adds each row's consumer source (streamset.Stream.Source) to a stream that holds none, with the
// first epoch's consumer on the origin (makeSource). It stops at a stream whose sources differ from
// that declaration in any other way, and at every other finding of it (streamset.JudgeSource), a
// leftover epoch consumer not proved safe among them: it replaces, removes and makes again no
// source and no epoch's consumer.
func Update(ctx context.Context, conn *nats.Conn, settings streamset.Settings, phase Phase) (Report, error) {
	return update(ctx, conn, streamset.Declared(settings), phase)
}

// topologyStampKeys are the metadata keys of a row's topology stamps, which makeAndRaiseRefusing
// brings a store that is there to.
var topologyStampKeys = []string{topology.VersionMetadataKey, topology.InputsMetadataKey, topology.StreamGenerationMetadataKey}

// update is Update over declared: after the phase check it refuses, naming each store and the
// setting, every row of declared that sets subject_delete_marker_ttl (markerFailures), before it
// reads or sends anything else, and with none it makes and raises each row (makeAndRaise).
func update(ctx context.Context, conn *nats.Conn, declared []streamset.Stream, phase Phase) (Report, error) {
	if err := requirePhase(ctx, "streams update", phase, natsgrant.OperatorPhaseHeld); err != nil {
		return Report{}, err
	}
	if failures := markerFailures("streams update", declared); len(failures) > 0 {
		return Report{Failures: failures}, nil
	}
	return makeAndRaise(ctx, conn, declared)
}

// makeAndRaise makes each row of declared that is missing on conn and raises each that is there,
// as Update says, after it refuses every lowering and immutable flag (streamset.Lowerings).
func makeAndRaise(ctx context.Context, conn *nats.Conn, declared []streamset.Stream) (Report, error) {
	return makeAndRaiseRefusing(ctx, conn, declared, streamset.Lowerings)
}

// makeAndRaiseRefusing is makeAndRaise with refused, the differences of a store that is there
// which it refuses before it sends any store create or update. A missing bucket that is not copied
// it makes with one create of its row's stream configuration, as nats.go makes a bucket's stream,
// so the create carries the row's metadata, its topology stamps among it, which nats.go's own
// bucket create would not (makeOrRaise). After a store's make or raise, a store that
// is there whose topology stamps (topologyStampKeys) differ from the ones its row's configuration
// carries gets one update of its configuration as read with those stamps set (stamp); a row that
// carries none stamps nothing. Then each row's consumer source is made or judged (makeSource).
func makeAndRaiseRefusing(ctx context.Context, conn *nats.Conn, declared []streamset.Stream, refused func(streamset.Stream, streamset.Info) []streamset.Difference) (Report, error) {
	if proof := mailboxProof(ctx, conn, declared); proof.ExitCode() != 0 {
		return proof, nil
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
	deployed := make(map[string]streamset.Info, len(present))
	for _, stream := range declared {
		if stream.Transient || !present[stream.Name] {
			continue
		}
		info, unknown := presentInfo(ctx, conn, stream.Name)
		if unknown != "" {
			report.Unknown = append(report.Unknown, unknown)
			return report, nil
		}
		deployed[stream.Name] = info
		for _, difference := range refused(stream, info) {
			report.Failures = append(report.Failures, Finding{Stream: stream.Name, What: refusal(difference)})
		}
	}
	if len(report.Failures) > 0 {
		return report, nil
	}
	for _, stream := range declared {
		if stream.Transient {
			continue
		}
		info, found := deployed[stream.Name]
		if !found && stream.Copied {
			report.Failures = append(report.Failures, missingFinding(stream))
			continue
		}
		var raise []streamset.Difference
		if found {
			for _, difference := range streamset.Drift(stream, info) {
				if !difference.Raise {
					why := "a census or a restore puts it right"
					if difference.Setting == streamset.SettingSources && stream.Source != nil {
						// The census keeps a row's consumer source whatever is wrong with it, so this
						// ends as lower's refusal of the source does (lowerSourceRefusals).
						why = "a restore or a new epoch puts it right"
					}
					report.Failures = append(report.Failures, Finding{Stream: stream.Name, What: difference.String() + ": update stops here; " + why})
					return report, nil
				}
				if difference.Setting == streamset.SettingSources {
					// A missing consumer source is makeSource's to add, once its origin is there.
					continue
				}
				raise = append(raise, difference)
			}
		}
		if !found || len(raise) > 0 {
			if err := makeOrRaise(ctx, conn, js, stream, found); err != nil {
				report.Failures = append(report.Failures, Finding{Stream: stream.Name, What: err.Error(), Err: err})
				return report, nil
			}
			what := "made"
			if found {
				what = "raised: " + differences(raise)
			}
			report.Changes = append(report.Changes, Finding{Stream: stream.Name, What: what})
		}
		stamped, err := stamp(ctx, conn, stream, info, found && len(raise) == 0)
		if err != nil {
			report.Failures = append(report.Failures, Finding{Stream: stream.Name, What: err.Error(), Err: err})
			return report, nil
		}
		if stamped != "" {
			report.Changes = append(report.Changes, Finding{Stream: stream.Name, What: stamped})
		}
	}
	for _, stream := range declared {
		if stream.Transient || stream.Source == nil {
			continue
		}
		changes, failures := makeSource(ctx, conn, stream)
		report.Changes = append(report.Changes, changes...)
		if len(failures) > 0 {
			report.Failures = append(report.Failures, failures...)
			return report, nil
		}
	}
	return report, nil
}

// makeSource is update's work on the consumer source of stream (streamset.Stream.Source), once
// every row is made and raised. It reads the stream whole and its origin's side (sourceReading),
// and judges them (streamset.JudgeSource), each leftover epoch consumer among them. On a stream
// that holds no source and whose leftovers are proved safe it makes the first epoch's consumer on
// the origin, at sequence 1 in the declared shape at the origin's copies, once the origin's
// assignment holds those copies (internal/topology.AwaitStreamAssignment), with one raw durable
// create, $JS.API.CONSUMER.DURABLE.CREATE.<origin>.<name>, the create the held operator's grant
// names (natsgrant.Operator), whose create action the server refuses where a consumer of that name
// holds another configuration; then it adds the first epoch's source to the stream with one update
// of its configuration as read, every other setting kept (streamset.Info.UpdateConfig). Every other
// finding it returns as a failure and changes nothing: update replaces, removes and makes again no
// source and no epoch's consumer. A stream it cannot find was reported where it was made.
func makeSource(ctx context.Context, conn *nats.Conn, stream streamset.Stream) (changes, failures []Finding) {
	source := stream.Source
	fail := func(err error) []Finding {
		return []Finding{{Stream: stream.Name, What: "its consumer source: " + err.Error(), Err: err}}
	}
	info, found, err := StreamInfo(ctx, conn, stream.Name)
	if err != nil {
		return nil, fail(err)
	}
	if !found {
		return nil, nil
	}
	reading, found, err := sourceReading(ctx, conn, stream, info)
	if err == nil && !found {
		err = fmt.Errorf("its origin %s is missing", source.Origin)
	}
	if err != nil {
		return nil, fail(err)
	}
	findings := streamset.JudgeSource(stream, info, reading)
	if len(findings) != 1 || !findings[0].Missing {
		return nil, sourceFailures(stream, findings, "update stops here; it replaces, removes or makes again no source and no epoch's consumer")
	}
	if copies := reading.Origin.Config.Replicas; copies > 1 {
		// The origin may have been made in this run: its consumer of as many copies waits for the
		// assignment to hold them, as internal/topology's Apply waits.
		if err := reconcile.AwaitStreamAssignment(ctx, conn, source.Origin, copies); err != nil {
			return nil, fail(fmt.Errorf("make consumer %s on %s: %w", source.ConsumerName(1), source.Origin, err))
		}
	}
	consumer := source.Consumer(1, 1, reading.Origin.Config.Replicas)
	create := reconcile.ConsumerRequest{Stream: source.Origin, Config: consumer, Action: "create"}
	if err := Request(ctx, conn, "$JS.API.CONSUMER.DURABLE.CREATE."+source.Origin+"."+consumer.Durable, create, nil); err != nil {
		return nil, fail(fmt.Errorf("make consumer %s on %s: %w", consumer.Durable, source.Origin, err))
	}
	changes = []Finding{{Stream: source.Origin, Consumer: consumer.Durable, What: "made"}}
	update := info.UpdateConfig(info.Config)
	update.Sources = []topology.WireSource{source.Source(1)}
	if err := streamset.StreamAPI(ctx, conn, "UPDATE", stream.Name, update, nil); err != nil {
		return changes, fail(fmt.Errorf("add its source: %w", err))
	}
	return append(changes, Finding{Stream: stream.Name, What: "source added: " + findings[0].Declared}), nil
}

// sourceReading reads, on conn, the origin's side of stream's consumer source
// (streamset.SourceReading), info the stream as read: the origin whole (StreamInfo) and, only where
// it is found, its consumers, typed and key by key (listConsumers), and, only where a leftover is
// among them (streamset.Leftovers), every stream of the account (ListStreams), whose subjects a
// leftover's deliver subject must miss. It is what makeSource and lower judge a source by.
func sourceReading(ctx context.Context, conn *nats.Conn, stream streamset.Stream, info streamset.Info) (reading streamset.SourceReading, found bool, err error) {
	origin := stream.Source.Origin
	reading.Origin, found, err = StreamInfo(ctx, conn, origin)
	if err != nil || !found {
		return reading, found, err
	}
	if reading.Consumers, reading.Configs, err = listConsumers(ctx, conn, origin); err != nil {
		return reading, true, err
	}
	if len(streamset.Leftovers(stream, info, reading.Configs)) > 0 {
		reading.Inventory, _, err = ListStreams(ctx, conn, nil)
	}
	return reading, true, err
}

// sourceFailures are findings, the ways the hub differs from stream's consumer source
// (streamset.JudgeSource), as failures, each naming the stream, or the origin and its consumer, and
// why the command leaves it.
func sourceFailures(stream streamset.Stream, findings []topology.SourceFinding, why string) []Finding {
	failures := make([]Finding, len(findings))
	for index, finding := range findings {
		failures[index] = Finding{Stream: stream.Name, What: finding.String() + ": " + why}
		if finding.Consumer != "" {
			failures[index] = Finding{Stream: stream.Source.Origin, Consumer: finding.Consumer, What: finding.String() + ": " + why}
		}
	}
	return failures
}

// makeOrRaise makes stream when it is missing (found false) or raises it (streamset.Ensure). A
// missing bucket that is not copied is made with one create of its row's stream configuration,
// metadata and allow_atomic and all (streamset.Stream.CreateConfig), rather than by its open,
// which drops both.
func makeOrRaise(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, stream streamset.Stream, found bool) error {
	if !found && stream.Bucket != nil && !stream.Copied {
		return streamset.StreamAPI(ctx, conn, "CREATE", stream.Name, stream.CreateConfig(), nil)
	}
	return streamset.Ensure(ctx, conn, js, stream)
}

// stamp brings stream's store, there now, to the topology stamps its row's configuration carries
// (topologyStampKeys): with read true, deployed is its configuration as read before this run, which
// changed nothing of it; otherwise the store is read again, since this run made or raised it. When
// a stamp differs it sends one update of that configuration with the row's stamps set, every other
// setting and metadata key kept, its allow_atomic among them (streamset.Info.UpdateConfig), and
// names what it set; it sends nothing, and answers "", for a store that carries them already or a
// row that carries none.
func stamp(ctx context.Context, conn *nats.Conn, stream streamset.Stream, deployed streamset.Info, read bool) (string, error) {
	want := map[string]string{}
	for _, key := range topologyStampKeys {
		if value := stream.Config.Metadata[key]; value != "" {
			want[key] = value
		}
	}
	if len(want) == 0 {
		return "", nil
	}
	info := deployed
	if !read {
		var found bool
		var err error
		if info, found, err = StreamInfo(ctx, conn, stream.Name); err != nil {
			return "", fmt.Errorf("read %s to stamp its topology: %w", stream.Name, err)
		}
		if !found {
			return "", fmt.Errorf("read %s to stamp its topology: stream not found", stream.Name)
		}
	}
	config := info.Config
	var set []string
	for _, key := range topologyStampKeys {
		if value, ok := want[key]; ok && config.Metadata[key] != value {
			set = append(set, fmt.Sprintf("metadata.%s is %q, want %q", key, config.Metadata[key], value))
		}
	}
	if len(set) == 0 {
		return "", nil
	}
	config.Metadata = maps.Clone(config.Metadata)
	if config.Metadata == nil {
		config.Metadata = map[string]string{}
	}
	maps.Copy(config.Metadata, want)
	if err := streamset.StreamAPI(ctx, conn, "UPDATE", stream.Name, info.UpdateConfig(config), nil); err != nil {
		return "", fmt.Errorf("stamp %s's topology: %w", stream.Name, err)
	}
	return "stamped: " + strings.Join(set, "; "), nil
}

// refusal is update's refusal of difference, a limit the build's value would lower or a support
// flag nats-server changes on no update, naming the setting and both values.
func refusal(difference streamset.Difference) string {
	why := "a lower limit deletes the stored messages past it, and update lowers no limit"
	if difference.Immutable {
		why = "nats-server changes no such setting of an existing store, and update deletes and makes no store again"
	}
	return difference.String() + ": update stops here, before it sends any store create or update: " + why
}

// markerFailures are command's failures of each row of declared whose configuration sets
// subject_delete_marker_ttl (markerFailure), in declared's order, and none when no row sets it.
func markerFailures(command string, declared []streamset.Stream) []Finding {
	var failures []Finding
	for _, stream := range declared {
		if failure, ok := markerFailure(command, stream.Name, stream.Config); ok {
			failures = append(failures, failure)
		}
	}
	return failures
}

// markerFailure is command's refusal of the store name whose configuration, config, sets
// subject_delete_marker_ttl (streamset.SubjectDeleteMarkers), and false for one that leaves it
// unset. With it set, nats-server stores a delete marker in the store with no client each time it
// removes a subject's last message by age, which no hold can fence, so a held command refuses such a
// store, whether its row or its configuration as read carries it, before it sends any store create
// or update: no reviewed row sets it.
func markerFailure(command, name string, config nats.StreamConfig) (Finding, bool) {
	markers, ok := streamset.SubjectDeleteMarkers(config)
	if !ok {
		return Finding{}, false
	}
	return Finding{Stream: name, What: markers.String() + ": nats-server stores a delete marker in this store with no client, which no hold fences; " + command + " sets it on no store, and sent no store create or update"}, true
}

func differences(drift []streamset.Difference) string {
	parts := make([]string, len(drift))
	for index, difference := range drift {
		parts[index] = difference.String()
	}
	return strings.Join(parts, "; ")
}
