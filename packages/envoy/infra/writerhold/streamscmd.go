package writerhold

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/sjawhar/envoy/infra/internal/flagerr"
	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/kvrecords"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/streamset"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// The writer hold's three stream commands, by their names in the hold's table.
const (
	CommandStreamsUpdate = "streams update"
	CommandStreamsLower  = "streams lower"
	CommandStreamsCensus = "streams census"
)

// RecordedSessionConsumers reads the session consumers the hold records (KV_envoy_session_consumers),
// on nc, after the bucket barrier: the census keeps each as a declared consumer. Its reader is
// envoy-infra consumer-names', which this build does not carry (CensusReaders).
type RecordedSessionConsumers func(ctx context.Context, nc *nats.Conn) ([]streams.ConsumerShape, error)

// ErrNoRecordReader is a census run with no reader of the recorded session consumers: it cannot
// tell a session's consumer from a planted one, so it is UNKNOWN rather than remove either.
var ErrNoRecordReader = errors.New("this build passes the census no reader of the recorded session consumers")

const streamsUsage = `usage: envoy-infra streams update [--hold ID] --reason R [settings] <the hold's flags>
       envoy-infra streams lower [--hold ID] --reason R [settings] <the hold's flags>
       envoy-infra streams census [--hold ID] --reason R [--family F]... [--listener-machine-id M]...
                                  [--daemon-consumer <name>=<filter>[,<filter>...]]...
                                  [--daemon-database <project>=<file>]... [--dispatch-database-file F]
                                  [settings] <the hold's flags>

The writer hold's three stream commands. update makes each missing protected stream with the build's
configuration and raises each by a start's own rules, inside a streams-update hold; lower, before
update in the same streams-update hold, lowers each existing store's byte and message limits to its
row's where its stored bytes and messages plus the room the next holds' barrier puts need fit (three
barrier records on a bucket of more than one copy, two on a bucket of one copy), refuses every
lowering when one store does not fit and every age decrease, and records each store's reading in
its done entry; census, once every cutover row's family is done, removes each stream and consumer
the declared set does not name, inside a streams-census, cutover or hub-restore hold. With no --hold
each prepares and sets a hold of its own workflow (streams-update for update and lower,
streams-census), as hold set does; with --hold it runs in that hold, setting it first when its hold
set is not done. The hold stays set: envoy-infra hold release --hold ID ends it. lower does not
complete the hold: run update --hold ID next with the same settings, then hold release; update
refuses a topology version, inputs digest, copy count or stream byte limit other than lower's
before it writes any store.

The census's families are every family of the broker's cutover rows: session, dispatch and each
daemon/<P>. --family is optional: when any is given, the values must be exactly the rows' families,
or the census is UNKNOWN, naming each one missing or extra, before it reads or removes anything.

The census reads each --daemon-database store only at the address one source names: its daemon's
Deployment in namespace legion (its envoy-infra.consumer-names/project, store-database and
store-instance annotations), or, for a project retired after the cutover, which has none, its entry
of ConfigMap envoy-operator/envoy-operator-retired-stores (keys <project>.database and
<project>.instance). The file's URL must name that database and its second line that instance. A
store whose database does not exist there is gone: the census prints it GONE, removes none of that
daemon's consumers and prints each LEFT. A store it cannot match or read leaves it UNKNOWN.

settings: --stream-max-bytes (ENVOY_STREAM_MAX_BYTES), --session-max-age (ENVOY_SESSION_MAX_AGE).
The copies are the hub's, read on one connection as the operator before the hold: one on a server
in no cluster, the table's 3 on a server in a cluster. No flag or setting changes them.
The hold's flags, as envoy-infra hold takes them: --broker-url, --token-file, --verify-keys,
--signing-key-secret, --nats URL (repeatable), --probe-token-file,
--kube-namespace, --statefulset and --configmap.
Exit: 0 clean, 1 a failure or a refusal, 2 UNKNOWN or a usage error.
`

// streamsOptions are a streams run's flags.
type streamsOptions struct {
	HubFlags
	word, holdID, reason          string
	families, machineIDs, daemons flagerr.StringList
	maxBytes, sessionMaxAge       string
	daemonDatabases               flagerr.StringList
	dispatchDatabaseFile          string
}

// StreamIDWriter reconciles each daemon store's recorded StreamID with the current identity of
// ENVOY_NOTIFICATIONS, which it reads on conn, the census's own operator connection. Its stores
// are one for each daemonDatabases <P>=<file> entry, and each family daemon/<P> must be one of
// them. It reads a store only at the address its one source names (deployments: the daemon's
// Deployment, or a retired project's entry of RetiredStoresConfigMap), and writes the identity where
// the store's differs. A store whose database the server answers does not exist is gone, and a
// store it cannot match, reach or read is unreconciled; while any store is unreconciled, it writes
// nothing. What it did is its StreamIDResult, which places each of its stores, and so each daemon
// family of families, in exactly one list (StreamIDResult.Covers). A malformed daemonDatabases
// entry, a listing of the Deployments it cannot read, and a stream with no identity are its error,
// and it then writes nothing; a result answered with an error carries no promise, and no caller
// reads it. The one such writer is envoy-infra consumer-names', which this build does not carry
// (CensusReaders).
type StreamIDWriter func(ctx context.Context, conn *nats.Conn, deployments DaemonDeployments, families, daemonDatabases []string) (StreamIDResult, error)

// StreamIDResult is what a StreamIDWriter did to the daemon stores, each list in the order of the
// stores' project keys. A result its writer answered with no error places each store in exactly
// one list (Covers): the decision a hold that acts on the stores reads, as a hub-restore's abort
// needs Unreconciled empty and every daemon/<P> family it gave in one of the others.
type StreamIDResult struct {
	Changed      []StreamIDChange    // stores whose recorded identity it rewrote, by project key
	Gone         []GoneStore         // stores confirmed gone, which no daemon can use
	Reconciled   []ReconciledStore   // stores read and found already consistent, which it left unchanged
	Unreconciled []UnreconciledStore // stores left as they are, and why
}

// Covers is nil when r places each daemon family of families (daemon/<project key>) in exactly one
// of its lists, Changed, Gone, Reconciled or Unreconciled, as a StreamIDWriter's result with no
// error does; a family of no daemon (session, dispatch) names no store and is passed over, and so
// is a store of r that no family names. Otherwise it is an error naming each daemon family in no
// list, and each in more than one, or twice in one, with the lists it is in, so a store the writer
// did not answer for, or answered for twice, is never read as reconciled.
func (r StreamIDResult) Covers(families []string) error {
	lists := map[string][]string{}
	for _, c := range r.Changed {
		lists[c.Project] = append(lists[c.Project], "Changed")
	}
	for _, g := range r.Gone {
		lists[g.Project] = append(lists[g.Project], "Gone")
	}
	for _, s := range r.Reconciled {
		lists[s.Project] = append(lists[s.Project], "Reconciled")
	}
	for _, u := range r.Unreconciled {
		lists[u.Project] = append(lists[u.Project], "Unreconciled")
	}
	var problems []string
	checked := map[string]bool{}
	for _, family := range families {
		project, ok := strings.CutPrefix(family, daemonFamilyPrefix)
		if !ok || checked[project] {
			continue
		}
		checked[project] = true
		switch in := lists[project]; {
		case len(in) == 0:
			problems = append(problems, family+" is in none of Changed, Gone, Reconciled and Unreconciled")
		case len(in) > 1:
			problems = append(problems, fmt.Sprintf("%s is in %d lists: %s", family, len(in), strings.Join(in, ", ")))
		}
	}
	if len(problems) == 0 {
		return nil
	}
	return fmt.Errorf("the daemon stores' stream-id result places a daemon family in no list or in more than one: %s", strings.Join(problems, "; "))
}

// StreamIDChange is one store's recorded identity rewritten: daemon/<Project>'s store recorded
// From, and now records To.
type StreamIDChange struct{ Project, From, To string }

// GoneStore is a store confirmed gone: daemon/<Project>'s one source of its address (its Deployment,
// or its entry of RetiredStoresConfigMap) names its database Database on the Cloud SQL instance
// Instance, the operator's --daemon-database file states the instance
// StatedInstance (a store is gone only when the two are equal, and both are printed so a reader
// sees what was compared), and the server answered Answer, that the database does not exist
// (SQLSTATE 3D000).
type GoneStore struct{ Project, Database, Instance, StatedInstance, Answer string }

// ReconciledStore is a store read and found already consistent with the stream, which the writer
// left unchanged: daemon/<Project>'s store records StreamID, the stream's current identity, or ""
// when it records none yet (its table holds no sentinel row, one enrol has not written).
type ReconciledStore struct{ Project, StreamID string }

// UnreconciledStore is a store the writer left as it was: daemon/<Project>'s, for Reason.
type UnreconciledStore struct{ Project, Reason string }

// The daemons' Deployments as the deployment renders them: each Legion daemon runs as a
// Deployment in namespace DaemonNamespace, annotated with its project key
// (DaemonProjectAnnotation) and the store it reads: the store's database name
// (DaemonStoreDatabaseAnnotation) and the connection name of the Cloud SQL instance that holds it
// (DaemonStoreInstanceAnnotation). The census's readers of the daemon stores read them with the
// operator's Kubernetes credential, to check that the store an operator's --daemon-database file
// reaches is that daemon's.
const (
	DaemonNamespace               = "legion"
	DaemonProjectAnnotation       = "envoy-infra.consumer-names/project"
	DaemonStoreDatabaseAnnotation = "envoy-infra.consumer-names/store-database"
	DaemonStoreInstanceAnnotation = "envoy-infra.consumer-names/store-instance"
)

// The retired projects' stores as the deployment renders them: a Legion project retired after the
// fresh-name cutover runs no Deployment, and its cutover row (daemon/<project key>) stays, so the
// deployment renders its store's address in ConfigMap RetiredStoresConfigMap of namespace
// RetiredStoresNamespace, the operator's own namespace: one pair of data keys for each retired
// project, <project key>.database (RetiredStoreDatabaseSuffix), the store's database name, and
// <project key>.instance (RetiredStoreInstanceSuffix), the connection name of the Cloud SQL
// instance that holds it. The readers of the daemon stores read it with the same credential as the
// Deployments, so a retired project's store is read, and found gone, at that address.
const (
	RetiredStoresNamespace     = "envoy-operator"
	RetiredStoresConfigMap     = "envoy-operator-retired-stores"
	RetiredStoreDatabaseSuffix = ".database"
	RetiredStoreInstanceSuffix = ".instance"
)

// DaemonDeployment is one source of a daemon store's address: a Deployment in the daemons'
// namespace, by its name and annotations, or, Retired, one retired project's entry of ConfigMap
// RetiredStoresConfigMap, named by its project key, with its keys read as the annotations a
// Deployment carries (KubeDaemonDeployments).
type DaemonDeployment struct {
	Name        string
	Annotations map[string]string
	Retired     bool
}

// DaemonDeployments lists the sources of the daemon stores' addresses.
type DaemonDeployments func(ctx context.Context) ([]DaemonDeployment, error)

// KubeDaemonDeployments is the one reader of the daemon stores' addresses, which every reader of a
// daemon store shares (the census's readers, cleanup --gone, status and enroll). Through client it
// lists the Deployments of DaemonNamespace, all of them in one list, and then each retired
// project's entry of ConfigMap RetiredStoresConfigMap, in the order of their
// project keys: Retired, named by its project key and annotated with it (DaemonProjectAnnotation)
// and with each of its two keys present (DaemonStoreDatabaseAnnotation,
// DaemonStoreInstanceAnnotation), so an entry missing a key reads as one missing that annotation,
// which the readers refuse naming the key. A ConfigMap that does not exist holds no retired project.
// A list or read the API server refuses or does not answer, and a key of the ConfigMap of neither
// form, are its error, which fails the readers of the daemon stores, and the census is UNKNOWN.
func KubeDaemonDeployments(client kubernetes.Interface) DaemonDeployments {
	return func(ctx context.Context) ([]DaemonDeployment, error) {
		list, err := client.AppsV1().Deployments(DaemonNamespace).List(ctx, metav1.ListOptions{})
		if err != nil {
			return nil, fmt.Errorf("list the Deployments of namespace %s: %w", DaemonNamespace, err)
		}
		deployments := make([]DaemonDeployment, len(list.Items))
		for i, d := range list.Items {
			deployments[i] = DaemonDeployment{Name: d.Name, Annotations: d.Annotations}
		}
		where := "ConfigMap " + RetiredStoresNamespace + "/" + RetiredStoresConfigMap
		retired, err := client.CoreV1().ConfigMaps(RetiredStoresNamespace).Get(ctx, RetiredStoresConfigMap, metav1.GetOptions{})
		switch {
		case apierrors.IsNotFound(err):
			return deployments, nil
		case err != nil:
			return nil, fmt.Errorf("read %s: %w", where, err)
		}
		entries := map[string]map[string]string{}
		for key, value := range retired.Data {
			project, annotation := strings.TrimSuffix(key, RetiredStoreDatabaseSuffix), DaemonStoreDatabaseAnnotation
			if project == key {
				project, annotation = strings.TrimSuffix(key, RetiredStoreInstanceSuffix), DaemonStoreInstanceAnnotation
			}
			if project == key || project == "" {
				return nil, fmt.Errorf("%s holds key %q, of neither form <project>%s nor <project>%s, so no retired project's store is read",
					where, key, RetiredStoreDatabaseSuffix, RetiredStoreInstanceSuffix)
			}
			if entries[project] == nil {
				entries[project] = map[string]string{DaemonProjectAnnotation: project}
			}
			entries[project][annotation] = value
		}
		for _, project := range slices.Sorted(maps.Keys(entries)) {
			deployments = append(deployments, DaemonDeployment{Name: project, Annotations: entries[project], Retired: true})
		}
		return deployments, nil
	}
}

// daemonDeployments is KubeDaemonDeployments on the operator's Kubernetes client (Operator.Kube),
// or, with none, a reader whose every read fails naming what it lacks, so the readers of the
// daemon stores fail and the census, or hub-restore's abort, is UNKNOWN.
func (op *Operator) daemonDeployments() DaemonDeployments {
	if op.Kube == nil {
		return func(context.Context) ([]DaemonDeployment, error) {
			return nil, fmt.Errorf("the hold has no Kubernetes client to list the Deployments of namespace %s and read ConfigMap %s/%s with", DaemonNamespace, RetiredStoresNamespace, RetiredStoresConfigMap)
		}
	}
	return KubeDaemonDeployments(op.Kube)
}

// ErrNoStoreWriter is a census run with no writer of the daemon stores' StreamIDs: a store left
// with a recreated stream's old identity would resume against sequences of a stream that is gone,
// so the census is UNKNOWN rather than done.
var ErrNoStoreWriter = errors.New("this build passes the census no writer of the daemon stores' stream ids")

// FreshNames reads the fresh consumer names the selection records name, on conn, from each store
// (FreshNamesRead): for the listeners' durables, Dispatch's (from the database at
// dispatchDatabaseFile) and each daemon's (daemonDatabases' <P>=<file> entries, each read at the
// address its one source names, as StreamIDWriter reads it). A store it cannot read is its error,
// and so is a daemon store it cannot match with its source; a daemon store whose database is
// gone holds no names, and the reader names that daemon's consumers instead (FreshNamesRead.Gone).
// The one such reader is envoy-infra consumer-names', which this build does not carry
// (CensusReaders).
type FreshNames func(ctx context.Context, conn *nats.Conn, deployments DaemonDeployments, families []string, dispatchDatabaseFile string, daemonDatabases []string) (FreshNamesRead, error)

// FreshNamesRead is what a FreshNames reader read, as the census takes it.
type FreshNamesRead struct {
	// Names are family to its sorted fresh names `<base>~<nuid>` (CensusInput's
	// RecordedFreshNames).
	Names map[string][]string
	// Gone are the consumer names of each daemon whose store is gone, each to why (the gone map
	// CensusInput.RecordedFreshNames returns): the census keeps each of their consumers and names it.
	Gone map[string]string
}

// ErrNoFreshNamesReader is a census run with no reader of the recorded fresh names: every consumer
// in a fresh form would read as a crashed create's orphan and be removed, so the census is UNKNOWN
// and removes nothing.
var ErrNoFreshNamesReader = errors.New("this build passes the census no reader of the recorded fresh consumer names")

// CensusReaders are the census's readers and writer: the recorded session consumers, the recorded
// fresh names, and the writer of the daemon stores' stream ids. A census with any of the three nil
// is UNKNOWN (exit 2) and removes nothing. They are envoy-infra consumer-names', whose package
// imports this one, so only cmd/envoy-infra can set them, as Deps.Readers on the Deps RealDeps
// gives. This build does not carry that package, and cmd/envoy-infra sets none: so every `streams
// census` is UNKNOWN before it sets or takes a hold (censusReady), and a hub-restore abort with
// daemon stores to reconcile is UNKNOWN (ErrNoStoreWriter), until a build sets them.
type CensusReaders struct {
	Recorded   RecordedSessionConsumers
	FreshNames FreshNames
	Stores     StreamIDWriter
}

// StreamsCommand runs `envoy-infra streams` with args, the words after "streams", on d, and
// returns its exit code. check is the measurement job's read (streams.Command, handed the words
// after check), which takes no Deps; update and census are the writer hold's held commands, which
// run inside a hold on d: a real run's is RealDeps(), and d.Readers are the census's readers and
// writer. The census is the final command of every workflow that can recreate
// ENVOY_NOTIFICATIONS (the cutover, hub-restore, streams-update's own and streams-census), so its
// stream-id reconcile covers each. With no word, -h, --help or a word it does not take, it prints
// every word's usage; it does not echo the word, since a seed may have been pasted there.
func StreamsCommand(ctx context.Context, args []string, stdout, stderr io.Writer, d Deps) int {
	if len(args) > 0 && args[0] == "check" {
		return streams.Command(ctx, args[1:], stdout, stderr)
	}
	if len(args) == 0 || (args[0] != "update" && args[0] != "lower" && args[0] != "census") {
		help := len(args) > 0 && (args[0] == "-h" || args[0] == "-help" || args[0] == "--help")
		if len(args) > 0 && !help {
			fmt.Fprintln(stderr, "envoy-infra streams: the word is check, update, lower or census (not echoed: a seed may have been pasted there)")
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
	flags.Var(&o.families, "family", "a cutover family the declared set names (session, dispatch, daemon/<project key>); repeat")
	flags.Var(&o.machineIDs, "listener-machine-id", "a machine id of the deployment's listeners; repeat")
	flags.Var(&o.daemons, "daemon-consumer", "a Legion daemon's consumer, <name>=<filter>[,<filter>...]; repeat")
	flags.Var(&o.daemonDatabases, "daemon-database", "a daemon store's database, <project>=<file> (the file's first line holds its URL, its second the Cloud SQL instance that URL reaches); repeat")
	flags.StringVar(&o.dispatchDatabaseFile, "dispatch-database-file", "", "the file holding Dispatch's database URL, whose selection records name its fresh consumer names")
	flags.StringVar(&o.maxBytes, "stream-max-bytes", os.Getenv(bus.StreamMaxBytesEnvVar), "the notification stream's byte limit in place of its row's in the topology table (unset or 0: the row's)")
	flags.StringVar(&o.sessionMaxAge, "session-max-age", os.Getenv(bus.SessionMaxAgeEnvVar), "the session bucket's age")
	if code := flagerr.Parse(flags, args[1:], "streams", streamsUsage, stderr); code >= 0 {
		return code
	}
	problems := o.HubFlags.Problems(o.holdID)
	if o.reason == "" {
		problems = append(problems, "--reason is required")
	}
	settings, err := streams.ReadSettings(o.maxBytes, o.sessionMaxAge)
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

// heldStreams runs the word inside its hold (RunHeld), and answers the report's exit code. The
// declared set and its binding take the hub's copies (hubCopies), read once the census has checked
// what needs no write and before the hold is prepared or taken.
func heldStreams(ctx context.Context, o streamsOptions, settings streamset.Settings, shapes []streams.ConsumerShape, stdout io.Writer, d Deps) (int, error) {
	records, err := d.Records(ctx, o.HubFlags, true)
	if err != nil {
		return 0, err
	}
	op, err := d.Operator(ctx, o.HubFlags)
	if err != nil {
		return 0, err
	}
	if o.word == "census" {
		// What needs no write is checked before the census sets or takes any hold: a census that
		// fails it leaves no intent, barrier key or stop behind.
		if err := censusReady(ctx, records, d.Readers, o.families); err != nil {
			return 0, err
		}
	}
	if settings.Replicas, err = hubCopies(ctx, op); err != nil {
		return 0, err
	}
	w := &heldWord{o: o, settings: settings, binding: streamsBinding(settings), shapes: shapes, records: records, op: op, readers: d.Readers, stdout: stdout}
	var c HeldCommand
	switch o.word {
	case "update":
		c = w.update()
	case "lower":
		c = w.lower()
	case "census":
		c = w.census()
	}
	id, err := RunHeld(ctx, records, op, c, stdout)
	if w.reported {
		for _, line := range w.result.Lines() {
			fmt.Fprintln(stdout, line)
		}
	}
	if err != nil {
		return 0, err
	}
	if o.word == "lower" {
		fmt.Fprintf(stdout, "envoy-infra streams update --hold %s must run with the settings this lower ran with: it refuses another %s, %s, %s or %s before it writes any store\n",
			id, topologyVersionKey, topologyInputsKey, replicasKey, streamMaxBytesKey)
		return 0, nil
	}
	return w.result.ExitCode(), nil
}

// heldWord is a streams word's run inside its hold: what its held command's change reads (the
// word's flags, the deployment's settings, the daemons' consumers, the broker's routes, the hub
// and the census's readers), and what the change leaves for heldStreams: result, the word's
// report, and reported, which says it holds one. A run that stops before streams.Update or
// streams.Census answered (an unread reader, a refused admission, a failed set or connect), or one
// they refused at their phase or convert check, which return a zero report beside the error,
// prints no report, since the zero report's last line reads CLEAN.
type heldWord struct {
	o        streamsOptions
	settings streamset.Settings
	// binding is the topology the run applies under settings (streamsBinding), which `streams
	// lower` and `streams update` record in their intents and the update checks against the
	// hold's done lower (boundToLower).
	binding  map[string]string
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

// phase is the hold row's phase now, which streams.Update and streams.Census check before they
// change anything.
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
// possibly absent. Its intent records the topology it applies (streamsBinding), and before it
// sends any store write it refuses one that is not the hold's done `streams lower`'s
// (boundToLower).
func (w *heldWord) update() HeldCommand {
	return HeldCommand{
		Workflow: holdrecord.WorkflowStreamsUpdate, Command: CommandStreamsUpdate,
		HoldID: w.o.holdID, Reason: w.o.reason,
		Absent: streamset.HoldStreams(),
		Inputs: w.binding,
		Change: func(ctx context.Context, nc *nats.Conn, holdID string) (map[string]Change, map[string]string, error) {
			if err := w.boundToLower(ctx, holdID); err != nil {
				return nil, nil, err
			}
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

// lower is `streams lower`'s held command, in a streams-update hold before its final `streams
// update`: streams.Lower of the declared set under the word's settings, with every protected
// stream possibly absent, since a missing store is left to the update. It prints each existing
// store's reading; its intent records the topology it applies (streamsBinding), and its done entry
// that topology and each reading (lowerOutputs). A lowering is a configuration update, which keeps
// each stream's created and last_seq, so it states no change to the postcheck. A refusal
// (streams.ErrLowerRefused) changed no store, and its stop records LeftUnchanged; any other failure
// names each store it lowered, or whose lowering it did not see answered (lowerLeft).
func (w *heldWord) lower() HeldCommand {
	return HeldCommand{
		Workflow: holdrecord.WorkflowStreamsUpdate, Command: CommandStreamsLower,
		HoldID: w.o.holdID, Reason: w.o.reason,
		Absent: streamset.HoldStreams(),
		Inputs: w.binding,
		Change: func(ctx context.Context, nc *nats.Conn, _ string) (map[string]Change, map[string]string, error) {
			result, err := streams.Lower(ctx, nc, w.settings, w.phase)
			for _, reading := range result.Readings {
				fmt.Fprintln(w.stdout, lowerLine(reading))
			}
			if err != nil {
				return nil, nil, lowerLeft(result, err)
			}
			return nil, lowerOutputs(w.binding, result), nil
		},
	}
}

// The keys under which a streams-update hold's `streams lower` and `streams update` record the
// topology they apply (streamsBinding): each in its intent's inputs, and lower in its done entry's
// outputs too, which the update's binding check reads (boundToLower).
const (
	topologyVersionKey = "topology_version"
	topologyInputsKey  = "topology_inputs"
	replicasKey        = "replicas"
	streamMaxBytesKey  = "stream_max_bytes"
)

// lowerReadingPrefix begins the key of each store's reading in `streams lower`'s done entry:
// reading.<store>, its value the store's lowerRecord as JSON.
const lowerReadingPrefix = "reading."

// streamsBinding is the topology a streams run applies under settings, as its journal entries
// record it: topology.Version under topologyVersionKey; under topologyInputsKey the digest of the
// table's inputs, the session age the run's --session-max-age gives and the hub's copies,
// topology.InputsDigest of topology.Inputs, which is the inputs stamp every row declared for them
// carries (topology.InputsMetadataKey); and the two settings that pick the declared rows' copies and
// the notification stream's byte limit (streamset.Declared), the hub's copies (hubCopies) under
// replicasKey, 0 read as the 1 it means, and --stream-max-bytes under streamMaxBytesKey, any value
// of 0 or less read as 0, which leaves the notification stream the table's byte limit. Both
// commands of one hold apply the same declared set only when every value is equal.
func streamsBinding(settings streamset.Settings) map[string]string {
	return map[string]string{
		topologyVersionKey: topology.Version,
		topologyInputsKey:  topology.InputsDigest(topology.Inputs{SessionMaxAge: settings.SessionMaxAge, Replicas: settings.Replicas}),
		replicasKey:        strconv.Itoa(max(settings.Replicas, 1)),
		streamMaxBytesKey:  strconv.FormatInt(max(settings.StreamMaxBytes, 0), 10),
	}
}

// hubCopies is the copies the streams words take on the hub op reaches, by the rule `envoy-infra
// topology apply` takes them by (reconcile.Copies): one on a server in no cluster, the table's 3 on
// a server in a cluster. It reads them on one connection as the operator, closed before it returns,
// so a held update and a topology apply stamp the same inputs digest on the same hub. A connect
// that fails is UNKNOWN at the preflight, before anything is written.
func hubCopies(ctx context.Context, op *Operator) (int, error) {
	nc, err := op.Connect(ctx)
	if err != nil {
		return 0, &Unknown{Step: StepPreflight, What: "connect to the hub as the operator to read whether its server is in a cluster", Err: err}
	}
	defer nc.Close()
	return reconcile.Copies(nc), nil
}

// boundToLower refuses a `streams update` in hold holdID whose binding (w.binding: its topology
// version, inputs digest, copies and stream byte limit) differs from the one the hold's latest done
// `streams lower` entry records, before the update sends any store write: both commands of the
// post-cut route apply one declared set. A done lower that records none of a key is refused too,
// since its inputs cannot be compared. A hold with no done lower, the update-only route, binds
// nothing. It reads the journal after the update's admission, so no lower can be done between the
// read and the update.
func (w *heldWord) boundToLower(ctx context.Context, holdID string) error {
	d, _, err := w.records.Journal(ctx, holdID)
	if err != nil {
		return err
	}
	lowered, ok := d.Latest(CommandStreamsLower, holdrecord.StateDone)
	if !ok {
		return nil
	}
	var differ []string
	for _, key := range slices.Sorted(maps.Keys(w.binding)) {
		if got, want := w.binding[key], lowered.Outputs[key]; got != want {
			differ = append(differ, fmt.Sprintf("%s %q, and the done %s records %q", key, got, CommandStreamsLower, want))
		}
	}
	if len(differ) > 0 {
		return refusef(StepPreflight, "hold %s's %s applies %s: run it with the settings %s ran with, before it writes any store",
			holdID, CommandStreamsUpdate, strings.Join(differ, "; "), CommandStreamsLower)
	}
	return nil
}

// lowerRecord is one store's reading as `streams lower` records it in its done entry, under
// reading.<store>: what the store held as read (bytes, messages, last sequence), its limits as
// read and its row's (a limit of 0 or less is no limit), the reserve kept for the next holds'
// barrier puts, whether its barrier key was stored at the read, and whether lower changed it.
type lowerRecord struct {
	Bytes           uint64 `json:"bytes"`
	Msgs            uint64 `json:"msgs"`
	LastSeq         uint64 `json:"last_seq"`
	CurrentMaxBytes int64  `json:"current_max_bytes"`
	TargetMaxBytes  int64  `json:"target_max_bytes"`
	CurrentMaxMsgs  int64  `json:"current_max_msgs"`
	TargetMaxMsgs   int64  `json:"target_max_msgs"`
	CurrentMaxAge   string `json:"current_max_age"`
	TargetMaxAge    string `json:"target_max_age"`
	ReserveBytes    uint64 `json:"reserve_bytes"`
	ReserveMsgs     uint64 `json:"reserve_msgs"`
	BarrierPresent  bool   `json:"barrier_present"`
	Changed         bool   `json:"changed"`
}

// lowerOutputs are `streams lower`'s done entry's outputs: binding, the topology it applied, and
// each existing store's reading under reading.<store> (lowerRecord).
func lowerOutputs(binding map[string]string, result streams.LowerResult) map[string]string {
	outputs := maps.Clone(binding)
	for _, r := range result.Readings {
		record, err := json.Marshal(lowerRecord{
			Bytes: r.Bytes, Msgs: r.Msgs, LastSeq: r.LastSeq,
			CurrentMaxBytes: r.CurrentMaxBytes, TargetMaxBytes: r.TargetMaxBytes,
			CurrentMaxMsgs: r.CurrentMaxMsgs, TargetMaxMsgs: r.TargetMaxMsgs,
			CurrentMaxAge: r.CurrentMaxAge.String(), TargetMaxAge: r.TargetMaxAge.String(),
			ReserveBytes: r.ReserveBytes, ReserveMsgs: r.ReserveMsgs,
			BarrierPresent: r.BarrierPresent, Changed: r.Changed,
		})
		if err != nil {
			panic(err) // numbers, strings and bools always encode
		}
		outputs[lowerReadingPrefix+r.Store] = string(record)
	}
	return outputs
}

// lowerLine is one store's reading as `streams lower` prints it: LOWERED for a store it changed,
// KEPT for one it did not.
func lowerLine(r streams.LowerReading) string {
	verdict := "KEPT"
	if r.Changed {
		verdict = "LOWERED"
	}
	return fmt.Sprintf("%s %s: max_bytes %d (row %d), max_msgs %d (row %d); stored %d bytes, %d messages, last_seq %d; reserve %d bytes, %d messages; barrier key present %t",
		verdict, r.Store, r.CurrentMaxBytes, r.TargetMaxBytes, r.CurrentMaxMsgs, r.TargetMaxMsgs, r.Bytes, r.Msgs, r.LastSeq, r.ReserveBytes, r.ReserveMsgs, r.BarrierPresent)
}

// lowerLeft is err, a failure of streams.Lower after its intent, as the stop's record of what the
// run left. A refusal (streams.ErrLowerRefused) sent no store update, so it is err itself, which
// RunHeld records as holdrecord.LeftUnchanged. Any other failure is a *Left naming each store the
// run lowered and each whose lowering it did not see answered, an update whose answer was lost
// may have landed, or err itself when it names none.
func lowerLeft(result streams.LowerResult, err error) error {
	if errors.Is(err, streams.ErrLowerRefused) {
		return err
	}
	var left []string
	for _, r := range result.Readings {
		switch {
		case r.Changed:
			left = append(left, fmt.Sprintf("%s lowered to max_bytes %d, max_msgs %d", r.Store, loweredLimit(r.TargetMaxBytes, r.CurrentMaxBytes), loweredLimit(r.TargetMaxMsgs, r.CurrentMaxMsgs)))
		case streamset.IsLowering(r.TargetMaxBytes, r.CurrentMaxBytes) || streamset.IsLowering(r.TargetMaxMsgs, r.CurrentMaxMsgs):
			left = append(left, r.Store+"'s lowering was not answered, and may have landed")
		}
	}
	if len(left) == 0 {
		return err
	}
	return &Left{What: strings.Join(left, "; "), Err: err}
}

// loweredLimit is a limit after lower's update: target where it lowers current, else current.
func loweredLimit(target, current int64) int64 {
	if streamset.IsLowering(target, current) {
		return target
	}
	return current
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
		// The families are the cutover rows', checked against any --family value again inside
		// the hold, before anything is read or removed.
		families, err := censusFamilies(ctx, w.records, w.o.families)
		if err != nil {
			return nil, nil, err
		}
		// The fresh names are read by streams.Census itself, after its phase and convert checks
		// and its barrier on the selection bucket, so a record written before the barrier is
		// read: with a reader that cannot read a store, the census is UNKNOWN and removes
		// nothing. The daemons' Deployments and the retired projects' entries, which both
		// readers of the daemon stores check each store's address against, are read with the
		// hold's own Kubernetes client (Operator.Kube).
		deployments := w.op.daemonDeployments()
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
		metaBarrier := MetaBarrier{Hub: w.op.Hub, Declared: declared, HoldID: holdID}
		barriers := map[string]uint64{}
		barrierReplaced := map[string]uint64{}
		r, err := streams.Census(ctx, nc, streams.CensusInput{
			Settings: w.settings,
			Phase:    w.phase,
			Families: families,
			Cutovers: func(ctx context.Context) (map[string]string, error) {
				rows, err := w.records.Cutovers(ctx)
				if err != nil {
					return nil, err
				}
				w.reads = append(w.reads, "the cutover rows")
				states := make(map[string]string, len(rows))
				for _, row := range rows {
					states[row.Family] = row.State
				}
				return states, nil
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
			RecordedFreshNames: func(ctx context.Context) (map[string][]string, map[string]string, error) {
				fresh, err := w.readers.FreshNames(ctx, nc, deployments, families, w.o.dispatchDatabaseFile, w.o.daemonDatabases)
				if err == nil {
					w.reads = append(w.reads, "the recorded fresh names")
				}
				return fresh.Names, fresh.Gone, err
			},
		})
		w.take(r, err)
		changes := streamChanges(r)
		write := func(stream string, writes, replaced uint64) {
			change := changes[stream]
			if change.Kind == "" {
				change.Kind = ChangeKept
			}
			change.Writes += writes
			change.Replaced += replaced
			changes[stream] = change
		}
		// Each barrier is one write the census made into its bucket, which the postcheck counts;
		// a put replacing an existing hold.barrier advances last_seq while leaving messages.
		for bucket, n := range barriers {
			write(kvStreamPrefix+bucket, n, barrierReplaced[bucket])
		}
		if w.reported {
			w.reads = append(w.reads, "the streams and consumers the census listed")
		}
		if refused := streamsRefusal(r, err); refused != nil {
			return changes, nil, leftBy(r, holdID, barriers, refused)
		}
		outputs, err := reconcileStreamIDs(ctx, nc, w.readers.Stores, deployments, families, w.o.daemonDatabases, w.stdout)
		// A reconcile that is UNKNOWN makes the report read UNKNOWN, as the census's exit does.
		var unknown *Unknown
		if errors.As(err, &unknown) {
			w.result.Unknown = append(w.result.Unknown, unknown.What)
		}
		return changes, outputs, leftBy(r, holdID, barriers, err)
	}
	return c
}

// leftBy is err, a streams run's failure after its intent, as the stop's record of what the run
// left: a *Left naming each change the report made (a stream made or raised, a consumer or stream
// removed), this hold's barrier key in each bucket of barriers, which the census put and nothing it
// does deletes (a stop names every change its command's runs made and did not undo), and each
// change a *Left err carries (a daemon store's stream id rewritten before the census stopped,
// reconcileStreamIDs) when there is any, else err itself, which RunHeld records as
// holdrecord.LeftUnchanged, or as an UNKNOWN's account (unknownLeft).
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
	var inner *Left
	if errors.As(err, &inner) {
		changed = append(changed, inner.What)
		err = inner.Err
	}
	if len(changed) == 0 {
		return err
	}
	return &Left{What: strings.Join(changed, "; "), Err: err}
}

// barrierExists reports whether bucket's stream currently holds a stored message on the fixed
// barrier key ($KV.<bucket>.hold.barrier), read via STREAM.MSG.GET (last_by_subj) so a barrier put
// that replaces it is counted as a replacement by the postcheck.
func barrierExists(ctx context.Context, nc *nats.Conn, bucket string) (bool, error) {
	_, err := lastBySubject(ctx, nc, bucket, kvrecords.HoldBarrierKey)
	if err == nil {
		return true, nil
	}
	var apiErr *jetstream.APIError
	if errors.As(err, &apiErr) && apiErr.ErrorCode == jetstream.JSErrCodeMessageNotFound {
		return false, nil
	}
	return false, err
}

// reconcileStreamIDs has stores bring every daemon store's StreamID to ENVOY_NOTIFICATIONS'
// current identity, after the census's complete listing and its phase and convert checks, each
// store read at the address its one source names (deployments). Each store it changed is printed
// as `CHANGED daemon/<P>: stream_id "old" -> "new"` and named in the census's done entry as
// stream_id.daemon/<P>; each store gone as `GONE daemon/<P>: database <db> on instance <instance>
// (the operator's file states <instance>): <answer>`, named as gone.daemon/<P> with the text after
// `daemon/<P>: `; and each store already consistent, which the writer left unchanged, as
// `RECONCILED daemon/<P>: stream_id "id" unchanged`, or `RECONCILED daemon/<P>: no stream_id
// recorded, unchanged` for one that records none yet, named in no output, since the census wrote
// nothing there. The stores are the daemons' own databases, no stream of the hub, so the
// postcheck counts none of these writes. With no stores, a listing of the stores' addresses it
// cannot read (deployments, which it reads once and hands the writer), or an error of the writer's
// (a malformed --daemon-database, a stream with no identity), it is UNKNOWN. A store the writer
// places (changed, gone or already consistent) whose project not exactly one source of the listing
// names (notOneSource), and a store it marks gone at an instance other than the one the operator's
// file states (or at none), is left unreconciled and not printed gone or reconciled. With any store
// left unreconciled, which it names with why, it is UNKNOWN and the census writes no done entry; a
// store changed before that is then named as what the run left (a *Left), so the stop does not
// record the run as unchanged.
func reconcileStreamIDs(ctx context.Context, nc *nats.Conn, stores StreamIDWriter, deployments DaemonDeployments, families, daemonDatabases []string, stdout io.Writer) (map[string]string, error) {
	if stores == nil {
		return nil, unknownf(StepPostcheck, ErrNoStoreWriter, "reconcile the daemon stores' stream ids")
	}
	if deployments == nil {
		return nil, unknownf(StepPostcheck, nil, "reconcile the daemon stores' stream ids: no reader of the stores' addresses")
	}
	listed, err := deployments(ctx)
	if err != nil {
		return nil, unknownf(StepPostcheck, err, "reconcile the daemon stores' stream ids: read the stores' addresses")
	}
	result, err := stores(ctx, nc, func(context.Context) ([]DaemonDeployment, error) { return listed, nil }, families, daemonDatabases)
	if err != nil {
		return nil, unknownf(StepPostcheck, err, "reconcile the daemon stores' stream ids")
	}
	if err := result.Covers(families); err != nil {
		return nil, unknownf(StepPostcheck, err, "reconcile the daemon stores' stream ids")
	}
	// A store is read only at the address exactly one source names, and it is gone only at the
	// instance that source names and the operator's file states, both: a 3D000 from another server
	// is no evidence that the live store is gone. The writer refuses such stores before it connects;
	// this check stands beside it, and leaves each such store the writer placed unreconciled.
	unreconciled := slices.Clone(result.Unreconciled)
	sourced := func(project string) bool {
		why := notOneSource(listed, project)
		if why != "" {
			unreconciled = append(unreconciled, UnreconciledStore{Project: project, Reason: why})
		}
		return why == ""
	}
	for _, c := range result.Changed {
		sourced(c.Project)
	}
	var gone []GoneStore
	for _, g := range result.Gone {
		switch {
		case !sourced(g.Project):
		case g.Instance == "" || g.Instance != g.StatedInstance:
			unreconciled = append(unreconciled, UnreconciledStore{Project: g.Project, Reason: fmt.Sprintf(
				"gone at instance %q, and the operator's file states %q: a store is gone only at the instance both name", g.Instance, g.StatedInstance)})
		default:
			gone = append(gone, g)
		}
	}
	var reconciled []ReconciledStore
	for _, s := range result.Reconciled {
		if sourced(s.Project) {
			reconciled = append(reconciled, s)
		}
	}
	outputs := map[string]string{}
	var changed []string
	for _, c := range result.Changed {
		line := fmt.Sprintf("%s%s: stream_id %q -> %q", daemonFamilyPrefix, c.Project, c.From, c.To)
		fmt.Fprintln(stdout, "CHANGED "+line)
		outputs["stream_id."+daemonFamilyPrefix+c.Project] = line
		changed = append(changed, "stream_id of "+line)
	}
	for _, g := range gone {
		text := fmt.Sprintf("database %s on instance %s (the operator's file states %s): %s", g.Database, g.Instance, g.StatedInstance, g.Answer)
		fmt.Fprintf(stdout, "GONE %s%s: %s\n", daemonFamilyPrefix, g.Project, text)
		outputs["gone."+daemonFamilyPrefix+g.Project] = text
	}
	for _, s := range reconciled {
		recorded := fmt.Sprintf("stream_id %q", s.StreamID)
		if s.StreamID == "" {
			recorded = "no stream_id recorded,"
		}
		fmt.Fprintf(stdout, "RECONCILED %s%s: %s unchanged\n", daemonFamilyPrefix, s.Project, recorded)
	}
	if len(unreconciled) == 0 {
		return outputs, nil
	}
	reasons := make([]string, len(unreconciled))
	for i, u := range unreconciled {
		reasons[i] = daemonFamilyPrefix + u.Project + ": " + u.Reason
	}
	// Each store found gone is named beside the stores left unreconciled, with the server's answer
	// and its address, so the stop that records this run records them too.
	goneText := ""
	for _, g := range gone {
		goneText += fmt.Sprintf("; found gone: %s%s: %s", daemonFamilyPrefix, g.Project, outputs["gone."+daemonFamilyPrefix+g.Project])
	}
	err = unknownf(StepPostcheck, nil, "reconcile the daemon stores' stream ids: left unreconciled: %s%s", strings.Join(reasons, "; "), goneText)
	if len(changed) > 0 {
		return nil, &Left{What: strings.Join(changed, "; "), Err: err}
	}
	return nil, err
}

// notOneSource is why listed does not give project's daemon store one address, naming each source
// it found: a store is read only at the address exactly one source names, its daemon's Deployment
// (DaemonProjectAnnotation) or, Retired, its entry of RetiredStoresConfigMap, as
// KubeDaemonDeployments reads them. It is "" for a store exactly one source names.
func notOneSource(listed []DaemonDeployment, project string) string {
	var sources []string
	for _, d := range listed {
		switch {
		case d.Annotations[DaemonProjectAnnotation] != project:
		case d.Retired:
			sources = append(sources, fmt.Sprintf("the entry of ConfigMap %s/%s (keys %s%s, %s%s)",
				RetiredStoresNamespace, RetiredStoresConfigMap, project, RetiredStoreDatabaseSuffix, project, RetiredStoreInstanceSuffix))
		default:
			sources = append(sources, "Deployment "+DaemonNamespace+"/"+d.Name)
		}
	}
	switch len(sources) {
	case 1:
		return ""
	case 0:
		return fmt.Sprintf("no source names its address: no Deployment of namespace %s (annotation %s) and no entry of ConfigMap %s/%s",
			DaemonNamespace, DaemonProjectAnnotation, RetiredStoresNamespace, RetiredStoresConfigMap)
	}
	return "not one source names its address: " + strings.Join(sources, " and ")
}

// daemonFamilyPrefix begins each daemon's cutover family, daemon/<project key>.
const daemonFamilyPrefix = "daemon/"

// daemonFamilies are the daemon/<P> families of the broker's cutover rows, each once, sorted: the
// daemon stores a census or hub-restore's abort reconciles.
func daemonFamilies(rows []holdrecord.CutoverRow) []string {
	var families []string
	for _, row := range rows {
		if strings.HasPrefix(row.Family, daemonFamilyPrefix) && !slices.Contains(families, row.Family) {
			families = append(families, row.Family)
		}
	}
	slices.Sort(families)
	return families
}

// censusFamilies are the families a census reads and reconciles: every family of the broker's
// cutover rows (session, dispatch and each daemon/<P>), each once, sorted, in whatever state; the
// census's convert check then refuses one whose row is not done. The --family values are optional:
// given, they are a check of the operator's intent against those rows, and when the two sets differ
// the census is UNKNOWN, naming each family a row holds that the values leave out and each value no
// row holds, before it reads or removes anything. So it never removes a consumer of a family whose
// fresh names it did not read, nor reconciles fewer daemon stores than the rows name.
func censusFamilies(ctx context.Context, records *holdrecord.Client, given []string) ([]string, error) {
	rows, err := records.Cutovers(ctx)
	if err != nil {
		return nil, err
	}
	var recorded []string
	for _, row := range rows {
		if !slices.Contains(recorded, row.Family) {
			recorded = append(recorded, row.Family)
		}
	}
	slices.Sort(recorded)
	if len(given) > 0 {
		var problems []string
		for _, family := range recorded {
			if !slices.Contains(given, family) {
				problems = append(problems, family+" has a cutover row and no --family")
			}
		}
		for _, family := range given {
			if problem := family + " is a --family with no cutover row"; !slices.Contains(recorded, family) && !slices.Contains(problems, problem) {
				problems = append(problems, problem)
			}
		}
		if len(problems) > 0 {
			return nil, unknownf(StepPreflight, nil, "the census's families are the cutover rows' families, and the --family values differ: %s", strings.Join(problems, "; "))
		}
	}
	return recorded, nil
}

// censusReady is what a census checks before it sets or takes any hold, each a check that needs
// no write: readers holds the census's three readers (the recorded session consumers, the recorded
// fresh names and the daemon stores' stream-id writer), without any of which the census is UNKNOWN
// whatever the hub holds, and the --family values given, if any, are the cutover rows' families
// (censusFamilies). Either failing is UNKNOWN, with no hold prepared or set, no intent and no
// barrier key, so nothing is left that only `hold abort` ends.
func censusReady(ctx context.Context, records *holdrecord.Client, readers CensusReaders, given []string) error {
	for _, reader := range []struct {
		missing bool
		err     error
	}{{readers.Recorded == nil, ErrNoRecordReader}, {readers.FreshNames == nil, ErrNoFreshNamesReader}, {readers.Stores == nil, ErrNoStoreWriter}} {
		if reader.missing {
			return unknownf(StepPreflight, reader.err, "the census's readers")
		}
	}
	_, err := censusFamilies(ctx, records, given)
	return err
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
// report is an *Unknown, a failing one a *Refusal, so the run writes no done entry for either.
func streamsRefusal(r streams.Report, err error) error {
	switch {
	case err != nil:
		return err
	case len(r.Unknown) > 0:
		return unknownf(StepPostcheck, nil, "%s", strings.Join(r.Unknown, "; "))
	case r.ExitCode() != 0:
		var failed []string
		for _, f := range r.Failures {
			failed = append(failed, f.String())
		}
		return refusef(StepPostcheck, "%s", strings.Join(failed, "; "))
	}
	return nil
}

// streamChanges is what a streams run did to each protected stream, for the postcheck: a stream it
// made is recreated, with no write of its own; one it raised or put back is kept. A stream outside
// streamset.HoldStreams that update makes or raises, or that the census updates back, is not the
// postcheck's, since step 1 reads only those: ENVOY_MEASURE, which the hold does not protect
// (streamset.MeasureStream), and the Legion task bucket (legiontasks.Stream), whose one writer, the
// Legion daemon, the hold refuses with every other client, so neither change holds a write the
// hold must account for.
func streamChanges(r streams.Report) map[string]Change {
	protected := streamset.HoldStreams()
	changes := map[string]Change{}
	for _, f := range r.Changes {
		if f.Consumer == "" && f.What == "made" && slices.Contains(protected, f.Stream) {
			changes[f.Stream] = Change{Kind: ChangeRecreated}
		}
	}
	return changes
}

// daemonShapes reads each --daemon-consumer, <name>=<filter>[,<filter>...], as a Legion daemon's
// pull consumer of the notification stream, acknowledged one message at a time. An empty filter,
// between, before or after the commas, is refused: no daemon's consumer holds one, so as a filter
// of the declared shape it would make the daemon's own consumer read as undeclared, which the
// census deletes.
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
