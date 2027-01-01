package writerhold

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/infra/internal/flagerr"
	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/kvrecords"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/natsgrant"
)

// The writer hold's two stream commands, by their names in the hold's table.
const (
	CommandStreamsUpdate = "streams update"
	CommandStreamsCensus = "streams census"
)

// RecordedSessionConsumers reads the session consumers the hold records (KV_envoy_session_consumers),
// on nc, after the bucket barrier: the census takes each as a declared consumer. Its reader is
// envoy-infra consumer-names', which this build does not carry (CensusReaders).
type RecordedSessionConsumers func(ctx context.Context, nc *nats.Conn) ([]streams.ConsumerShape, error)

// ErrNoRecordReader is a census run with no reader of the recorded session consumers: it cannot
// tell a session's consumer from a planted one, so it is UNKNOWN rather than report either.
var ErrNoRecordReader = errors.New("this build passes the census no reader of the recorded session consumers")

const streamsUsage = `usage: envoy-infra streams update [--hold ID] --reason R [settings] <the hold's flags>
       envoy-infra streams census [--hold ID] --reason R [--family F]... [--listener-machine-id M]...
                                  [--daemon-consumer <name>=<filter>[,<filter>...]]...
                                  [settings] <the hold's flags>

The writer hold's two stream commands. update makes each missing protected stream with the build's
configuration, but the four that topology apply alone makes (KV_envoy_webhook_handled, with
--webhook-intake, and KV_envoy_session_records, KV_envoy_fanout and KV_envoy_fanout_liveness, which
wait for the hub's accounts), and raises each by a start's own rules, inside a streams-update hold;
census, once
the cutover row of the family session is done, reports each stream and consumer that the declared
set does not name or that differs from it, and changes and deletes none of them, inside a
streams-census, cutover or hub-restore hold. With no --hold each prepares and sets a hold of its own
workflow (streams-update, streams-census), as hold set does; with --hold it runs in that hold,
setting it first when its hold set is not done, unless that hold's workflow would then refuse it.
The census sets either hold only once the cutover rows let it run.
The hold stays set: envoy-infra hold release --hold ID --reason R --nats URL... ends it.

The census prints LEFT, and passes over, each undeclared stream older than the hold, each consumer of
an undeclared stream, and each consumer of a declared one that is undeclared or differs from its
declaration, with its position and who puts it right. It writes on the hub only the hold's barrier
key and the barrier stream ENVOY_HOLD_BARRIER, which it makes and deletes. It fails on an
undeclared stream made since the hold began, since a program that the hold should have stopped still
makes streams, and on a declared stream that the server writes by a setting that its declaration
does not have. A stream made less than 10 minutes before the hold counts as made since, because the
clock of a hub server wrote the one time and that of the machine that set the hold the other. A
stream printed LEFT was made before the hold, unless that server was then more than 5 minutes behind
the broker. After a failure, put right what it names and run the census again with --hold, or end the
hold with envoy-infra hold abort.

The census reads the broker's cutover rows. A hold converts the family session alone, and the census
is refused until that row is done, before it sets a hold. It prints LEFT, and passes over, a row of
dispatch or of daemon/<project key>, which an older broker stored. A row of any other family makes
it UNKNOWN: a newer build can have written it, so run the census with a newer envoy-infra. --family
is optional and checks what you expect: its one value is session, and the census is UNKNOWN before
it reads the hub when that row is missing.

settings: --replicas (ENVOY_NATS_REPLICAS), --stream-max-bytes (ENVOY_STREAM_MAX_BYTES),
          --session-max-age (ENVOY_SESSION_MAX_AGE),
          --notifications-allow-msg-ttl (ENVOY_NOTIFICATIONS_ALLOW_MSG_TTL)
The hold's flags, as envoy-infra hold takes them: --broker-url, --token-file, --verify-keys,
--signing-key-secret, --nats URL (repeatable), --probe-token-file,
--kube-namespace, --statefulset and --configmap.
Exit: 0 clean, 1 a failure or a refusal, 2 UNKNOWN or a usage error.
`

// streamsOptions are a streams run's flags.
type streamsOptions struct {
	HubFlags
	word, holdID, reason                           string
	families, machineIDs, daemons                  flagerr.StringList
	replicas, maxBytes, sessionMaxAge, allowMsgTTL string
}

// FreshNames reads, on conn, the fresh consumer names `<base>~<nuid>` that the selection records name
// (CensusInput's RecordedFreshNames). The one such reader is envoy-infra consumer-names', which this
// build does not carry (CensusReaders).
type FreshNames func(ctx context.Context, conn *nats.Conn) ([]string, error)

// ErrNoFreshNamesReader is a census run with no reader of the recorded fresh names: every consumer
// in a fresh form would read as a crashed create's orphan, so the census is UNKNOWN.
var ErrNoFreshNamesReader = errors.New("this build passes the census no reader of the recorded fresh consumer names")

// CensusReaders are the census's readers: the recorded session consumers and the recorded fresh
// names. A census with either nil is UNKNOWN (exit 2). They are envoy-infra consumer-names', whose
// package imports this one, so only cmd/envoy-infra can set them, as Deps.Readers on the Deps
// RealDeps gives. This build does not carry that package, and cmd/envoy-infra sets none: so every
// `streams census` is UNKNOWN before it sets or takes a hold (censusReady), until a build sets them.
type CensusReaders struct {
	Recorded   RecordedSessionConsumers
	FreshNames FreshNames
}

// StreamsCommand runs `envoy-infra streams` with args, the words after "streams", on d, and
// returns its exit code. check is the measurement job's read (streams.Command, handed the words
// after check), which takes no Deps; update and census are the writer hold's held commands, which
// run inside a hold on d: a real run's is RealDeps(), and d.Readers are the census's readers. With no
// word, -h, --help or a word it does not take, it prints
// every word's usage; it does not echo the word, since a seed may have been pasted there.
func StreamsCommand(ctx context.Context, args []string, stdout, stderr io.Writer, d Deps) int {
	if len(args) > 0 && args[0] == "check" {
		return streams.Command(ctx, args[1:], stdout, stderr)
	}
	if len(args) == 0 || (args[0] != "update" && args[0] != "census") {
		help := len(args) > 0 && (args[0] == "-h" || args[0] == "-help" || args[0] == "--help")
		if len(args) > 0 && !help {
			fmt.Fprintln(stderr, "envoy-infra streams: the word is check, update or census (not echoed: a seed may have been pasted there)")
		}
		fmt.Fprintln(stderr, streams.CheckUsage)
		fmt.Fprint(stderr, streamsUsage)
		if help {
			return 0
		}
		return 2
	}
	o := streamsOptions{word: args[0]}
	program := "envoy-infra streams " + o.word
	flags := flag.NewFlagSet(program, flag.ContinueOnError)
	o.HubFlags.Register(flags)
	flags.StringVar(&o.holdID, "hold", "", "the hold to run in")
	flags.StringVar(&o.reason, "reason", "", "why, as the hold records it")
	flags.Var(&o.families, "family", "the cutover family you expect to be converted: session, the one family a hold converts")
	flags.Var(&o.machineIDs, "listener-machine-id", "a machine id of the deployment's listeners; repeat")
	flags.Var(&o.daemons, "daemon-consumer", "a Legion daemon's consumer, <name>=<filter>[,<filter>...]; repeat")
	flags.StringVar(&o.replicas, "replicas", os.Getenv(bus.ReplicasEnvVar), "the deployment's replica count")
	flags.StringVar(&o.maxBytes, "stream-max-bytes", os.Getenv(bus.StreamMaxBytesEnvVar), "the notification stream's byte limit")
	flags.StringVar(&o.sessionMaxAge, "session-max-age", os.Getenv(bus.SessionMaxAgeEnvVar), "the session bucket's age")
	flags.StringVar(&o.allowMsgTTL, "notifications-allow-msg-ttl", os.Getenv(bus.NotificationsAllowMsgTTLEnvVar), "whether the notification stream allows per-message TTL")
	if code := flagerr.Parse(flags, args[1:], "streams", streamsUsage, stderr); code >= 0 {
		return code
	}
	problems := o.HubFlags.Problems(o.holdID)
	if o.reason == "" {
		problems = append(problems, "--reason is required")
	}
	settings, err := streams.ReadSettings(o.replicas, o.maxBytes, o.sessionMaxAge, o.allowMsgTTL)
	if err != nil {
		problems = append(problems, err.Error())
	}
	shapes, err := daemonShapes(o.daemons)
	if err != nil {
		problems = append(problems, err.Error())
	}
	if len(problems) > 0 {
		slices.Sort(problems)
		fmt.Fprintf(stderr, "%s: %s\n%s", program, strings.Join(problems, "; "), streamsUsage)
		return 2
	}
	if o.HubFlags.RefusedNATSURL(stderr, program) {
		return 1
	}
	code, err := heldStreams(ctx, o, settings, shapes, stdout, d)
	if err != nil {
		return ExitCode(stderr, program, err)
	}
	return code
}

// heldStreams runs the word inside its hold (RunHeld), and answers the report's exit code.
func heldStreams(ctx context.Context, o streamsOptions, settings streamset.Settings, shapes []streams.ConsumerShape, stdout io.Writer, d Deps) (int, error) {
	records, err := d.Records(ctx, o.HubFlags, true)
	if err != nil {
		return 0, err
	}
	op, err := d.Operator(ctx, o.HubFlags)
	if err != nil {
		return 0, err
	}
	w := &heldWord{o: o, settings: settings, shapes: shapes, records: records, op: op, readers: d.Readers, stdout: stdout}
	var c HeldCommand
	switch o.word {
	case "update":
		c = w.update()
	case "census":
		// What needs no write is checked before the census sets or takes any hold: a census that
		// fails it leaves no intent, barrier key or stop behind.
		if err := censusReady(ctx, records, d.Readers, o); err != nil {
			return 0, err
		}
		c = w.census()
	}
	_, err = RunHeld(ctx, records, op, c, stdout)
	if w.reported {
		lines := w.result.Lines()
		if err != nil && w.result.ExitCode() == 0 {
			lines = lines[:len(lines)-1]
		}
		for _, line := range lines {
			fmt.Fprintln(stdout, line)
		}
	}
	if err != nil {
		return 0, err
	}
	return w.result.ExitCode(), nil
}

// heldWord is a streams word's run inside its hold: what its held command's change reads (the
// word's flags, the deployment's settings, the daemons' consumers, the broker's routes, the hub
// and the census's readers), and what the change leaves for heldStreams: result, the word's
// report, and reported, which says it holds one. A run that stops before streams.Update or
// streams.Census answered (an unread reader, a refused admission, a failed set or connect), or one
// they refused at their phase or convert check, which return a zero report beside the error,
// prints no report, since the zero report's last line reads CLEAN. A run that stops after a clean
// report, at its postcheck or its done entry, prints the report without that line.
type heldWord struct {
	o        streamsOptions
	settings streamset.Settings
	shapes   []streams.ConsumerShape
	records  *holdrecord.Client
	op       *Operator
	readers  CensusReaders
	stdout   io.Writer
	result   streams.Report
	reported bool
	// reads are what the census read since its intent, which a stop after an UNKNOWN names.
	reads []string
}

// phase is the hold row's phase now, which streams.Update and streams.Census check first.
func (w *heldWord) phase(ctx context.Context) (natsgrant.OperatorPhase, error) {
	row, err := w.records.Row(ctx)
	return row.Phase, err
}

// take keeps r, the report streams.Update or streams.Census answered beside err, and whether it
// holds one.
func (w *heldWord) take(r streams.Report, err error) {
	w.result = r
	w.reported = err == nil || len(r.Changes)+len(r.Failures)+len(r.Unknown) > 0
}

// update is `streams update`'s held command, in a streams-update hold, with every protected stream
// possibly absent.
func (w *heldWord) update() HeldCommand {
	return HeldCommand{
		Workflow: holdrecord.WorkflowStreamsUpdate, Command: CommandStreamsUpdate,
		HoldID: w.o.holdID, Reason: w.o.reason,
		Absent: streamset.HoldStreams(),
		Change: func(ctx context.Context, nc *nats.Conn, _ string) (map[string]Change, map[string]string, error) {
			// A create or raise JetStream cannot place yet, as for a while after the hold's restart
			// (code 10005), is sent again (RetryPlacement): each attempt is a whole streams.Update,
			// which finds in place what an earlier one made, so the run's changes are every attempt's.
			var r streams.Report
			var made []streams.Finding
			err := RetryPlacement(ctx, w.op.RestartLimit, "streams update", w.stdout, func() error {
				var err error
				r, err = streams.Update(ctx, nc, w.settings, w.phase)
				made = append(made, r.Changes...)
				if err != nil {
					return err
				}
				return placementFailure(r)
			})
			r.Changes = made
			// Past the limit the report reads UNKNOWN, as the command's exit does.
			var unknown *Unknown
			if errors.As(err, &unknown) && PlacementRefused(err) {
				r.Unknown = append(r.Unknown, unknown.What)
			}
			w.take(r, err)
			return streamChanges(r), nil, leftBy(r, "", nil, streamsRefusal(r, err))
		},
	}
}

// census is `streams census`' held command: in the hold --hold names, or with none in a
// streams-census hold of its own.
func (w *heldWord) census() HeldCommand {
	c := HeldCommand{Command: CommandStreamsCensus, HoldID: w.o.holdID, Reason: w.o.reason,
		Reads: func() []string { return w.reads }}
	if w.o.holdID == "" {
		c.Workflow = holdrecord.WorkflowStreamsCensus
	}
	c.Change = func(ctx context.Context, nc *nats.Conn, holdID string) (map[string]Change, map[string]string, error) {
		js, err := jetstream.New(nc)
		if err != nil {
			return nil, nil, err
		}
		// The census's listings run inside the hold's meta barrier on the declared servers, the
		// Host's as they stand now (the StatefulSet's pods), on the census's own connection: it
		// decides nothing on a listing that no one meta leader answered with its barrier.
		if w.op.Hub.Host == nil {
			return nil, nil, noHost(StepCensus)
		}
		pods, err := w.op.Hub.Host.Servers(ctx)
		if err != nil {
			return nil, nil, hostUnknown(StepCensus, err, "read the declared servers")
		}
		declared := make(Declared, len(pods))
		for index, pod := range pods {
			declared[index] = DeclaredServer{Pod: pod}
		}
		metaBarrier := w.op.metaBarrier(declared, holdID)
		journal, _, err := w.records.Journal(ctx, holdID)
		if err != nil {
			return nil, nil, err
		}
		since, err := heldSince(journal)
		if err != nil {
			return nil, nil, err
		}
		barriers := map[string]uint64{}
		barrierReplaced := map[string]uint64{}
		r, err := streams.Census(ctx, nc, streams.CensusInput{
			Settings: w.settings,
			Phase:    w.phase,
			Cutovers: func(ctx context.Context) (map[string]string, error) {
				states, err := cutoverStates(ctx, w.records)
				if err == nil {
					w.reads = append(w.reads, "the cutover rows")
				}
				return states, err
			},
			Barrier: func(ctx context.Context, bucket string) error {
				existed := barriers[bucket] > 0
				if !existed {
					var existsErr error
					existed, existsErr = barrierExists(ctx, nc, bucket)
					if existsErr != nil {
						return existsErr
					}
				}
				// Counted before the put: a put whose answer is lost may have landed, and the
				// stop names each key the census may have left (leftBy). A put that fails stops
				// the census before its postcheck, so the postcheck counts only acknowledged puts.
				barriers[bucket]++
				if existed {
					barrierReplaced[bucket]++
				}
				return holdrecord.Barrier(ctx, js, bucket, holdID)
			},
			HeldSince: since,
			MetaBarrier: func(ctx context.Context, listing func(context.Context) error) error {
				return metaBarrier.Run(ctx, nc, listing)
			},
			Consumers: streams.DeclaredConsumers(streams.ConsumerSet{ListenerMachineIDs: w.o.machineIDs, Daemons: w.shapes}),
			RecordedSessionConsumers: func(ctx context.Context) ([]streams.ConsumerShape, error) {
				shapes, err := w.readers.Recorded(ctx, nc)
				if err == nil {
					w.reads = append(w.reads, "the recorded session consumers")
				}
				return shapes, err
			},
			RecordedFreshNames: func(ctx context.Context) ([]string, error) {
				names, err := w.readers.FreshNames(ctx, nc)
				if err == nil {
					w.reads = append(w.reads, "the recorded fresh names")
				}
				return names, err
			},
		})
		w.take(r, err)
		changes := make(map[string]Change, len(barriers))
		// Each barrier is one write the census made into its bucket, which the postcheck counts;
		// a put replacing an existing hold.barrier advances last_seq while leaving messages.
		for bucket, n := range barriers {
			changes[kvStreamPrefix+bucket] = Change{Kind: ChangeKept, Writes: n, Replaced: barrierReplaced[bucket]}
		}
		if w.reported {
			w.reads = append(w.reads, "the streams and consumers the census listed")
		}
		return changes, nil, leftBy(r, holdID, barriers, streamsRefusal(r, err))
	}
	return c
}

// heldSince is when journal's hold began: the signing time of the held row under which its hold set is
// done. The row as it stands now can be signed later, by a restore.
func heldSince(journal holdrecord.Done) (time.Time, error) {
	set, ok := journal.Latest(holdrecord.CommandSet, holdrecord.StateDone)
	if !ok || set.Row == nil {
		return time.Time{}, unknownf(StepCensus, nil, "the hold's journal names no held row under which %s is done, so no stream's age against the hold can be judged", holdrecord.CommandSet)
	}
	return set.Row.SignedAt, nil
}

// leftBy is err, a streams run's failure after its intent, as the stop's record of what the run
// left: a *Left naming each change the report made (a stream made or raised) and this hold's barrier
// key in each bucket of barriers, which the census put and nothing it does deletes (a stop names
// every change its command's runs made and did not undo), when there is any, else err itself, which
// RunHeld records as holdrecord.LeftUnchanged, or as an UNKNOWN's account (unknownLeft).
func leftBy(r streams.Report, holdID string, barriers map[string]uint64, err error) error {
	if err == nil {
		return nil
	}
	var changed []string
	for _, f := range r.Changes {
		changed = append(changed, f.String())
	}
	var keys []string
	for bucket := range barriers {
		keys = append(keys, fmt.Sprintf("%s (hold %s) in %s%s", kvrecords.HoldBarrierKey, holdID, kvStreamPrefix, bucket))
	}
	slices.Sort(keys)
	changed = append(changed, keys...)
	if len(changed) == 0 {
		return err
	}
	return &Left{What: strings.Join(changed, "; "), Err: err}
}

// barrierExists reports whether bucket's stream currently holds a stored message on the fixed
// barrier key ($KV.<bucket>.hold.barrier), read via STREAM.MSG.GET (last_by_subj) so a barrier put
// that replaces it is counted as a replacement by the postcheck.
func barrierExists(ctx context.Context, nc *nats.Conn, bucket string) (bool, error) {
	_, found, err := readBarrierKey(ctx, nc, bucket)
	return found, err
}

func cutoverStates(ctx context.Context, records *holdrecord.Client) (map[string]string, error) {
	rows, err := records.Cutovers(ctx)
	if err != nil {
		return nil, err
	}
	states := make(map[string]string, len(rows))
	for _, row := range rows {
		states[row.Family] = row.State
	}
	return states, nil
}

// censusReady is what a census checks before it sets or takes any hold, each a check that needs no
// write: d's readers, without either of which the census is UNKNOWN whatever the hub holds; and each
// --family value given, a check of the operator's intent, which must be the family that a hold of
// this build converts and have a cutover row. Either failing is UNKNOWN, with no hold prepared or
// set, no intent and no barrier key, so nothing is left that only `hold abort` ends. A census that
// would set a hold, its own or the one --hold names while its `hold set` is not done, also checks the
// cutover rows as streams.Census does: it is UNKNOWN over a row of a family that this build does not
// know, and refused while the converted family's is not done. Setting a hold changes no cutover row, so
// it would stop the writers for a census that can only be refused. In a hold whose set is done, the
// census finds either after its intent, so its stop admits `hold abort`.
func censusReady(ctx context.Context, records *holdrecord.Client, readers CensusReaders, o streamsOptions) error {
	for _, reader := range []struct {
		missing bool
		err     error
	}{{readers.Recorded == nil, ErrNoRecordReader}, {readers.FreshNames == nil, ErrNoFreshNamesReader}} {
		if reader.missing {
			return unknownf(StepPreflight, reader.err, "the census's readers")
		}
	}
	states, err := cutoverStates(ctx, records)
	if err != nil {
		return err
	}
	for _, family := range o.families {
		if family != streams.ConvertedFamily || states[family] == "" {
			return unknownf(StepPreflight, nil, "%s is a --family with no cutover row that this build converts", family)
		}
	}
	if o.holdID != "" {
		d, _, err := records.Journal(ctx, o.holdID)
		if err != nil {
			return err
		}
		if latestIs(d, holdrecord.CommandSet, holdrecord.StateDone) {
			return nil
		}
	}
	if unknown := streams.UnknownFamilies(states); len(unknown) > 0 {
		return unknownf(StepPreflight, nil, "%s", strings.Join(unknown, "; "))
	}
	return streams.RequireConverted(states)
}

// placementFailure is the failure of an update's report that JetStream's refusal to place a stream
// made (PlacementRefused of its Err, the server's own error), naming the stream; nil for none.
func placementFailure(r streams.Report) error {
	for _, f := range r.Failures {
		if f.Err != nil && PlacementRefused(f.Err) {
			return fmt.Errorf("%s: %w", f.Stream, f.Err)
		}
	}
	return nil
}

// streamsRefusal is a streams run's error, or its report's verdict when it is not clean: an UNKNOWN
// report is an *Unknown, a failing one a *Refusal, so the run writes no done entry for either. It
// names as many of the report's lines as a stop's entry takes (recordedList), and the command prints all.
func streamsRefusal(r streams.Report, err error) error {
	switch {
	case err != nil:
		return err
	case len(r.Unknown) > 0:
		return unknownf(StepPostcheck, nil, "%s", recordedList(r.Unknown))
	case r.ExitCode() != 0:
		var failed []string
		for _, f := range r.Failures {
			failed = append(failed, f.Brief())
		}
		return refusef(StepPostcheck, "%s", recordedList(failed))
	}
	return nil
}

// streamChanges is what a streams run did to each protected stream, for the postcheck: a stream it
// made is recreated, with no write of its own; one it raised is kept. A stream outside
// streamset.HoldStreams that update makes or changes is not the postcheck's, since step 1 reads only
// those: ENVOY_MEASURE (streamset.MeasureStream), which the hold does not protect, and each other
// stream of the topology table outside that list. Under a
// hold only the operator writes, and those changes alter a stream's configuration and store no
// message, so none of them holds an application write the hold must account for.
func streamChanges(r streams.Report) map[string]Change {
	protected := streamset.HoldStreams()
	changes := map[string]Change{}
	for _, f := range r.Changes {
		if f.What == streams.Made && slices.Contains(protected, f.Stream) {
			changes[f.Stream] = Change{Kind: ChangeRecreated}
		}
	}
	return changes
}

// daemonShapes reads each --daemon-consumer, <name>=<filter>[,<filter>...], as a Legion daemon's
// pull consumer of the notification stream, acknowledged one message at a time. An empty filter,
// between, before or after the commas, is refused: no daemon's consumer holds one, so as a filter
// of the declared shape it would make the census report the daemon's own consumer as different.
func daemonShapes(entries []string) ([]streams.ConsumerShape, error) {
	var shapes []streams.ConsumerShape
	for _, entry := range entries {
		name, filters, ok := strings.Cut(entry, "=")
		if !ok || name == "" || filters == "" {
			return nil, fmt.Errorf("--daemon-consumer %q is not <name>=<filter>[,<filter>...]", entry)
		}
		subjects := strings.Split(filters, ",")
		if slices.Contains(subjects, "") {
			return nil, fmt.Errorf("--daemon-consumer %q has an empty filter: no daemon's consumer holds one", entry)
		}
		shapes = append(shapes, streams.ConsumerShape{
			Stream: bus.Stream, Name: name, FilterSubjects: subjects, AckPolicy: nats.AckExplicitPolicy,
		})
	}
	return shapes, nil
}
