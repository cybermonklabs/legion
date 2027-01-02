package topology

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/redact"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

const usageText = `usage: envoy-infra topology apply --servers <urls> (--token-file <path> | --seed-file <path> | --google-audience <audience>) [--set <set>] [--stores <names>] [--max-store-bytes <bytes>] [--replicas <number>] [--admit-wait <duration>] [--placement-wait <duration>] [--webhook-intake]
       envoy-infra topology check --servers <urls> (--token-file <path> | --seed-file <path>) [--set <set>] [--stores <names>] [--max-store-bytes <bytes>] [--replicas <number>] [--admit-wait <duration>] [--owed-report <namespace>/<name>] [--webhook-intake]
       envoy-infra topology list --json [--set <set>] [--webhook-intake]
  apply makes missing stores and their declared consumers, and updates toward the declared
    settings while messages flow, without deleting any of them. It lowers no limit but the byte
    limit of a stream that holds no message, where the stream's row allows that. After it lowers
    one, it tries a raise that the hub refuses for want of room again for up to 5 seconds. It reads
    each store before it changes it and again after, and a setting the hub then holds other than
    the run meant ends the run in exit 1. While every failure of a run is a
    create, or an update that raises a stream's replicas, answered "no suitable peers for
    placement, peer offline" (error code 10005), as a hub answers after a member's route pool
    registers again until that member's next statistics reach the meta leader and while a member
    is down; a request answered "JetStream system temporarily unavailable" (error code 10008);
    a read of a stream no member answers within 5 seconds, these two as a hub leaves them while
    it elects a leader; for a stream that holds no message and whose byte limit apply would lower, a
    read that another member than the stream's leader answers; or, for ENVOY_MAILBOXES, for the
    buckets envoy_private_projects, envoy_session_records and envoy_fanout and for a store that
    stands without the identity that apply gives it, such a read, or an update while that leader has
    led for less than a minute, apply runs again after each pause of 1 second, a chosen length, until
    a run is taken or fails another way, --placement-wait passes, or the command is stopped. A
    refusal, a store the hub has no file-store room for or a missing store beside such an answer does
    not end the wait. It logs each such answer with the time. A create or an update answered 10008, or
    10005 for a peer offline, which the hub may still have made, is listed once a later run is taken.
  check reads the declared stores and consumers without changing anything and compares every
    key of each configuration; each difference is printed on its own line, named by its JSON
    key.
  None of them reads, reports or changes a stream the table does not declare, but for the leftover
    stream below. Each store apply
    makes or updates carries the table's version and the digest of its inputs in its metadata.
    The one input is the session bucket's age, which each reads from ENVOY_SESSION_MAX_AGE, a
    positive Go duration, or the table's own 2h0m0s where it is unset or blank.
  A store whose byte limit waits for numbers that are not known yet is unresolved: apply makes none
    of it and prints a line that names it and them. A keyed lane that a stream lacks and that
    ENVOY_TOPOLOGY_ADD_LANES does not name prints as owed too, and so does a setting whose row makes
    something smaller than the hub holds, where apply may not lower it: a byte, message or
    per-subject limit, an age, a count of copies or a consumer's limit of unacknowledged deliveries.
    apply names such a setting with both values and never sends it, and does the same with the first
    age of a store that has none, since the server deletes the older messages at once. A subject that a stream
    captures and its row does not declare, and a deny of deletes or purges that the row does not
    declare, came from a newer release: apply leaves both and names them. check prints each of
    these as owed, and neither command exits 1 for one alone.
  apply sets a first byte or message limit only on a stream that refuses a new message when it is
    full: on one that discards old messages it refuses the limit. Where the stream holds more than
    70% of the limit, apply sets none, prints it as owed with the numbers and exits 0, and check
    prints it as owed and exits 1: the row's limit is too small for what the hub holds. apply turns
    per-message TTLs on only in an empty stream, and refuses them in any other.
  A missing store held writes that an empty one in its place would hide, and no run can tell a lost
    store from one that this release has just added. So apply makes a missing store only where
    ENVOY_COPIED_BUCKET_REPAIR says so, on both sets of servers, under the hold or not. Otherwise it
    sends no create of it, names it with both repairs, applies every other store and exits 1. check
    names it on stderr in the same way.
  apply reads its pod input from the environment, and a malformed value exits 2:
    ENVOY_TOPOLOGY_HOLD unset or reserved holds the reserved rows, ENVOY_NOTIFICATIONS' and
      ENVOY_MAILBOXES'. For a reserved stream the hub holds, apply prints a held line, sends no
      create or update of the stream or its consumers, makes each declared consumer it lacks, and
      refuses every other difference it would change. Under the hold a refusal, an update the hub
      has no file-store room for included, exits 0. off holds nothing: the two are rows like any
      other, and a refusal exits 1.
    ENVOY_COPIED_BUCKET_REPAIR says which missing stores apply makes, empty: create, each one in every
      run, for a hub whose stores may start empty; create:<name>[,<name>]..., those that it names;
      create:all, each one. Unset and restore make none.
      create:<name>[,<name>]... and create:all need ENVOY_TOPOLOGY_REPORT. A bucket goes by its
      bucket name, a stream by its stream name, a reader by its durable name. apply names each in
      the record before it makes it, and makes each once for one value of the variable: a run after
      one that broke off makes the rest, and once nothing is missing the value makes nothing more. A
      run without such a value forgets it. A name that the table does not declare, or declares for the
      other set of servers, exits 2, unless the record shows the value as done.
    ENVOY_TOPOLOGY_REPORT, <namespace>/<name>, names the ConfigMap apply records its run in,
      through the pod's Kubernetes API access. Unset, apply writes no record.
    ENVOY_TOPOLOGY_STAND_UP is unset or 1, and changes nothing in this release.
  ENVOY_TOPOLOGY_ADD_LANES names, comma-separated, keyed lanes of ENVOY_NOTIFICATIONS that apply adds
    and check wants, whatever --stores selects and also under the hold: notifications.envoy.list.*,
    notifications.envoy.notice.>, notifications.envoy.deadletter.*.*, notifications.envoy.brokerwake.>
    and private.*.notifications.legion.wake. Any other name ends the command with exit code 2 before it
    connects, and so does the setting with --set native. apply takes the configuration from the
    stream's leader and sends it back with the lanes added and nothing else changed; it updates only
    under a leader that has led for a minute, and runs again until then. It removes no lane, also not
    one that a later run names no more. Where the hub has no such stream, apply says so on standard
    error and is not failed by it. check prints each named lane that the stream lacks as a difference.
    Set it only once the hub's login level denies these lanes to every login but their writers.
  Where a run takes ENVOY_NOTIFICATIONS, it also looks for the stream ENVOY_CI_REVISIONS, a leftover of
    earlier releases. apply deletes it if it was never used, and prints a line that says so or why it
    stays: a message was once stored in it, a program waits on its consumer dispatch-ci-revisions, or
    it has another consumer. check prints a line while it stands. Neither is failed by it, nor by an
    auth service of an earlier release that refuses these calls: then one line on standard error says
    so.
  --webhook-intake includes KV_envoy_webhook_handled, the bucket for the webhook repeat guard. Without
    it, each command leaves that row out.
    It adds the bucket's 25 GiB byte limit plus Raft room to list's fileStore. The bucket belongs on
    the servers that hold the log, so --set native refuses the flag.
  list prints the rows of its set, at the table's own inputs, as one JSON object without connecting: the
    table's version, fileStore (the bytes each hub member's file store needs: the byte limits of
    the stores that have one and of the retired streams, with a tenth more for Raft; a store
    without a byte limit adds nothing), each store's name, kind, byte, message and per-subject
    limits, age, copies, durables and subjects, and, in retired, the name, last byte limit, copies
    and durables of each stream the table no longer declares and a hub can still hold.
  --servers is the hub's NATS URLs, comma-separated. A command connects to one of them, and when
    that connection drops, it exits 1. Only apply connects again, and only after a request its
    grant refuses, within --admit-wait.
  --set says for which servers the run is, where a deployment has two sets of them. today, the
    default, takes the rows of the servers that hold the log, and native those of the native
    servers. one takes both, for a deployment with a single set. A cluster is native if native
    is one of the words between the hyphens of its name. native refuses every other cluster, also
    one without a name, and today and one refuse a native one: the run then exits 1 before it reads
    or changes a store. A store of the other servers is never made, compared or reported missing.
    Where it stands on these servers all the same, a run without --stores leaves it as it is and,
    after an apply that did not fail or a check, names it, which is no failure. one and native make
    each store in the account where the login stands. In the single account of a hub without
    accounts it stays there for good, so a deployment that plans accounts sets them up before its
    first run with either.
  --stores selects comma-separated stream names from topology list, including KV_ and OBJ_ prefixes.
    Each must be a store of the run's set. Without it, apply and check use every row enabled by the
    other flags. A selected store is a row like any other: the hold and the repair of a missing store
    stand for it too. apply refuses the flag beside ENVOY_TOPOLOGY_REPORT, whose record is of a run
    over every row of its set.
  --max-store-bytes caps the byte limit of each store that apply makes: the store gets the smaller
    of the cap and its declared limit, and the line that names it gives both. A store that stands
    with a limit between the two stays as it is and is no difference for check, one below the cap is
    raised to it, one with no limit gets the cap as its first limit, and a store that declares no
    byte limit gets none. A later run without the cap raises each limit to the declared one.
    KV_envoy_webhook_handled takes no cap below its 25 GiB, since the listener refuses a smaller
    bucket and then answers each webhook with an error. It defaults to 0, no cap.
  --replicas is how many copies the hub keeps of each store, from 1 to 5, in place of the table's 3.
    Use 1 for a hub of one server, which can keep no more. Each declared reader has as many copies as
    its store, and with 1 it is kept on file, so that it outlives a restart of the server. Give the
    same number to apply and to check. apply raises a store that stands with fewer copies, but not a
    reserved one under the hold. A store that stands with more keeps them, and both commands name it as
    owed. Before a hub that was made with 1 gets a higher number, delete the reader catchup-old-mail of
    ENVOY_MAILBOXES, and apply makes it again: with more copies it is kept in memory, and no reader
    changes from file to memory. It defaults to 0, the table's own.
  --token-file holds the topology service's token for the auth service. --seed-file instead
    holds a static topology user's nkey seed. apply also takes --google-audience
    for a Google service identity token from the metadata server. Choose exactly one credential.
  --admit-wait defaults to 0. It is one bound, from the command's start, on the wait for admission
    and apply's wait for a grant together. Authorization refusals are logged with the time and
    retried every 10 seconds until it passes. After a refusal, retry credential acquisition and
    connection use the remaining bound. At the bound the command stops waiting, cancels
    interruptible reads and discards late results. Opaque connection or TLS work, or file work
    the operating system cannot interrupt, may finish later unused. An acquisition ending at or
    after the bound starts no apply. The first acquisition before any refusal and already admitted
    work gain no deadline from this flag. Any other connection error ends the command at once.
    A request or a subscription of apply's that the grant refuses is logged as
    "<time> refused: <subject>"; apply then closes the connection and, 10 seconds later, connects
    again, which takes the auth service's grant at that moment, and applies again from the first
    row, until a run is taken or the bound passes, where it exits 1 naming the last refused
    subject. A bound that cancels retry acquisition keeps the last refusal and last refused subject; other cancellation,
    credential-read failures and connection errors keep their own errors. At 0 the first refusal
    of either kind ends the command, and a refused request ends check whatever the bound.
  --placement-wait bounds apply's wait on those answers, from its first such answer; past it
    apply exits 1 with the last answer. It defaults to 0, no bound of its own, unlike
    --admit-wait's 0: a member that stays down, or a hub that stays without a leader, then holds
    apply until the command gets SIGINT or SIGTERM, as a Job's deadline sends it. apply alone takes
    it.
  --owed-report makes check a scheduled one, after the record of the last apply that it names. The
    environment carries that record's key owed as ENVOY_TOPOLOGY_OWED. A store or a reader that is
    missing then exits 1 unless the record owes it, and a setting on a row that the hold left exits
    0. check prints each difference as without the flag. It exits 1 where ENVOY_TOPOLOGY_OWED is
    unset, empty or no list, as after a run that broke off.
  --help prints this help.
  Exit codes: 0 applied, or no difference but owed ones, or under the hold refusals alone, each of
    a store that stands; 1 a difference, for check a first limit owed too, a refusal outside the
    hold, a store the hub has no file-store room to make, a missing store that apply may not make,
    a setting other than the run meant, or a failed request or record write; 2 usage or a malformed
    pod input.
`

const admissionInterval = 10 * time.Second

// Command runs `envoy-infra topology` with args, the words after "topology", and returns its
// exit code.
func Command(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return run(ctx, args, stdout, stderr, surroundings{clock: clock.Real(), configMap: inClusterConfigMap})
}

type surroundings struct {
	clock     admissionClock
	configMap func(configMapName) configMaps
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer, around surroundings) int {
	c := around.clock
	word := ""
	if len(args) > 0 {
		word = args[0]
	}
	switch word {
	case "-h", "-help", "--help":
		stderrf(stderr, "%s", usageText)
		return 0
	case "list":
		return list(args[1:], stdout, stderr)
	case "apply", "check":
	default:
		stderrf(stderr, "envoy-infra topology: the subcommand is apply, check or list\n")
		stderrf(stderr, "%s", usageText)
		return 2
	}
	program := "envoy-infra topology " + word
	flags := flag.NewFlagSet(program, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	servers := flags.String("servers", "", "the hub's NATS URLs, comma-separated")
	tokenFile := flags.String("token-file", "", "the topology service's token file")
	seedFile := flags.String("seed-file", "", "the static topology user's nkey seed file")
	set := flags.String("set", topology.TodaySet, "the set of servers the run is for: today, native or one")
	maxStoreBytes := flags.Int64("max-store-bytes", 0, "the cap on the byte limit of each store the run makes")
	replicas := flags.Int("replicas", 0, "the copies of each store, 0 for the table's own")
	var googleAudience string
	if word != "check" {
		flags.StringVar(&googleAudience, "google-audience", "", "the topology service's Google identity token audience")
	}
	admitWait := flags.Duration("admit-wait", 0, "the bound on waiting for authorization")
	placementWait := flags.Duration("placement-wait", 0, "the bound on applying again on a peer offline or a hub with no leader")
	var storeNames []string
	flags.Func("stores", "comma-separated declared stream names", func(names string) error {
		storeNames = strings.Split(names, ",")
		return nil
	})
	var owedReportName string
	if word == "check" {
		flags.StringVar(&owedReportName, "owed-report", "", "the record whose key owed ENVOY_TOPOLOGY_OWED carries")
	}
	webhookIntake := flags.Bool("webhook-intake", false, "include the webhook repeat guard's bucket")
	usage := func(problem string) int {
		stderrf(stderr, "%s: %s\n", program, problem)
		stderrf(stderr, "%s", usageText)
		return 2
	}
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			stderrf(stderr, "%s", usageText)
			return 0
		}
		return usage("a flag it does not take, or a value it cannot parse")
	}
	if flags.NArg() > 0 {
		return usage("it takes no words after its flags")
	}
	googleAudience = strings.TrimSpace(googleAudience)
	credentials := 0
	for _, value := range [...]string{*tokenFile, *seedFile, googleAudience} {
		if value != "" {
			credentials++
		}
	}
	if credentials != 1 {
		if word != "check" {
			return usage("exactly one of --token-file, --seed-file and --google-audience is required")
		}
		return usage("exactly one of --token-file and --seed-file is required, not both or neither")
	}
	if *servers == "" {
		return usage("--servers is required")
	}
	if !topology.IsSet(*set) {
		return usage(setRefusal)
	}
	lanes, err := lanesToAdd(os.Getenv(addLanesEnvVar), *set)
	if err != nil {
		return usage(err.Error())
	}
	if *maxStoreBytes < 0 {
		return usage("--max-store-bytes must be 0 or greater")
	}
	if *replicas < 0 || *replicas > bus.MaxReplicas {
		return usage(fmt.Sprintf("--replicas must be from 1 to %d, or 0 for the table's own", bus.MaxReplicas))
	}
	if *admitWait < 0 {
		return usage("--admit-wait must be 0 or greater")
	}
	if *placementWait < 0 {
		return usage("--placement-wait must be 0 or greater")
	}
	sessionMaxAge, err := bus.ParseSessionMaxAge(os.Getenv(bus.SessionMaxAgeEnvVar))
	if err != nil {
		return usage(err.Error())
	}
	stores := topology.DeclaredFor(topology.Inputs{SessionMaxAge: sessionMaxAge})
	if _, ok := namespaced(owedReportName); owedReportName != "" && !ok {
		return usage(fmt.Sprintf("--owed-report is %q: want <namespace>/<name> of a ConfigMap", owedReportName))
	}
	if word != "apply" {
		set := false
		flags.Visit(func(f *flag.Flag) { set = set || f.Name == "placement-wait" })
		if set {
			return usage("--placement-wait is a flag of apply alone")
		}
	}
	if storeNames != nil {
		if stores, err = selectStores(stores, storeNames); err != nil {
			return usage(err.Error())
		}
		if !*webhookIntake && slices.ContainsFunc(stores, isWebhookHandledStore) {
			return usage("selecting KV_envoy_webhook_handled requires --webhook-intake")
		}
	}
	stores, others, err := divideRows(*set, stores)
	if err != nil {
		stderrf(stderr, "%s: %v\n", program, err)
		return 1
	}
	if storeNames != nil && len(others) > 0 {
		return usage(wrongSet(*set, others[0].Name()))
	}
	if *webhookIntake && *set == topology.NativeSet {
		return usage(wrongSet(*set, "KV_"+topology.WebhookHandledBucket))
	}
	stores = selectedStores(stores, *webhookIntake)
	if 0 < *maxStoreBytes && *maxStoreBytes < topology.WebhookHandledMaxBytes && slices.ContainsFunc(stores, isWebhookHandledStore) {
		return usage(fmt.Sprintf("--max-store-bytes %d is below the %d bytes that the listener needs in KV_envoy_webhook_handled", *maxStoreBytes, topology.WebhookHandledMaxBytes))
	}
	for i := range stores {
		stores[i].MaxBytesCap = *maxStoreBytes
		stores[i] = stores[i].WithCopies(*replicas)
	}
	var pod podInput
	if word != "check" {
		if pod, err = readPodInput(os.LookupEnv); err != nil {
			return usage(err.Error())
		}
	}
	if storeNames != nil && pod.report != nil {
		return usage(fmt.Sprintf("--stores selects a part of the set, and %s records a run over the whole set: give one of them", reportEnv))
	}
	if pod.word.text != "" {
		object, err := around.configMap(*pod.report).read(ctx)
		var made created
		if err == nil {
			made, err = createdBy(object.data, pod.word)
		}
		if err != nil {
			stderrf(stderr, "%s: read what %s has made: %v\n", program, pod.word.text, err)
			return 1
		}
		if unknown := pod.word.undeclared(stores); len(unknown) > 0 && !made.Done {
			if other := slices.IndexFunc(others, func(store topology.Store) bool {
				return slices.ContainsFunc(unknown, func(name string) bool { return declares(store, name) })
			}); other >= 0 {
				return usage(wrongSet(*set, others[other].Name()))
			}
			return usage(fmt.Sprintf("%s is %q: the table declares no store or reader %q; want a bucket, a stream that holds none, or a reader's durable name, such as envoy_fanout", bus.CopiedBucketRepairEnvVar, pod.word.text, unknown))
		}
	}

	readToken := func(ctx context.Context, bounded bool) (string, error) {
		if googleAudience != "" {
			return natscred.ReadServiceGoogle(ctx, googleAudience, "--google-audience")
		}
		if bounded {
			return readAcquisitionToken(ctx, *tokenFile)
		}
		return natscred.ServiceFile(*tokenFile, "--token-file").Read()
	}
	end := c.Now().Add(*admitWait)
	admit := func(ctx context.Context, bounded bool) (*attempt, error) {
		held, err := admitted(ctx, c, *servers, *seedFile, readToken, *admitWait, end, stderr, bounded)
		if err != nil {
			return nil, err
		}
		if err := refuseCluster(*set, held.conn.ConnectedClusterName()); err != nil {
			held.close()
			return nil, err
		}
		return held, nil
	}
	if word == "apply" {
		options := pod.options()
		options.Lowered = new(bool)
		wait := &grantWait{admit: admit, clock: c, bound: *admitWait, end: end, stderr: stderr, stores: stores, options: options, lanes: lanes}
		defer wait.close()
		return applyRun{program: program, stdout: stdout, stderr: stderr, clock: c, placementWait: *placementWait,
			wait: wait, set: *set, others: others, pod: pod, configMap: around.configMap}.run(ctx)
	}
	held, err := admit(ctx, false)
	if err != nil {
		stderrf(stderr, "%s: connect: %v\n", program, err)
		return 1
	}
	defer held.close()
	differences, err := reconcile.Check(held.work, held, stores, reconcile.Options{LowerEmpty: true})
	if err == nil && len(lanes) > 0 {
		var lacked []reconcile.Difference
		lacked, err = reconcile.CheckLanes(held.work, held, topology.Stream, lanes)
		differences = append(slices.DeleteFunc(differences, func(d reconcile.Difference) bool {
			return d.Owing == reconcile.OwedLane && slices.Contains(lanes, strings.Trim(d.Declared, `"`))
		}), lacked...)
	}
	var printErr error
	for _, difference := range differences {
		if _, printErr = fmt.Fprintln(stdout, difference.String()); printErr != nil {
			break
		}
		if difference.Field == "" && difference.Consumer == "" && difference.Lane == "" && difference.Owed == "" {
			stderrf(stderr, "%s: stream %s is missing: %s\n", program, difference.Stream, missingRepair(stores, difference.Stream))
		}
	}
	printOutputError(stderr, program, "the differences it found", printErr)
	if err != nil {
		printErrors(stderr, program, requestError(held.work, err))
		return 1
	}
	nameStrays(held.work, held, *set, others, program, stdout, stderr)
	clearLeftover(held.work, held, stores, false, program, stdout, stderr)
	passes := passes
	if owedReportName != "" {
		report, err := readOwedReport(os.Getenv(owedEnv))
		if err != nil {
			stderrf(stderr, "%s: read what the record %s owes: %v\n", program, owedReportName, err)
			return 1
		}
		passes = report.passes
	}
	if slices.ContainsFunc(differences, func(d reconcile.Difference) bool { return !passes(d) }) {
		return 1
	}
	return 0
}

func selectedStores(rows []topology.Store, webhookIntake bool) []topology.Store {
	if webhookIntake {
		return rows
	}
	return slices.DeleteFunc(rows, isWebhookHandledStore)
}

func isWebhookHandledStore(row topology.Store) bool {
	return row.Bucket != nil && row.Bucket.Bucket == topology.WebhookHandledBucket
}

type attempt struct {
	conn          *nats.Conn
	owner         *acquisitionState
	work          context.Context
	cancel        context.CancelCauseFunc
	callbacksDone chan struct{}
	slotOnce      sync.Once
	requestSlot   chan struct{}
}

func admitted(ctx context.Context, c admissionClock, servers, seedFile string, readToken func(context.Context, bool) (string, error), wait time.Duration, end time.Time, stderr io.Writer, bounded bool) (*attempt, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	work, cancel := context.WithCancelCause(ctx)
	held := &attempt{work: work, cancel: cancel}
	handler := func(options *nats.Options) error {
		done := make(chan struct{})
		held.callbacksDone = done
		options.AsyncErrorCB = func(_ *nats.Conn, _ *nats.Subscription, err error) {
			if errors.Is(err, nats.ErrPermissionViolation) {
				cancel(err)
			}
		}
		options.ClosedCB = func(*nats.Conn) { close(done) }
		return nil
	}
	acquired, err := awaitAdmission(work, c, servers, seedFile, readToken, wait, end, stderr, handler, bounded)
	if err != nil {
		cancel(nil)
		return nil, err
	}
	held.conn, held.owner = acquired.conn, acquired.owner
	return held, nil
}

func (a *attempt) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	return a.RequestMsgWithContext(ctx, &nats.Msg{Subject: subject, Data: data})
}

func (a *attempt) RequestMsgWithContext(ctx context.Context, request *nats.Msg) (*nats.Msg, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	a.slotOnce.Do(func() { a.requestSlot = make(chan struct{}, 1) })
	select {
	case a.requestSlot <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	const (
		reserved = iota
		launched
		declined
	)
	var launch atomic.Uint32
	msg, _, err := bus.Bounded(ctx, nil, func() (*nats.Msg, error) {
		if !launch.CompareAndSwap(reserved, launched) {
			return nil, ctx.Err()
		}
		defer func() { <-a.requestSlot }()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return a.conn.RequestMsgWithContext(ctx, request)
	})
	if launch.CompareAndSwap(reserved, declined) {
		<-a.requestSlot
	}
	if errors.Is(err, nats.ErrConnectionClosed) {
		select {
		case <-a.callbacksDone:
		case <-ctx.Done():
		}
		if canceled := ctx.Err(); canceled != nil {
			return nil, canceled
		}
	}
	return msg, err
}

func (a *attempt) close() {
	a.cancel(nil)
	a.owner.dispose()
	disposeConnection(a.conn)
}

var violationSubject = regexp.MustCompile(`Permissions Violation for [^"]*"([^"]+)"`)

func (a *attempt) refused() (string, bool) {
	cause := context.Cause(a.work)
	if !errors.Is(cause, nats.ErrPermissionViolation) {
		return "", false
	}
	if quoted := violationSubject.FindStringSubmatch(cause.Error()); quoted != nil {
		return quoted[1], true
	}
	return cause.Error(), true
}

type grantWait struct {
	admit func(context.Context, bool) (*attempt, error)
	// start runs on the first connection, before its first request to the hub.
	start       func(context.Context) error
	started     bool
	stores      []topology.Store
	options     reconcile.Options
	clock       waitClock
	bound       time.Duration
	end         time.Time
	stderr      io.Writer
	held        *attempt
	lastSubject string
	lastRefusal error
	// lanes are those that ENVOY_TOPOLOGY_ADD_LANES names.
	lanes []string
}

func (g *grantWait) applyOnce() ([]reconcile.Change, error) {
	if !g.started {
		if err := g.start(g.held.work); err != nil {
			return nil, err
		}
		g.started = true
	}
	changes, err := reconcile.Apply(g.held.work, g.held, g.stores, g.options)
	if len(g.lanes) == 0 || !reconcile.OnlyLeftAside(err) {
		return changes, err
	}
	added, found, lanesErr := reconcile.ApplyLanes(g.held.work, g.held, topology.Stream, g.lanes)
	if lanesErr == nil && found {
		changes = slices.DeleteFunc(changes, func(change reconcile.Change) bool {
			return change.Owing == reconcile.OwedLane && slices.Contains(g.lanes, lackedSubject(change))
		})
	}
	if lanesErr == nil && !found {
		stderrf(g.stderr, "%s added no lane to stream %s: the hub has no such stream; apply again once it stands\n", g.clock.Now().Format(time.RFC3339Nano), topology.Stream)
	}
	return append(changes, added...), errors.Join(err, lanesErr)
}

func (g *grantWait) apply(ctx context.Context) ([]reconcile.Change, error) {
	var made []reconcile.Change
	for {
		if g.held == nil {
			held, err := g.admit(ctx, g.bound > 0 && g.lastRefusal != nil)
			if errors.Is(err, errAcquisitionBoundEnded) {
				return made, g.ended()
			}
			if err != nil {
				err = fmt.Errorf("connect: %w", err)
				var ended *admissionWaitEnded
				if g.lastRefusal != nil && errors.As(err, &ended) {
					err = errors.Join(err, g.ended())
				}
				return made, err
			}
			g.held = held
		}
		changes, err := g.applyOnce()
		made = append(made, changes...)
		subject, refused := g.held.refused()
		if err == nil || !refused {
			return made, err
		}
		stderrf(g.stderr, "%s refused: %s\n", g.clock.Now().Format(time.RFC3339Nano), subject)
		g.lastSubject = subject
		g.lastRefusal = requestError(g.held.work, err)
		g.close()
		if g.bound == 0 {
			return made, g.lastRefusal
		}
		expired, slept := pauseBeforeRetry(ctx, g.clock, g.end)
		if slept != nil {
			return made, errors.Join(g.lastRefusal, slept)
		}
		if expired {
			return made, g.ended()
		}
	}
}

func (g *grantWait) ended() error {
	return errors.Join(fmt.Errorf("grant wait of %s ended; last refused subject: %s", g.bound, g.lastSubject), g.lastRefusal)
}

func (g *grantWait) close() {
	if g.held != nil {
		g.held.close()
		g.held = nil
	}
}

const connectTimeout = 10 * time.Second

func connect(ctx context.Context, servers, seedFile string, readToken func(context.Context, bool) (string, error), handler nats.Option, bounded bool) (*nats.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	state := ctx.Value(acquisitionStateKey{}).(*acquisitionState)
	options := []nats.Option{nats.Name("envoy-infra-topology"), nats.CustomInboxPrefix(natsgrant.TopologyInbox),
		// MaxReconnects(0) would still dial each of the other --servers.
		nats.Timeout(connectTimeout), nats.NoReconnect(), handler,
		nats.SetCustomDialer(state.dialer(net.Dialer{Timeout: connectTimeout})), nats.SkipHostLookup()}
	if seedFile != "" {
		credential, err := acquisitionSeed(ctx, seedFile)
		if err != nil {
			if errors.As(err, new(*fs.PathError)) {
				err = redact.File(err)
			}
			return nil, fmt.Errorf("--seed-file names a seed file that could not be read: %w", err)
		}
		options = append(options, credential)
	} else {
		token, err := readToken(ctx, bounded)
		if err != nil {
			return nil, err
		}
		options = append(options, nats.UserInfo(natscred.ServiceUser, token))
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return nats.Connect(servers, options...)
}

var errAcquisitionBoundEnded = errors.New("the admission wait ended")

type admissionWaitEnded struct {
	bound   time.Duration
	refusal error
}

func (e *admissionWaitEnded) Error() string {
	return fmt.Sprintf("admission wait of %s ended; last refusal: %v", e.bound, e.refusal)
}

func (e *admissionWaitEnded) Unwrap() error { return e.refusal }

func awaitAdmission(ctx context.Context, c admissionClock, servers, seedFile string, readToken func(context.Context, bool) (string, error), wait time.Duration, end time.Time, stderr io.Writer, handler nats.Option, bounded bool) (acquiredConnection, error) {
	if err := ctx.Err(); err != nil {
		return acquiredConnection{}, err
	}
	ended := errAcquisitionBoundEnded
	for {
		acquire, release := ctx, context.CancelFunc(func() {})
		if bounded {
			acquire, release = c.WithDeadline(ctx, end)
		}
		state := newAcquisition(acquire)
		var conn *nats.Conn
		var err error
		if bounded {
			conn, err = waitForAcquisition(state, servers, seedFile, readToken, handler)
		} else {
			conn, err = connect(state.ctx, servers, seedFile, readToken, handler, false)
			state.finish(conn, err)
		}
		if err == nil && state.accept(c, end, bounded) {
			release()
			return acquiredConnection{conn: conn, owner: state}, nil
		}
		state.dispose()
		timedOut := bounded && acquire.Err() != nil
		release()
		stopped := ctx.Err()
		if stopped == nil && bounded && (err == nil || timedOut || !c.Now().Before(end)) {
			stopped = ended
		}
		if stopped != nil {
			return acquiredConnection{}, stopped
		}
		if !authorizationRefusal(err) {
			return acquiredConnection{}, err
		}
		stderrf(stderr, "%s refused: %v\n", c.Now().Format(time.RFC3339Nano), err)
		if wait == 0 {
			return acquiredConnection{}, err
		}
		bounded, ended = true, &admissionWaitEnded{bound: wait, refusal: err}
		expired, slept := pauseBeforeRetry(ctx, c, end)
		if slept != nil {
			return acquiredConnection{}, slept
		}
		if expired {
			return acquiredConnection{}, ended
		}
	}
}

func pauseBeforeRetry(ctx context.Context, c waitClock, end time.Time) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	remaining := end.Sub(c.Now())
	if remaining <= 0 {
		return true, nil
	}
	if err := c.Sleep(ctx, min(admissionInterval, remaining)); err != nil {
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return !c.Now().Before(end), nil
}

const momentaryPause = time.Second

type waitClock interface {
	Now() time.Time
	Sleep(ctx context.Context, d time.Duration) error
}

type admissionClock interface {
	waitClock
	WithDeadline(context.Context, time.Time) (context.Context, context.CancelFunc)
}

func applyWhileMomentary(ctx context.Context, c waitClock, stderr io.Writer, bound time.Duration, apply func(context.Context) ([]reconcile.Change, error)) ([]reconcile.Change, error) {
	var changes, tentative []reconcile.Change
	finish := func(err error) ([]reconcile.Change, error) {
		if err == nil {
			return changes, nil
		}
		return slices.DeleteFunc(changes, func(change reconcile.Change) bool { return slices.Contains(tentative, change) }), err
	}
	list := func(change reconcile.Change, possiblyMade bool) {
		at := len(changes)
		if i := slices.IndexFunc(tentative, func(held reconcile.Change) bool {
			return held.Stream == change.Stream && held.Consumer == change.Consumer && held.Field == change.Field && held.Owed == change.Owed
		}); i >= 0 {
			at = slices.Index(changes, tentative[i])
			changes = slices.Delete(changes, at, at+1)
			tentative = slices.Delete(tentative, i, i+1)
		}
		if slices.Contains(changes, change) {
			return
		}
		changes = slices.Insert(changes, at, change)
		if possiblyMade {
			tentative = append(tentative, change)
		}
	}
	var end time.Time
	var momentary error
	for {
		made, err := apply(ctx)
		for _, change := range made {
			list(change, false)
		}
		var unanswered *reconcile.UnansweredWrite
		if errors.As(err, &unanswered) {
			for _, change := range unanswered.Changes {
				list(change, true)
			}
		}
		answer := withoutRefusals(err)
		if !reconcile.IsMomentary(answer) {
			if answer == nil {
				// This run read every store, so what only an earlier run left owed is done.
				changes = slices.DeleteFunc(changes, func(change reconcile.Change) bool {
					return change.Owed != "" && !slices.Contains(made, change)
				})
			}
			if err != nil && momentary != nil && ctx.Err() != nil {
				return finish(errors.Join(momentary, err))
			}
			return finish(err)
		}
		momentary = answer
		now := c.Now()
		if bound > 0 && end.IsZero() {
			end = now.Add(bound)
		}
		pause, until := momentaryPause, "a run is taken or the command is stopped"
		if !end.IsZero() {
			if !now.Before(end) {
				return finish(err)
			}
			pause, until = min(pause, end.Sub(now)), end.Format(time.RFC3339Nano)
		}
		stderrf(stderr, "%s %v; applying again until %s\n", now.Format(time.RFC3339Nano), answer, until)
		ended := c.Sleep(ctx, pause)
		if ended == nil {
			ended = ctx.Err()
		}
		if ended != nil {
			return finish(errors.Join(err, ended))
		}
	}
}

// withoutRefusals leaves out of err what another run finds again however long it waits, so that it
// does not hide a momentary answer beside it.
func withoutRefusals(err error) error {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		var kept []error
		for _, each := range joined.Unwrap() {
			kept = append(kept, withoutRefusals(each))
		}
		return errors.Join(kept...)
	}
	if errors.As(err, new(*reconcile.Refusal)) || errors.As(err, new(*reconcile.RoomRefusal)) || errors.As(err, new(*reconcile.MissingStore)) {
		return nil
	}
	return err
}

func authorizationRefusal(err error) bool {
	return errors.Is(err, nats.ErrAuthorization) || errors.Is(err, nats.ErrAuthExpired) ||
		errors.Is(err, nats.ErrAuthRevoked) || errors.Is(err, nats.ErrAccountAuthExpired)
}

func requestError(ctx context.Context, err error) error {
	cause := context.Cause(ctx)
	if err == nil || cause == nil || errors.Is(err, cause) {
		return err
	}
	if errors.Is(cause, nats.ErrPermissionViolation) ||
		errors.Is(err, context.Canceled) && !errors.Is(cause, context.Canceled) {
		return errors.Join(err, cause)
	}
	return err
}

func printErrors(w io.Writer, program string, err error) {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, child := range joined.Unwrap() {
			printErrors(w, program, child)
		}
		return
	}
	stderrf(w, "%s: %v\n", program, err)
}

func printOutputError(stderr io.Writer, program, what string, err error) {
	if err != nil {
		stderrf(stderr, "%s: could not print %s: %v\n", program, what, err)
	}
}

func stderrf(stderr io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(stderr, format, args...)
}
