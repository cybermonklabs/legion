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

const usageText = `usage: envoy-infra topology apply --servers <urls> (--token-file <path> | --seed-file <path> | --google-audience <audience>) [--set <set>] [--stores <names>] [--max-store-bytes <bytes>] [--admit-wait <duration>] [--placement-wait <duration>] [--webhook-intake]
       envoy-infra topology check --servers <urls> (--token-file <path> | --seed-file <path>) [--set <set>] [--stores <names>] [--max-store-bytes <bytes>] [--admit-wait <duration>] [--webhook-intake]
       envoy-infra topology list --json [--set <set>] [--webhook-intake]
  apply makes missing stores and their declared consumers, and updates toward the declared
    settings without deleting any of them or lowering a limit. While every failure of a run is a
    create, or an update that raises a stream's replicas, answered "no suitable peers for
    placement, peer offline" (error code 10005), as a hub answers after a member's route pool
    registers again until that member's next statistics reach the meta leader and while a member
    is down; a request answered "JetStream system temporarily unavailable" (error code 10008);
    a read of a stream no member answers within 5 seconds, these two as a hub leaves them while
    it elects a leader; or, for a store that carries an identity, a read that another member than
    its leader answers, or an update while its leader has led for less than a minute, apply runs
    again after each pause of 1 second, a chosen length, until a run is taken or fails another
    way, --placement-wait passes, or the command is stopped. It logs each such answer with the
    time. A create or an update answered 10008, or 10005 for a peer
    offline, which the hub may still have made, is listed once a later run is taken.
  check reads the declared stores and consumers without changing anything and compares every
    key of each configuration; each difference is printed on its own line, named by its JSON
    key.
  Except with --set native, both also take fan-out's readers of the notification stream, which the
    table does not declare:
    apply makes and updates each by its name, after the table's rows, and check compares it. Neither
    reports or changes that stream's own configuration, but for the two settings and the lanes below.
    Where the hub has no such stream, apply makes none of them, says so on standard error and is not
    failed by it; check reports each as missing.
  Where a run takes those readers, apply also sets deny_delete and deny_purge on that stream, under
    which no client can delete or purge a message of it, and check prints each of the two that is off
    as a difference. nats-server turns neither off again. apply sends both in one update, with the
    rest of the configuration as the stream's leader holds it. It updates only under a leader that has
    led for a minute, and runs again until then. Where the stream holds both, it sends no update and
    prints a line that says so.
  ENVOY_TOPOLOGY_ADD_LANES names, comma-separated, lanes of that stream that apply adds and check
    wants, whatever --stores selects: notifications.envoy.list.*, notifications.envoy.notice.>,
    notifications.envoy.deadletter.*.* and notifications.envoy.brokerwake.>. Any other name ends the
    command with exit code 2 before it connects, and so does the setting with --set native. apply
    takes the configuration from the stream's leader and sends it back with the lanes added and
    nothing else changed; it updates only under a leader that has led for a minute, and runs again
    until then. It removes no lane, also not one that a later run names no more. Where the hub has no
    such stream, apply says so on standard error and is not failed by it. check prints each named
    lane that the stream lacks as a difference. Unset or empty, neither looks at that stream's lanes.
    Set it only once the hub's login level denies these lanes to every login but their writers.
  ENVOY_COPIED_BUCKET_REPAIR=first:envoy_role_groups says that the hub gets its first role service.
    Where it holds no store of the role service that the run's set has, apply then makes
    KV_envoy_role_groups and KV_envoy_role_groups_copy before the others and writes the first record
    of each role group, which leaves its roles with the listener. Without it, apply makes none of them
    there, and apply and check print a line that says so and are not failed by it. With --set one it
    can stay: where another store of the role service stands without these two, they are lost, and a
    run makes neither and exits 1. With --set today take it out after the first run: a hub that has
    lost both stores looks the same there, and a new record gives the roles of a group that the role
    service serves a second holder. Where one of the two stands, apply makes the other with or without
    it. The word can also stand last in a list behind a comma. Any other value that holds first: ends
    the command with exit code 2 before it connects.
  Where a run takes fan-out's readers, it also looks for the stream ENVOY_CI_REVISIONS, a leftover of
    earlier releases. apply deletes it if it was never used, and prints a line that says so or why it
    stays: a message was once stored in it, a program waits on its consumer dispatch-ci-revisions, or
    it has another consumer. check prints a line while it stands. Neither is failed by it, nor by an
    auth service of an earlier release that refuses these calls: then one line on standard error says
    so.
  Beside those readers, those lanes and that stream, apply and check act only on the selected rows.
  list prints the selected rows as one JSON object without connecting: fileStore (the bytes
    each hub member's file store needs: the byte limits of the stores that have one, with a tenth
    more for Raft; an unbounded bucket adds nothing), each store's name, kind, byte and
    message limits, age, copies, durables and subjects, and readers: for each stream the table does
    not declare and on which apply makes readers, its name and their durables.
  --webhook-intake includes KV_envoy_webhook_handled, the bucket for the webhook repeat guard.
    It adds the bucket's 25 GiB byte limit plus Raft room to list's fileStore. The bucket belongs on
    the servers that hold the log, so --set native refuses the flag.
  --servers is the hub's NATS URLs, comma-separated.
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
    Each must be a store of the run's set, and KV_envoy_role_groups and KV_envoy_role_groups_copy go
    only together. Without it, apply and check use every row
    enabled by the other flags. With it, they take fan-out's readers of the notification stream only
    where --set is given too.
  --max-store-bytes caps the byte limit of each store that apply makes: the store gets the smaller
    of the cap and its declared limit, and the line that names it gives both. A store that stands
    with a limit between the two stays as it is and is no difference for check, one below the cap is
    raised to it, and a store that declares no byte limit gets none. A later run without the cap
    raises each limit to the declared one. KV_envoy_webhook_handled takes no cap below its 25 GiB,
    since the listener refuses a smaller bucket and then answers each webhook with an error. It
    defaults to 0, no cap.
  --token-file holds the topology service's token for the auth service. --seed-file instead
    holds a static topology user's nkey seed. apply also takes --google-audience for a Google
    service identity token from the metadata server. Choose exactly one credential.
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
    subject. A bound that cancels retry acquisition keeps the last refusal and last refused
    subject; other cancellation, credential-read failures and connection errors keep their own
    errors. At 0 the first refusal of either kind ends the command, and a refused request ends
    check whatever the bound.
  --placement-wait bounds apply's wait on those answers, from its first such answer; past it
    apply exits 1 with the last answer. It defaults to 0, no bound of its own, unlike
    --admit-wait's 0: a member that stays down, or a hub that stays without a leader, then holds
    apply until the command gets SIGINT or SIGTERM, as a Job's deadline sends it. apply alone takes
    it.
  --help prints this help.
  Exit codes: 0 applied or no differences; 1 a difference, refusal or failed request; 2 usage.
`

const admissionInterval = 10 * time.Second

// Command runs `envoy-infra topology` with args, the words after "topology", and returns its
// exit code.
func Command(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return commandWithClock(ctx, args, stdout, stderr, clock.Real())
}

func commandWithClock(ctx context.Context, args []string, stdout, stderr io.Writer, c admissionClock) int {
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
	set := flags.String("set", todaySet, "the set of servers the run is for: today, native or one")
	stores := flags.String("stores", "", "comma-separated declared stream names")
	maxStoreBytes := flags.Int64("max-store-bytes", 0, "the cap on the byte limit of each store the run makes")
	var googleAudience string
	if word == "apply" {
		flags.StringVar(&googleAudience, "google-audience", "", "the topology service's Google identity token audience")
	}
	admitWait := flags.Duration("admit-wait", 0, "the bound on waiting for authorization")
	placementWait := flags.Duration("placement-wait", 0, "the bound on applying again on a peer offline or a hub with no leader")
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
		if word == "apply" {
			return usage("exactly one of --token-file, --seed-file and --google-audience is required")
		}
		return usage("exactly one of --token-file and --seed-file is required, not both or neither")
	}
	if *servers == "" {
		return usage("--servers is required")
	}
	if !isSet(*set) {
		return usage(setRefusal)
	}
	lanes, err := lanesToAdd(os.Getenv(addLanesEnvVar), *set)
	if err != nil {
		return usage(err.Error())
	}
	first, err := readFirstGroups(os.Getenv(firstGroupsEnvVar))
	if err != nil {
		return usage(err.Error())
	}
	if *maxStoreBytes < 0 {
		return usage("--max-store-bytes must be 0 or greater")
	}
	if *admitWait < 0 {
		return usage("--admit-wait must be 0 or greater")
	}
	if *placementWait < 0 {
		return usage("--placement-wait must be 0 or greater")
	}
	if word == "check" {
		set := false
		flags.Visit(func(f *flag.Flag) { set = set || f.Name == "placement-wait" })
		if set {
			return usage("--placement-wait is a flag of apply alone")
		}
	}
	readers, err := readersOn(*set)
	if err != nil {
		stderrf(stderr, "%s: %v\n", program, err)
		return 1
	}
	rows := topology.Declared()
	given := map[string]bool{}
	flags.Visit(func(f *flag.Flag) { given[f.Name] = true })
	selected := given["stores"]
	if selected {
		if !given["set"] {
			readers = nil
		}
		rows, err = SelectStores(strings.Split(*stores, ","))
		if err != nil {
			return usage(err.Error())
		}
		if groups, _, _ := splitRoleStores(rows); len(groups) == 1 {
			return usage(selectBothGroups)
		}
		if !*webhookIntake && slices.ContainsFunc(rows, isWebhookHandledStore) {
			return usage("selecting KV_envoy_webhook_handled requires --webhook-intake")
		}
	}
	leftover := len(readers) > 0
	rows, others, err := divideRows(*set, rows)
	if err != nil {
		stderrf(stderr, "%s: %v\n", program, err)
		return 1
	}
	if selected && len(others) > 0 {
		return usage(wrongSet(*set, others[0].Name()))
	}
	if *webhookIntake && *set == nativeSet {
		return usage(wrongSet(*set, "KV_"+topology.WebhookHandledBucket))
	}
	rows = selectedStores(rows, *webhookIntake)
	if 0 < *maxStoreBytes && *maxStoreBytes < topology.WebhookHandledMaxBytes && slices.ContainsFunc(rows, isWebhookHandledStore) {
		return usage(fmt.Sprintf("--max-store-bytes %d is below the %d bytes that the listener needs in KV_envoy_webhook_handled", *maxStoreBytes, topology.WebhookHandledMaxBytes))
	}
	besideGroups, err := storesBesideGroups(*set)
	if err != nil {
		stderrf(stderr, "%s: %v\n", program, err)
		return 1
	}
	for i := range rows {
		rows[i].MaxBytesCap = *maxStoreBytes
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
		wait := &grantWait{admit: admit, clock: c, bound: *admitWait, end: end, stderr: stderr, stores: rows, readers: readers, lanes: lanes, firstGroups: first, besideGroups: besideGroups}
		defer wait.close()
		changes, err := applyWhileMomentary(ctx, c, stderr, *placementWait, wait.apply)
		var printErr error
		for _, change := range changes {
			if _, printErr = fmt.Fprintln(stdout, change.String()); printErr != nil {
				break
			}
		}
		printOutputError(stderr, program, "the changes it made", printErr)
		if err != nil {
			printErrors(stderr, program, err)
			return 1
		}
		if wait.denied {
			if _, err := fmt.Fprintf(stdout, "stream %s holds deny_delete and deny_purge: nothing to set\n", bus.Stream); err != nil {
				printOutputError(stderr, program, "that "+bus.Stream+" holds both settings", err)
			}
		}
		nameLeftGroups(wait.groupsLeft, program, stdout, stderr)
		nameStrays(wait.held.work, wait.held, *set, others, program, stdout, stderr)
		if leftover {
			clearLeftover(wait.held.work, wait.held, true, program, stdout, stderr)
		}
		return 0
	}
	held, err := admit(ctx, false)
	if err != nil {
		stderrf(stderr, "%s: connect: %v\n", program, err)
		return 1
	}
	defer held.close()
	var differences []reconcile.Difference
	var groupsLeft bool
	if groups, _, rest := splitRoleStores(rows); len(groups) > 0 {
		var state groupsState
		state, err = readGroups(held.work, held, groups, besideGroups)
		if groupsLeft = err == nil && state == groupsNone; groupsLeft {
			rows = rest
		}
	}
	if err == nil {
		differences, err = reconcile.Check(held.work, held, rows)
	}
	if err == nil {
		var ofReaders []reconcile.Difference
		ofReaders, err = reconcile.CheckReaders(held.work, held, readers)
		differences = append(differences, ofReaders...)
	}
	if err == nil && len(readers) > 0 {
		var ofDenials []reconcile.Difference
		ofDenials, err = reconcile.CheckDenials(held.work, held, bus.Stream)
		differences = append(differences, ofDenials...)
	}
	if err == nil && len(lanes) > 0 {
		var ofLanes []reconcile.Difference
		ofLanes, err = reconcile.CheckLanes(held.work, held, bus.Stream, lanes)
		differences = append(differences, ofLanes...)
	}
	var printErr error
	for _, difference := range differences {
		if _, printErr = fmt.Fprintln(stdout, difference.String()); printErr != nil {
			break
		}
	}
	printOutputError(stderr, program, "the differences it found", printErr)
	if err != nil {
		printErrors(stderr, program, requestError(held.work, err))
		return 1
	}
	nameLeftGroups(groupsLeft, program, stdout, stderr)
	nameStrays(held.work, held, *set, others, program, stdout, stderr)
	if leftover {
		clearLeftover(held.work, held, false, program, stdout, stderr)
	}
	if len(differences) > 0 {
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
		return a.conn.RequestWithContext(ctx, subject, data)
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
	admit       func(context.Context, bool) (*attempt, error)
	clock       waitClock
	bound       time.Duration
	end         time.Time
	stderr      io.Writer
	held        *attempt
	lastSubject string
	lastRefusal error
	stores      []topology.Store
	readers     []topology.FixedReader
	lanes       []string
	denied      bool
	firstGroups bool
	// besideGroups are the other stores of the role service that the run's set has.
	besideGroups []topology.Store
	// groupsLeft says that the last run left the stores of the role groups unmade.
	groupsLeft bool
}

func (g *grantWait) apply(ctx context.Context) ([]reconcile.Change, error) {
	stores, readers := g.stores, g.readers
	if stores == nil {
		stores, readers = selectedStores(topology.Declared(), false), topology.FanoutLogReaders()
	}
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
		groups, roleStores, rest := splitRoleStores(stores)
		changes, err := reconcile.Apply(g.held.work, g.held, rest)
		made = append(made, changes...)
		if reconcile.OnlyRefusals(err) {
			changes, rolesErr := g.applyRoleStores(groups, roleStores)
			made = append(made, changes...)
			err = errors.Join(err, rolesErr)
		}
		if reconcile.OnlyRefusals(err) {
			changes, absent, readersErr := reconcile.ApplyReaders(g.held.work, g.held, readers)
			made = append(made, changes...)
			err = errors.Join(err, readersErr)
			for _, stream := range absent {
				stderrf(g.stderr, "%s made no reader on stream %s: the hub has no such stream; apply again once it stands\n", g.clock.Now().Format(time.RFC3339Nano), stream)
			}
		}
		if len(g.lanes) > 0 && reconcile.OnlyRefusals(err) {
			changes, found, lanesErr := reconcile.ApplyLanes(g.held.work, g.held, bus.Stream, g.lanes)
			made = append(made, changes...)
			err = errors.Join(err, lanesErr)
			if lanesErr == nil && !found {
				stderrf(g.stderr, "%s added no lane to stream %s: the hub has no such stream; apply again once it stands\n", g.clock.Now().Format(time.RFC3339Nano), bus.Stream)
			}
		}
		if len(readers) > 0 && reconcile.OnlyRefusals(err) {
			changes, found, denialsErr := reconcile.ApplyDenials(g.held.work, g.held, bus.Stream)
			made = append(made, changes...)
			err = errors.Join(err, denialsErr)
			g.denied = denialsErr == nil && found && len(changes) == 0
		}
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
		nats.Timeout(connectTimeout), nats.MaxReconnects(0), handler,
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
			return held.Stream == change.Stream && held.Consumer == change.Consumer && held.Field == change.Field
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
		if !reconcile.IsMomentary(err) {
			if err != nil && momentary != nil && ctx.Err() != nil {
				return finish(errors.Join(momentary, err))
			}
			return finish(err)
		}
		momentary = err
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
		stderrf(stderr, "%s %v; applying again until %s\n", now.Format(time.RFC3339Nano), err, until)
		ended := c.Sleep(ctx, pause)
		if ended == nil {
			ended = ctx.Err()
		}
		if ended != nil {
			return finish(errors.Join(err, ended))
		}
	}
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
