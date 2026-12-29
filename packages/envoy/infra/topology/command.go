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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/redact"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natsconn"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

const usageText = `usage: envoy-infra topology apply --servers <urls> (--token-file <path> | --seed-file <path> | --google-audience <audience>) [--admit-wait <duration>] [--placement-wait <duration>] [--fixture-capacity <stream>=<bytes>]...
       envoy-infra topology check --servers <urls> (--token-file <path> | --seed-file <path>) [--admit-wait <duration>]
       envoy-infra topology deny-check --servers <urls> (--token-file <path> | --seed-file <path> | --google-audience <audience>) [--admit-wait <duration>] [--fixture-capacity <stream>=<bytes>]...
       envoy-infra topology list --json
  apply makes missing stores and their declared consumers, and updates toward the declared
    settings without deleting anything or lowering a limit. While every failure of a run is a
    create, or an update that raises a stream's replicas, answered "no suitable peers for
    placement, peer offline" (error code 10005), as a hub answers after a member's route pool
    registers again until that member's next statistics reach the meta leader and while a member
    is down; a request answered "JetStream system temporarily unavailable" (error code 10008); or
    a read of a stream no member answers within 5 seconds, the last two as a hub leaves them while
    it elects a leader, apply runs again after each pause of 1 second, a chosen length, until a
    run is taken or fails another way, --placement-wait passes, or the command is stopped. It logs
    each such answer with the time. A create or an update answered 10008, or 10005 for a peer
    offline, which the hub may still have made, is listed once a later run is taken.
  check reads the declared stores and consumers without changing anything and compares every
    key of each configuration; each difference is printed on its own line, named by its JSON
    key.
  deny-check reads the declared stores without changing anything, as apply under the same pod
    input finds them, and looks by the deny read for a fault in each protected family a capture
    the run would add covers, on a stream it would make or one whose subjects it would set: one
    line for each family, not judged on stdout or refused on stderr. A run that adds no such
    capture, one whose pod input makes apply exit without acting included, exits 0.
  None of them reads, reports or changes a stream the table does not declare. Each store apply
    makes or updates carries the table's version and the digest of its inputs in its metadata.
    The one input is the session bucket's age, which each reads from ENVOY_SESSION_MAX_AGE, a
    positive Go duration, or the table's own 2h0m0s where it is unset or blank.
  A store whose byte limit waits for inputs its owners owe is unresolved: apply makes none of it
    and prints a line that names it and what it waits for, check prints a missing one, and a
    setting only the held streams update makes, as owed, and neither exits 1 for it alone. apply
    prints a line for each such owed setting too, and for a keyed lane a stream lacks.
  A bucket a listener copies is never made: apply updates one the hub holds, names a missing one
    with its repair, applies every other store and exits 1.
  apply and deny-check read their pod input from the environment, and a malformed value exits 2:
    ENVOY_TOPOLOGY_HOLD unset or reserved holds the reserved rows, ENVOY_NOTIFICATIONS' and
      ENVOY_MAILBOXES'. For a reserved stream the hub holds, apply prints a held line, sends no
      create or update of the stream or its consumers, makes each declared consumer it lacks, and
      refuses every other difference. A reserved stream the hub lacks it makes only on a stack that
      has not cut, which the pre-cut grant the run expects shows, and only where its create
      captures no protected family: its first creation, one create of the complete row but its
      keyed lanes, which the hub refuses where the stream exists, a read back compared with the
      row, then its declared consumers. After the cut it refuses the missing stream. Under the
      hold a refusal, an update the hub has no file-store room for included, exits 0. off holds
      nothing, makes no missing reserved stream and refuses it, and a refusal exits 1.
    A protected family is a capture production does not hold, such as
      notifications.envoy.mailbox.> or notifications.envoy.control.>. This release cannot read
      that the auth service denies one, so it withholds each row that adds one to its stream.
      apply sends no create and no update of a withheld row's stream, held or not, prints it owed,
      waiting for the auth service, and exits 0 for it. check prints it owed and exits 0 for it;
      any other difference of that stream exits 1. deny-check looks for a fault in each such
      family and exits 1 where it finds one: no row of the release's family table covers the
      family, a builder of the release or a static user of the hub that the row does not name a
      writer can publish on it, an input is unset or a read failed, or the layout gate refuses.
      It prints a family with no fault as not judged and exits 0. It reads:
      ENVOY_TOPOLOGY_AUTH_CONF, <namespace>/<name> of the ConfigMap whose key auth.conf holds the
        hub's static users, read through the pod's Kubernetes API access;
      ENVOY_TOPOLOGY_ACCOUNTS_BLOCK, none where the render holds no accounts block, or the 64
        lowercase hex digits of the applied block, which the key layout of the ConfigMap
        envoy-deny-proofs in ENVOY_TOPOLOGY_REPORT's namespace must name.
    ENVOY_COPIED_BUCKET_REPAIR names the repair of a missing copied bucket: create, plain
      envoy-infra buckets create; restore, Recovery of the hub in the hub's manual, for a hub no
      plain create can repair. Unset names buckets create with --break-glass.
    ENVOY_TOPOLOGY_AUTH_SWITCH (on, off, mixed or empty), ENVOY_TOPOLOGY_STAND_UP (1 or unset)
      and ENVOY_TOPOLOGY_CUT_STATE (set, unset or absent) name the grant the run expects. apply's
      first request is a create of ENVOY_CI_EVENTS the server cannot parse: its JetStream error
      shows the pre-cut grant and its refusal the post-cut grant. A run that expects no grant, or
      whose probe shows another or neither within 5 seconds, exits 1 without acting.
    ENVOY_TOPOLOGY_REPORT, <namespace>/<name>, names the ConfigMap apply records its run in,
      through the pod's Kubernetes API access, and ENVOY_TOPOLOGY_AUTH_GENERATIONS,
      <namespace>/<deployment>=<generation>, comma-separated, the generations its job-hold
      key records. Unset, apply writes no record.
  list prints the declared table, at its own inputs, as one JSON object without connecting: the
    table's version, fileStore (the bytes each hub member's file store needs: the byte limits of
    the stores that have one and of the retired streams, with a tenth more for Raft; a store
    without a byte limit adds nothing), each store's name, kind, owner, byte and message limits,
    age, copies and durables, and, in retired, the name, last byte limit, copies and durables of
    each stream the table no longer declares and a hub can still hold.
  --servers is the hub's NATS URLs, comma-separated. A command connects to one of them, and when
    that connection drops, it exits 1. Only apply connects again, and only after a request its
    grant refuses, within --admit-wait.
  --token-file holds the topology service's token for the auth service. --seed-file instead
    holds a static topology user's nkey seed. apply and deny-check also take --google-audience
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
    again, which takes the auth service's grant at that moment, probes that grant as it did the
    first, and applies again from the first row, until a run is taken or the bound passes, where
    it exits 1 naming the last refused subject. A new connection whose probe shows another grant
    than the run expects ends the run in exit 1 before a write. A bound that cancels retry
    acquisition keeps the last refusal and last refused subject; other cancellation,
    credential-read failures and connection errors keep their own errors. At 0 the first refusal
    of either kind ends the command, and a refused request ends check and deny-check whatever the
    bound.
  --placement-wait bounds apply's wait on those answers, from its first such answer; past it
    apply exits 1 with the last answer. It defaults to 0, no bound of its own, unlike
    --admit-wait's 0: a member that stays down, or a hub that stays without a leader, then holds
    apply until the command gets SIGINT or SIGTERM, as a Job's deadline sends it. apply alone takes
    it.
  --help prints this help.
  --fixture-capacity gives a stream whose byte limit is owed a byte limit, for a fixture hub, never
    for production; apply and deny-check take it, once for each such stream, and refuse it for a
    stream the table does not declare or whose byte limit it states.
  Exit codes: 0 applied, or no difference but owed ones, or under the hold refusals alone, or no
    family deny-check refuses; 1 a difference, a refusal outside the hold, a missing copied
    bucket, a family deny-check refuses, a failed request or record write, or a run that exits
    without acting; 2 usage or a malformed pod input.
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
	case "apply", "check", "deny-check":
	default:
		stderrf(stderr, "envoy-infra topology: the subcommand is apply, check, deny-check or list\n")
		stderrf(stderr, "%s", usageText)
		return 2
	}
	program := "envoy-infra topology " + word
	flags := flag.NewFlagSet(program, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	servers := flags.String("servers", "", "the hub's NATS URLs, comma-separated")
	tokenFile := flags.String("token-file", "", "the topology service's token file")
	seedFile := flags.String("seed-file", "", "the static topology user's nkey seed file")
	var googleAudience string
	if word != "check" {
		flags.StringVar(&googleAudience, "google-audience", "", "the topology service's Google identity token audience")
	}
	admitWait := flags.Duration("admit-wait", 0, "the bound on waiting for authorization")
	placementWait := flags.Duration("placement-wait", 0, "the bound on applying again on a peer offline or a hub with no leader")
	capacities := fixtureCapacities{}
	if word != "check" {
		flags.Var(capacities, "fixture-capacity", "a byte limit for a stream whose byte limit is owed, on a fixture hub, <stream>=<bytes>")
	}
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
	stores, err := withFixtureCapacities(topology.DeclaredFor(topology.Inputs{SessionMaxAge: sessionMaxAge}), capacities)
	if err != nil {
		return usage(err.Error())
	}
	if word != "apply" {
		set := false
		flags.Visit(func(f *flag.Flag) { set = set || f.Name == "placement-wait" })
		if set {
			return usage("--placement-wait is a flag of apply alone")
		}
	}
	var pod podInput
	if word != "check" {
		if pod, err = readPodInput(os.LookupEnv); err != nil {
			return usage(err.Error())
		}
	}
	switch {
	case word == "apply" && pod.expect == 0:
		stderrf(stderr, "%s: exits without acting: %s\n", program, pod.refusal)
		return 1
	case word == "deny-check" && pod.expect == 0:
		stderrf(stdout, "the topology Job exits without acting, so the run adds no capture: %s\n", pod.refusal)
		return 0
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
		return admitted(ctx, c, *servers, *seedFile, readToken, *admitWait, end, stderr, bounded)
	}
	if word == "apply" {
		wait := &grantWait{admit: admit, clock: c, bound: *admitWait, end: end, stderr: stderr, stores: stores,
			options: reconcile.Options{Hold: pod.hold, BeforeCut: pod.expect == preCut, Withheld: withheldFamilies}}
		defer wait.close()
		return applyRun{program: program, stdout: stdout, stderr: stderr, clock: c, placementWait: *placementWait,
			wait: wait, pod: pod, configMap: around.configMap}.run(ctx)
	}
	held, err := admit(ctx, false)
	if err != nil {
		stderrf(stderr, "%s: connect: %v\n", program, err)
		return 1
	}
	defer held.close()
	if word == "deny-check" {
		return denyCheckRun{program: program, stdout: stdout, stderr: stderr, stores: stores, pod: pod,
			configMap: around.configMap}.run(held.work, held)
	}
	differences, err := reconcile.Check(held.work, held, stores, withheldFamilies)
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
	if slices.ContainsFunc(differences, func(d reconcile.Difference) bool { return d.Owed == "" }) {
		return 1
	}
	return 0
}

type fixtureCapacities map[string]int64

func (f fixtureCapacities) String() string { return fmt.Sprint(map[string]int64(f)) }

func (f fixtureCapacities) Set(value string) error {
	stream, raw, ok := strings.Cut(value, "=")
	limit, err := strconv.ParseInt(raw, 10, 64)
	if !ok || stream == "" || err != nil || limit <= 0 {
		return fmt.Errorf("--fixture-capacity %q is no <stream>=<bytes> with a positive byte count", value)
	}
	if _, held := f[stream]; held {
		return fmt.Errorf("--fixture-capacity names %s twice", stream)
	}
	f[stream] = limit
	return nil
}

func withFixtureCapacities(stores []topology.Store, capacities fixtureCapacities) ([]topology.Store, error) {
	for stream, limit := range capacities {
		i := slices.IndexFunc(stores, func(store topology.Store) bool { return store.Name() == stream })
		switch {
		case i < 0:
			return nil, fmt.Errorf("--fixture-capacity names %s, which the table does not declare", stream)
		case stores[i].Stream == nil || !stores[i].Unresolved():
			return nil, fmt.Errorf("--fixture-capacity names %s, whose byte limit the table states", stream)
		}
		config := *stores[i].Stream
		config.MaxBytes = limit
		stores[i].Stream = &config
	}
	return stores, nil
}

type attempt struct {
	conn          *nats.Conn
	owner         *acquisitionState
	work          context.Context
	cancel        context.CancelCauseFunc
	callbacksDone chan struct{}
	slotOnce      sync.Once
	requestSlot   chan struct{}
	probed        chan error
	taken         bool
}

func admitted(ctx context.Context, c admissionClock, servers, seedFile string, readToken func(context.Context, bool) (string, error), wait time.Duration, end time.Time, stderr io.Writer, bounded bool) (*attempt, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	work, cancel := context.WithCancelCause(ctx)
	held := &attempt{work: work, cancel: cancel, probed: make(chan error, 1)}
	handler := func(options *nats.Options) error {
		done := make(chan struct{})
		held.callbacksDone = done
		// The probe's refusal is the first of its subject: a later one refuses a create of the row.
		probing := true
		options.AsyncErrorCB = func(_ *nats.Conn, _ *nats.Subscription, err error) {
			switch {
			case probing && probeRefusal(err):
				probing = false
				held.probed <- err
			case errors.Is(err, nats.ErrPermissionViolation):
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
	admit func(context.Context, bool) (*attempt, error)
	// take judges each connection before its first write, since each holds the grant of its own
	// moment.
	take        func(*attempt) error
	stores      []topology.Store
	options     reconcile.Options
	clock       waitClock
	bound       time.Duration
	end         time.Time
	stderr      io.Writer
	held        *attempt
	lastSubject string
	lastRefusal error
}

func (g *grantWait) applyOnce() ([]reconcile.Change, error) {
	if !g.held.taken {
		if err := g.take(g.held); err != nil {
			return nil, err
		}
		g.held.taken = true
	}
	return reconcile.Apply(g.held.work, g.held, g.stores, g.options)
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
	dialer := acquisitionDialer{state: ctx.Value(acquisitionStateKey{}).(*acquisitionState), dialer: net.Dialer{Timeout: connectTimeout}}
	options := []nats.Option{nats.Name("envoy-infra-topology"), nats.CustomInboxPrefix(natsgrant.TopologyInbox),
		// MaxReconnects(0) would still dial each of the other --servers.
		nats.Timeout(connectTimeout), nats.NoReconnect(), handler,
		nats.SetCustomDialer(&dialer), nats.SkipHostLookup()}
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

type acquisitionDialer struct {
	state  *acquisitionState
	dialer net.Dialer
}

func (d *acquisitionDialer) Dial(network, address string) (net.Conn, error) {
	conn, err := natsconn.WithHandshakeDeadline(d.dialer.DialContext, d.dialer.Timeout)(d.state.ctx, network, address)
	if err != nil {
		return nil, err
	}
	if err := d.state.ownSocket(conn); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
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
