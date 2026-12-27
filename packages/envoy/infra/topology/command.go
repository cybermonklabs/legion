package topology

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"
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

const usageText = `usage: envoy-infra topology apply --servers <urls> (--token-file <path> | --seed-file <path> | --google-audience <audience>) [--admit-wait <duration>] [--placement-wait <duration>] [--fixture-capacity <stream>=<bytes>]... [--fixture-msg-size <stream>=<bytes>]...
       envoy-infra topology check --servers <urls> (--token-file <path> | --seed-file <path>) [--admit-wait <duration>]
       envoy-infra topology deny-check --servers <urls> (--token-file <path> | --seed-file <path> | --google-audience <audience>) [--admit-wait <duration>] [--fixture-capacity <stream>=<bytes>]... [--fixture-msg-size <stream>=<bytes>]...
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
    each such answer with the time. A create or an update answered 10008, which the hub may still
    have made, is listed once a later run is taken.
  check reads the declared stores and consumers without changing anything and compares every
    key of each configuration; each difference is printed on its own line, named by its JSON
    key.
  deny-check reads the declared stores without changing anything, as apply under the same pod
    input finds them, and judges by the deny read each protected family a capture the run would
    add covers, on a stream it would make or one whose subjects it would set: one line for each
    family, passed or not judged on stdout and refused on stderr. A run that adds no such capture,
    one whose pod input makes apply exit without acting included, passes.
  None of them reads, reports or changes a stream the table does not declare. Each store apply
    makes or updates carries the table's version and the digest of its inputs in its metadata.
    The one input is the session bucket's age, which each reads from ENVOY_SESSION_MAX_AGE, a
    positive Go duration, or the table's own 2h0m0s where it is unset or blank.
  apply, check and deny-check cap each store's and consumer's replicas at one when the server's
    INFO names no cluster; clustered hubs keep the declared counts, also while a member is down.
    apply still never lowers a count the hub holds.
  A store whose byte limit or max_msg_size waits for inputs its owners owe is unresolved: apply
    makes none of it and prints a line that names it and what it waits for, check prints a missing
    one, the owed max_msg_size of one the hub holds, whose value apply keeps, and a setting only
    the held streams update makes, as owed, and neither exits 1 for it alone. apply prints a line
    for each such owed setting too, and for a keyed lane a stream lacks.
  A bucket a listener copies is never made: apply updates one the hub holds, names a missing one
    with its repair, applies every other store and exits 1.
  apply and deny-check read their pod input from the environment, and a malformed value exits 2:
    ENVOY_TOPOLOGY_HOLD unset or reserved holds the reserved rows, ENVOY_NOTIFICATIONS' and
      ENVOY_MAILBOXES'. For a reserved stream the hub holds, apply prints a held line, sends no
      create or update of the stream or its consumers, makes each declared consumer it lacks, and
      refuses every other difference. A reserved stream the hub lacks it makes only on a stack that
      has not cut, which the pre-cut grant the run expects shows, and only once the deny read
      passes it: its first creation, one create of the complete row but its keyed lanes, which
      the hub refuses where the stream exists, a read back compared with the row, then its
      declared consumers. After the cut it refuses the missing stream. Under the hold a refusal,
      an update the hub has no file-store room for included, exits 0. off holds nothing, makes no
      missing reserved stream and refuses it, and a refusal exits 1.
    The deny read judges each protected family, a capture production does not hold such as
      notifications.envoy.mailbox.> or notifications.envoy.control.>, before apply creates a stream
      or widens its subjects to capture it. A family passes only where a row of the release's family table
      covers it, the auth service denies that row's capture, and no builder of the release and no
      static user of the hub that the row does not name a writer can publish on the family; and
      the layout gate passes. It reads:
      ENVOY_TOPOLOGY_DENIED_FAMILIES, the families the auth service denies, sorted and
        comma-separated, empty for none, wait while the render cannot read them yet, or own-release
        only with ENVOY_TOPOLOGY_SETUP=compose or aws and a live unclustered connection;
      ENVOY_TOPOLOGY_AUTH_CONF, <namespace>/<name> of the ConfigMap whose key auth.conf holds the
        hub's static users, read through the pod's Kubernetes API access;
      ENVOY_TOPOLOGY_AUTH_CONF_FILE, the final hub render's path, required for own-release in place
        of ENVOY_TOPOLOGY_AUTH_CONF. The canonical release families and builders supply its deny list;
      ENVOY_TOPOLOGY_ACCOUNTS_BLOCK, none where the render holds no accounts block, or the 64
        lowercase hex digits of the applied block, which the key layout of the ConfigMap
        envoy-deny-proofs in ENVOY_TOPOLOGY_REPORT's namespace must name. Own-release ignores it
        and compares the final render's accounts, users, exports, imports and mappings against
        the release's declared layout for the setup.
      Under wait apply makes nothing of that stream, prints it owed and exits 0, and deny-check
      prints the family not judged and exits 0. Any other refusal, an empty family table, an unset
      input and a failed read among them, makes nothing of the stream, prints it owed, and exits 1.
    Before apply adds a protected capture, by creation or widening, old grants must have expired.
      Each run uses its own start plus the canonical user-grant lifetime and clock-skew bound,
        on every setup and first install included, with no override. Elapsed admission time counts.
      apply closes before the remaining wait, then signs in again and rereads the live hub,
        deny/config/captures and grant probe.
      No new protected capture means no wait; deny-check never waits for old grants.
    ENVOY_COPIED_BUCKET_REPAIR, create or restore, names the repair of a missing copied bucket:
      plain envoy-infra buckets create, or the held buckets restore. Unset names the runbook's.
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
    the stores that have one, with a tenth more for Raft; a store without a byte limit adds
    nothing), and each store's name, kind, owner, byte and message limits, age, copies and
    durables, and an owed max_msg_size with its floor and the issues that owe it.
  --servers is the hub's NATS URLs, comma-separated.
  --token-file holds the topology service's token for the auth service. --seed-file instead
    holds a static topology user's nkey seed. apply and deny-check also take --google-audience
    for a Google service identity token from the metadata server. Choose exactly one credential.
  --admit-wait defaults to 0. Authorization refusals are logged with the time and retried every
    10 seconds until this duration passes. Any other connection error ends the command at once.
  --placement-wait bounds apply's wait on those answers, from its first such answer; past it
    apply exits 1 with the last answer. It defaults to 0, no bound of its own, unlike
    --admit-wait's 0: a member that stays down, or a hub that stays without a leader, then holds
    apply until the command gets SIGINT or SIGTERM, as a Job's deadline sends it. apply alone takes
    it.
  --help prints this help.
  --fixture-capacity gives a stream whose byte limit is owed a byte limit, and --fixture-msg-size a
    stream whose max_msg_size is owed a max_msg_size, for a fixture hub, never for production;
    apply and deny-check take them, each once for each such stream, and refuse each for a stream
    the table does not declare or whose byte limit, or max_msg_size, it states.
  Exit codes: 0 applied, or no difference but owed ones, or under the hold refusals alone, or no
    family deny-check refuses; 1 a difference, a refusal outside the hold, a missing copied
    bucket, a deny read's refusal, a failed request or record write, or a run that exits without
    acting; 2 usage or a malformed pod input.
`

const admissionInterval = 10 * time.Second

// Command runs `envoy-infra topology` with args, the words after "topology", and returns its
// exit code.
func Command(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return run(ctx, args, stdout, stderr, surroundings{clock: clock.Real(), configMap: inClusterConfigMap, families: releasedFamilies()})
}

type surroundings struct {
	clock     waitClock
	configMap func(configMapName) configMaps
	families  familyTable
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer, around surroundings) int {
	c := around.clock
	started := c.Now()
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
	capacities := &fixtureValues{flag: "--fixture-capacity", bits: 64, values: map[string]int64{}}
	msgSizes := &fixtureValues{flag: "--fixture-msg-size", bits: 32, values: map[string]int64{}}
	if word != "check" {
		flags.Var(capacities, "fixture-capacity", "a byte limit for a stream whose byte limit is owed, on a fixture hub, <stream>=<bytes>")
		flags.Var(msgSizes, "fixture-msg-size", "a max_msg_size for a stream whose max_msg_size is owed, on a fixture hub, <stream>=<bytes>")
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
	if _, err := withFixtures(topology.DeclaredFor(topology.Inputs{SessionMaxAge: sessionMaxAge}), capacities.values, msgSizes.values); err != nil {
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

	work, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	probed := make(chan error, 1)
	handler := nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
		if probeRefusal(err) {
			select {
			case probed <- err:
			default:
			}
			return
		}
		if errors.Is(err, nats.ErrPermissionViolation) {
			cancel(err)
		}
	})
	reader := natscred.ServiceFile(*tokenFile, "--token-file")
	if googleAudience != "" {
		reader = natscred.ServiceGoogle(googleAudience, "--google-audience")
	}
	dial := func(ctx context.Context) (*nats.Conn, podInput, []topology.Store, error) {
		conn, err := awaitAdmission(ctx, c, *servers, *seedFile, reader, *admitWait, stderr, handler)
		if err != nil {
			return nil, podInput{}, nil, err
		}
		live, err := livePodInput(ctx, conn, pod, around.families, around.configMap, program, stdout)
		if err != nil {
			conn.Close()
			return nil, podInput{}, nil, err
		}
		freshStores, err := withFixtures(topology.DeclaredFor(topology.Inputs{SessionMaxAge: sessionMaxAge}), capacities.values, msgSizes.values)
		if err != nil {
			conn.Close()
			return nil, podInput{}, nil, err
		}
		if conn.ConnectedClusterName() == "" {
			reconcile.CapReplicas(freshStores, 1)
		}
		return conn, live, freshStores, nil
	}
	conn, live, stores, err := dial(work)
	if err != nil {
		stderrf(stderr, "%s: connect: %v\n", program, err)
		return 1
	}
	defer conn.Close()
	switch word {
	case "apply":
		applying := applyRun{program: program, stdout: stdout, stderr: stderr, clock: c, placementWait: *placementWait,
			stores: stores, pod: live, configMap: around.configMap, families: around.families, retirement: grantRetirement{commandStarted: started}, redial: dial}
		return applying.run(work, conn, probed)
	case "deny-check":
		return denyCheckRun{program: program, stdout: stdout, stderr: stderr, stores: stores, pod: live,
			configMap: around.configMap, families: around.families}.run(work, conn)
	}
	differences, err := reconcile.Check(work, conn, stores)
	var printErr error
	for _, difference := range differences {
		if _, printErr = fmt.Fprintln(stdout, difference.String()); printErr != nil {
			break
		}
	}
	printOutputError(stderr, program, "the differences it found", printErr)
	if err != nil {
		printErrors(stderr, program, requestError(work, err))
		return 1
	}
	if slices.ContainsFunc(differences, func(d reconcile.Difference) bool { return d.Owed == "" }) {
		return 1
	}
	return 0
}

type fixtureValues struct {
	flag   string
	bits   int
	values map[string]int64
}

func (f *fixtureValues) String() string { return fmt.Sprint(f.values) }

func (f *fixtureValues) Set(value string) error {
	stream, raw, ok := strings.Cut(value, "=")
	limit, err := strconv.ParseInt(raw, 10, f.bits)
	if !ok || stream == "" || err != nil || limit <= 0 {
		return fmt.Errorf("%s %q is no <stream>=<bytes> with a positive byte count", f.flag, value)
	}
	if _, held := f.values[stream]; held {
		return fmt.Errorf("%s names %s twice", f.flag, stream)
	}
	f.values[stream] = limit
	return nil
}

func withFixtures(stores []topology.Store, capacities, msgSizes map[string]int64) ([]topology.Store, error) {
	row := func(stream string) int {
		return slices.IndexFunc(stores, func(store topology.Store) bool { return store.Name() == stream })
	}
	for stream, limit := range capacities {
		i := row(stream)
		switch {
		case i < 0:
			return nil, fmt.Errorf("--fixture-capacity names %s, which the table does not declare", stream)
		case stores[i].Stream == nil || stores[i].Config().MaxBytes > 0:
			return nil, fmt.Errorf("--fixture-capacity names %s, whose byte limit the table states", stream)
		}
		config := *stores[i].Stream
		config.MaxBytes = limit
		stores[i].Stream = &config
	}
	for stream, size := range msgSizes {
		i := row(stream)
		switch {
		case i < 0:
			return nil, fmt.Errorf("--fixture-msg-size names %s, which the table does not declare", stream)
		case stores[i].MaxMsgSizeOwed == nil:
			return nil, fmt.Errorf("--fixture-msg-size names %s, whose max_msg_size the table states", stream)
		}
		config := *stores[i].Stream
		config.MaxMsgSize = int32(size)
		stores[i].Stream, stores[i].MaxMsgSizeOwed = &config, nil
	}
	return stores, nil
}

func connect(servers, seedFile string, reader natscred.TokenReader, handler nats.Option) (*nats.Conn, error) {
	options := []nats.Option{nats.Name("envoy-infra-topology"), nats.CustomInboxPrefix(natsgrant.TopologyInbox),
		nats.Timeout(10 * time.Second), nats.MaxReconnects(0), handler}
	if seedFile != "" {
		credential, err := nats.NkeyOptionFromSeed(seedFile)
		if err != nil {
			if errors.As(err, new(*fs.PathError)) {
				err = redact.File(err)
			}
			return nil, fmt.Errorf("--seed-file names a seed file that could not be read: %w", err)
		}
		options = append(options, credential)
	} else {
		token, err := reader.Read()
		if err != nil {
			return nil, err
		}
		options = append(options, nats.UserInfo(natscred.ServiceUser, token))
	}
	return nats.Connect(servers, options...)
}

func awaitAdmission(ctx context.Context, c waitClock, servers, seedFile string, reader natscred.TokenReader, wait time.Duration, stderr io.Writer, handler nats.Option) (*nats.Conn, error) {
	end := c.Now().Add(wait)
	ended := func(err error) error {
		return fmt.Errorf("admission wait of %s ended; last refusal: %w", wait, err)
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		conn, err := connect(servers, seedFile, reader, handler)
		if err == nil {
			return conn, nil
		}
		if !authorizationRefusal(err) {
			return nil, err
		}
		stderrf(stderr, "%s refused: %v\n", c.Now().Format(time.RFC3339Nano), err)
		if wait == 0 {
			return nil, err
		}
		remaining := end.Sub(c.Now())
		if remaining <= 0 {
			return nil, ended(err)
		}
		if err := c.Sleep(ctx, min(admissionInterval, remaining)); err != nil {
			return nil, err
		}
		if !c.Now().Before(end) {
			return nil, ended(err)
		}
	}
}

const momentaryPause = time.Second

type waitClock interface {
	Now() time.Time
	Sleep(ctx context.Context, d time.Duration) error
}

func applyWhileMomentary(ctx context.Context, c waitClock, stderr io.Writer, bound time.Duration, apply func(context.Context) ([]reconcile.Change, error)) ([]reconcile.Change, error) {
	var changes, tentative []reconcile.Change
	finish := func(err error) ([]reconcile.Change, error) {
		if err == nil {
			return changes, nil
		}
		return slices.DeleteFunc(changes, func(change reconcile.Change) bool { return slices.Contains(tentative, change) }), err
	}
	var end time.Time
	var momentary error
	for {
		made, err := apply(ctx)
		for _, change := range made {
			tentative = slices.DeleteFunc(tentative, func(held reconcile.Change) bool { return held == change })
			if !slices.Contains(changes, change) {
				changes = append(changes, change)
			}
		}
		var unanswered *reconcile.UnansweredWrite
		if errors.As(err, &unanswered) {
			for _, change := range unanswered.Changes {
				if !slices.Contains(changes, change) {
					changes = append(changes, change)
					tentative = append(tentative, change)
				}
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
	if errors.Is(err, context.Canceled) && !errors.Is(context.Cause(ctx), context.Canceled) {
		return errors.Join(err, context.Cause(ctx))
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
