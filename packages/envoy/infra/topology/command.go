// Package topology runs the commands that apply, check and list Envoy's declared JetStream
// topology.
package topology

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/redact"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
const usageText = `usage: envoy-infra topology apply --servers <urls> (--token-file <path> | --seed-file <path> | --google-audience <audience>) [--admit-wait <duration>] [--placement-wait <duration>]
       envoy-infra topology check --servers <urls> (--token-file <path> | --seed-file <path>) [--admit-wait <duration>]
       envoy-infra topology list --json
  apply makes missing stores and their declared consumers, but in fresh consumer-name mode no
    consumer Dispatch names afresh, and updates toward the declared settings without deleting
    anything or lowering a limit. While every failure of a run is a create, or an update that
    raises a stream's replicas, answered "no suitable peers for placement, peer offline" (error
    code 10005), as a hub answers after a member's route pool registers again until that
    member's next statistics reach the meta leader and while a member is down; a request answered
    "JetStream system temporarily unavailable" (error code 10008); or a read of a stream no member
    answers within 5 seconds, the last two as a hub leaves them while it elects a leader, apply
    runs again after each pause of 1 second, a chosen length, until a run is taken or fails
    another way, --placement-wait passes, or the command is stopped. It logs each such answer
    with the time. A create or an update answered 10008, which the hub may still have made, is
    listed once a later run is taken.
  check reads the declared stores and consumers without changing anything and compares every
    key of each configuration; each difference is printed on its own line, named by its JSON
    key. In fresh consumer-name mode a missing consumer Dispatch names afresh is reported as owed
    to Dispatch, not as a difference.
  list prints the declared table as one JSON object without connecting: the table's version, its
    inputs' digest, fileStore (the bytes each hub member's file store needs: the byte limits of the
    stores that have one, with a tenth more for Raft; an unbounded bucket adds nothing), and each
    store's name, kind, owner, byte and message limits, age, copies and durables.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
const usageText = `usage: envoy-infra topology apply --servers <urls> (--token-file <path> | --seed-file <path>) [--admit-wait <duration>]
       envoy-infra topology check --servers <urls> (--token-file <path> | --seed-file <path>) [--admit-wait <duration>]
  apply makes missing stores and, in fixed consumer-name mode, their declared consumers, and
    updates toward the declared settings without deleting anything or lowering a limit.
  check reads the declared stores and consumers without changing anything and compares every
    key of each configuration; each difference is printed on its own line, named by its JSON
    key. A missing fresh-mode consumer is reported as owed to Dispatch, not as a difference.
=======
const usageText = `usage: envoy-infra topology apply --servers <urls> (--token-file <path> | --seed-file <path> | --no-credential) [--admit-wait <duration>] [--session-max-age <duration>]
       envoy-infra topology check --servers <urls> (--token-file <path> | --seed-file <path> | --no-credential) [--admit-wait <duration>] [--session-max-age <duration>]
       envoy-infra topology list --json [--session-max-age <duration>]
  apply makes missing stores and, in fixed consumer-name mode, their declared consumers, and
    updates toward the declared settings without deleting anything, setting a byte limit below
    the bytes a store holds or lowering another limit. It sends nothing for a table whose
    streams' subjects overlap.
  check reads every raw configuration key without changing anything; each difference is printed
    on its own line by its JSON key. A missing fresh-mode durable of Dispatch's is reported as
    owed to Dispatch, not as a difference.
  list prints every declared store as JSON, with the table's version, the inputs' digest and the
    file store each hub member needs, in bytes. It connects to no server and reads no credential.
  apply and check take every store and declared consumer at one copy on a server in no cluster,
    which refuses more, and at the table's 3 on a server in a cluster, however many of its
    servers run; they log the count. Nothing else changes it, and the inputs' digest on every
    store names any count but 3.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
  --servers is the hub's NATS URLs, comma-separated.
  --token-file holds the topology service's token for the auth service. --seed-file instead
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
    holds a static topology user's nkey seed. apply also takes --google-audience for a Google
    service identity token from the metadata server. Choose exactly one credential.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
    holds a static topology user's nkey seed. Exactly one credential file is required.
=======
    holds a static topology user's nkey seed. --no-credential connects with none, for a hub with
    no authorization; a hub that requires one refuses it. Exactly one of the three is required.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
  --admit-wait defaults to 0. Authorization refusals are logged with the time and retried every
    10 seconds until this duration passes. Any other connection error ends the command at once.
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
  --placement-wait bounds apply's wait on those answers, from its first such answer; past it
    apply exits 1 with the last answer. It defaults to 0, no bound of its own, unlike
    --admit-wait's 0: a member that stays down, or a hub that stays without a leader, then holds
    apply until the command gets SIGINT or SIGTERM, as a Job's deadline sends it. apply alone takes
    it.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
=======
  --session-max-age is the session bucket's age, 2h0m0s when unset, and must be greater than 0.
    Every store records the digest of the inputs it was applied for, so check names each store
    applied for another age.
  --json selects list's one output, JSON; list requires it.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
  --help prints this help.
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
  ENVOY_CONSUMER_NAMES: unset or fixed makes every declared consumer; fresh leaves the creation of
    each consumer Dispatch names afresh to Dispatch. Any other value is a usage error.
  Exit codes: 0 applied or no differences; 1 a difference, refusal or failed request; 2 usage.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
  ENVOY_CONSUMER_NAMES: unset or fixed makes declared consumers; fresh leaves their creation to
    Dispatch. Any other value is a usage error.
  Exit codes: 0 applied or no differences; 1 a difference, refusal or failed request; 2 usage.
=======
  ENVOY_CONSUMER_NAMES: unset or fixed makes declared consumers; fresh leaves the creation of
    Dispatch's durable to Dispatch. Any other value is a usage error.
  Exit codes: 0 applied, no differences or listed; 1 a difference, refusal or failed request;
    2 usage.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
`

// admissionInterval is the fixed wait between authorization refusals, not a reconnect backoff.
const admissionInterval = 10 * time.Second

// admissionTimer starts each wait between refusals. A test plants a recorder in it to judge the
// spacing the loop chose, which the connect attempt after each wait does not change however long a
// loaded machine takes over it. It is a function, not a clock.Clock (internal/clock): the test
// records real waits against a real callout service and needs no fake, and Command has no struct to
// hold a clock.
var admissionTimer = time.NewTimer

// Command runs `envoy-infra topology` with args, the words after "topology", and returns its
// exit code. It reads the consumer-name mode once through the caller's environment lookup before
// connecting, so concurrent calls need not change the process environment. apply and check take
// the rows declared for the session age --session-max-age gives at the copies of the server they
// reach (reconcile.Rows), and log that count once connected.
func Command(ctx context.Context, args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	word := ""
	if len(args) > 0 {
		word = args[0]
	}
	switch word {
	case "-h", "-help", "--help":
		fmt.Fprint(stderr, usageText)
		return 0
	case "list":
		return list(args[1:], stdout, stderr)
	case "apply", "check":
	default:
		// A seed pasted as a word must never be repeated in a usage error.
		fmt.Fprintln(stderr, "envoy-infra topology: the subcommand is apply, check or list")
		fmt.Fprint(stderr, usageText)
		return 2
	}
	program := "envoy-infra topology " + word
	flags := flag.NewFlagSet(program, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	servers := flags.String("servers", "", "the hub's NATS URLs, comma-separated")
	tokenFile := flags.String("token-file", "", "the topology service's token file")
	seedFile := flags.String("seed-file", "", "the static topology user's nkey seed file")
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	var googleAudience string
	if word == "apply" {
		flags.StringVar(&googleAudience, "google-audience", "", "the topology service's Google identity token audience")
	}
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
=======
	noCredential := flags.Bool("no-credential", false, "connect with no credential")
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	admitWait := flags.Duration("admit-wait", 0, "the bound on waiting for authorization")
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	placementWait := flags.Duration("placement-wait", 0, "the bound on applying again on a peer offline or a hub with no leader")
	usage := func(problem string) int {
		fmt.Fprintf(stderr, "%s: %s\n", program, problem)
		fmt.Fprint(stderr, usageText)
		return 2
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	usage := func(problem string) int {
		fmt.Fprintf(stderr, "%s: %s\n", program, problem)
		fmt.Fprint(stderr, usageText)
		return 2
=======
	sessionMaxAge := flags.Duration("session-max-age", topology.DefaultInputs().SessionMaxAge, "the session bucket's age")
	if code, done := parse(flags, program, args[1:], stderr); done {
		return code
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	}
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stderr, usageText)
			return 0
		}
		// flag's own error quotes rejected words and values, which may hold a credential.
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
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stderr, usageText)
			return 0
		}
		// flag's own error quotes rejected words and values, which may hold a credential.
		return usage("a flag it does not take, or a value it cannot parse")
	}
	if flags.NArg() > 0 {
		return usage("it takes no words after its flags")
	}
	if (*tokenFile == "") == (*seedFile == "") {
		return usage("exactly one of --token-file and --seed-file is required, not both or neither")
=======
	if countSet(*tokenFile != "", *seedFile != "", *noCredential) != 1 {
		return usage(stderr, program, "exactly one of --token-file, --seed-file and --no-credential is required, not two or none")
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	}
	if *servers == "" {
		return usage(stderr, program, "--servers is required")
	}
	if *admitWait < 0 {
		return usage(stderr, program, "--admit-wait must be 0 or greater")
	}
	if *sessionMaxAge <= 0 {
		return usage(stderr, program, "--session-max-age must be greater than 0")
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
	value := getenv(core.EnvConsumerNames)
	if err := core.CheckConsumerNames(core.EnvConsumerNames, value); err != nil {
		return usage(stderr, program, err.Error())
	}
	names := reconcile.FixedNames
	if value == reconcile.FreshNames.String() {
		names = reconcile.FreshNames
	}
	inputs := topology.Inputs{SessionMaxAge: *sessionMaxAge}

	// A publish denied by the grant gets an asynchronous permissions error, not a JetStream
	// reply. End that request with its refusal rather than leaving it waiting for a reply.
	work, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	handler := nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
		if errors.Is(err, nats.ErrPermissionViolation) {
			cancel(err)
		}
	})
	reader := natscred.ServiceFile(*tokenFile, "--token-file")
	if googleAudience != "" {
		reader = natscred.ServiceGoogle(googleAudience, "--google-audience")
	}
	conn, err := awaitAdmission(work, *servers, *seedFile, reader, *admitWait, stderr, handler)
	if err != nil {
		fmt.Fprintf(stderr, "%s: connect: %v\n", program, err)
		return 1
	}
	defer conn.Close()
	rows, copies := reconcile.Rows(conn, inputs)
	fmt.Fprintln(stderr, copiesLine(program, copies, conn.ConnectedClusterName() != ""))
	if word == "apply" {
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
		changes, err := applyWhileMomentary(work, clock.Real(), stderr, *placementWait, func(ctx context.Context) ([]reconcile.Change, error) {
			return reconcile.Apply(ctx, conn, topology.Declared(), names)
		})
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
		changes, err := reconcile.Apply(work, conn, topology.Declared(), names)
=======
		changes, err := reconcile.Apply(work, conn, rows, names)
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
		for _, change := range changes {
			fmt.Fprintln(stdout, change.String())
		}
		if err != nil {
			printErrors(stderr, program, requestError(work, err))
			return 1
		}
		return 0
	}
	differences, owed, err := reconcile.Check(work, conn, rows, names)
	for _, difference := range differences {
		fmt.Fprintln(stdout, difference.String())
	}
	for _, consumer := range owed {
		fmt.Fprintln(stdout, consumer.String())
	}
	if err != nil {
		printErrors(stderr, program, requestError(work, err))
		return 1
	}
	if len(differences) > 0 {
		return 1
	}
	return 0
}

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// connect reads the chosen credential on each attempt. File errors name the flag and system
// reason, never the path: a pasted token or seed may have been given where the path belongs.
func connect(servers, seedFile string, reader natscred.TokenReader, handler nats.Option) (*nats.Conn, error) {
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// connect reads the chosen credential on each attempt. File errors name the flag and system
// reason, never the path: a pasted token or seed may have been given where the path belongs.
func connect(servers, tokenFile, seedFile string, handler nats.Option) (*nats.Conn, error) {
=======
// parse parses args into flags, and reports, with done, a help request (code 0) or a usage error
// (code 2) it printed. flag's own error quotes rejected words and values, which may hold a
// credential, so the error printed names neither.
func parse(flags *flag.FlagSet, program string, args []string, stderr io.Writer) (code int, done bool) {
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stderr, usageText)
			return 0, true
		}
		return usage(stderr, program, "a flag it does not take, or a value it cannot parse"), true
	}
	if flags.NArg() > 0 {
		return usage(stderr, program, "it takes no words after its flags"), true
	}
	return 0, false
}

// usage prints problem and the usage text, and is the exit code of a usage error.
func usage(stderr io.Writer, program, problem string) int {
	fmt.Fprintf(stderr, "%s: %s\n", program, problem)
	fmt.Fprint(stderr, usageText)
	return 2
}

// countSet is how many of set hold.
func countSet(set ...bool) int {
	n := 0
	for _, s := range set {
		if s {
			n++
		}
	}
	return n
}

// copiesLine is the line apply and check log once connected, before their first request: the
// copies of every store and declared consumer they apply or compare (reconcile.Rows), and whether
// the server they reached, which decides that count, is in a cluster.
func copiesLine(program string, copies int, clustered bool) string {
	if !clustered {
		return fmt.Sprintf("%s: %d copy of every store (the server is in no cluster)", program, copies)
	}
	return fmt.Sprintf("%s: %d copies of every store (the server is in a cluster)", program, copies)
}

// listing is what list prints: the table's version, the session age and digest of the inputs its
// rows are declared for, the file store each hub member needs for them (reconcile.FileStore), in
// bytes, and every row.
type listing struct {
	Version       string        `json:"version"`
	SessionMaxAge string        `json:"sessionMaxAge"`
	InputsDigest  string        `json:"inputsDigest"`
	FileStore     int64         `json:"fileStore"`
	Stores        []listedStore `json:"stores"`
}

// listedStore is one row as list prints it: its stream's name (topology.Store.Name); its kind,
// stream, bucket or objectStore; its owner; its rendered byte limit, message limit, age and copies
// (topology.Store.Config), a limit of -1 or 0 being none and an age of 0s none; whether the backup
// takes it; and its declared durables.
type listedStore struct {
	Name      string   `json:"name"`
	Kind      string   `json:"kind"`
	Owner     string   `json:"owner"`
	MaxBytes  int64    `json:"maxBytes"`
	MaxMsgs   int64    `json:"maxMsgs"`
	MaxAge    string   `json:"maxAge"`
	Replicas  int      `json:"replicas"`
	BackedUp  bool     `json:"backedUp"`
	Consumers []string `json:"consumers"`
}

// list runs `envoy-infra topology list` with args, the words after "list": it prints the rows
// declared for --session-max-age as JSON (listing) and connects to nothing.
func list(args []string, stdout, stderr io.Writer) int {
	const program = "envoy-infra topology list"
	flags := flag.NewFlagSet(program, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	asJSON := flags.Bool("json", false, "print the table as JSON")
	sessionMaxAge := flags.Duration("session-max-age", topology.DefaultInputs().SessionMaxAge, "the session bucket's age")
	if code, done := parse(flags, program, args, stderr); done {
		return code
	}
	if !*asJSON {
		return usage(stderr, program, "--json is required: list prints JSON alone")
	}
	if *sessionMaxAge <= 0 {
		return usage(stderr, program, "--session-max-age must be greater than 0")
	}
	inputs := topology.Inputs{SessionMaxAge: *sessionMaxAge}
	rows := topology.DeclaredFor(inputs)
	out := listing{
		Version:       topology.Version,
		SessionMaxAge: inputs.SessionMaxAge.String(),
		InputsDigest:  topology.InputsDigest(inputs),
		FileStore:     reconcile.FileStore(rows),
		Stores:        make([]listedStore, 0, len(rows)),
	}
	for _, row := range rows {
		config := row.Config()
		kind := "stream"
		switch {
		case row.Bucket != nil:
			kind = "bucket"
		case row.ObjectStore != nil:
			kind = "objectStore"
		}
		consumers := make([]string, 0, len(row.Consumers))
		for _, consumer := range row.Consumers {
			consumers = append(consumers, consumer.Config.Durable)
		}
		out.Stores = append(out.Stores, listedStore{
			Name: row.Name(), Kind: kind, Owner: row.Owner,
			MaxBytes: config.MaxBytes, MaxMsgs: config.MaxMsgs, MaxAge: config.MaxAge.String(),
			Replicas: config.Replicas, BackedUp: row.BackedUp, Consumers: consumers,
		})
	}
	data, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", program, err)
		return 1
	}
	if _, err := stdout.Write(append(data, '\n')); err != nil {
		fmt.Fprintf(stderr, "%s: write: %v\n", program, err)
		return 1
	}
	return 0
}

// connect reads the chosen credential on each attempt, and presents none where neither file is
// named (--no-credential). File errors name the flag and system reason, never the path: a pasted
// token or seed may have been given where the path belongs.
func connect(servers, tokenFile, seedFile string, handler nats.Option) (*nats.Conn, error) {
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	options := []nats.Option{nats.Name("envoy-infra-topology"), nats.CustomInboxPrefix(natsgrant.TopologyInbox),
		nats.Timeout(10 * time.Second), nats.MaxReconnects(0), handler}
	switch {
	case seedFile != "":
		credential, err := nats.NkeyOptionFromSeed(seedFile)
		if err != nil {
			if errors.As(err, new(*fs.PathError)) {
				err = redact.File(err)
			}
			return nil, fmt.Errorf("--seed-file names a seed file that could not be read: %w", err)
		}
		options = append(options, credential)
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	} else {
		token, err := reader.Read()
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	} else {
		token, err := natscred.ServiceFile(tokenFile, "--token-file").Read()
=======
	case tokenFile != "":
		token, err := natscred.ServiceFile(tokenFile, "--token-file").Read()
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
		if err != nil {
			return nil, err
		}
		options = append(options, nats.UserInfo(natscred.ServiceUser, token))
	}
	return nats.Connect(servers, options...)
}

// awaitAdmission retries only the server's authorization refusals, every ten seconds, until
// wait passes. A cancelled context interrupts the wait without another connection attempt.
func awaitAdmission(ctx context.Context, servers, seedFile string, reader natscred.TokenReader, wait time.Duration, stderr io.Writer, handler nats.Option) (*nats.Conn, error) {
	end := time.Now().Add(wait)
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
		fmt.Fprintf(stderr, "%s refused: %v\n", time.Now().Format(time.RFC3339Nano), err)
		if wait == 0 {
			return nil, err
		}
		remaining := time.Until(end)
		if remaining <= 0 {
			return nil, ended(err)
		}
		timer := admissionTimer(min(admissionInterval, remaining))
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
		if !time.Now().Before(end) {
			return nil, ended(err)
		}
	}
}

// momentaryPause is the pause between two applies while a run's only error is
// reconcile.IsMomentary. Its length is a choice: it only spaces the runs. The meta leader takes a
// member back at that member's next STATSZ, which the topology user can neither read nor cause: its
// grant names no $SYS subject, and no account but the system account imports nats-server's STATSZ
// ping (addSystemAccountExports and the imports of registerSystemImports,
// server/events.go:1702-1748 and :2512-2519 of v2.15.4). Nor can it read the hub's election. So a
// request's own answer is the one fact of either that it can read, and applying again is the wait.
const momentaryPause = time.Second

// waitClock is the part of clock.Clock that applyWhileMomentary reads.
type waitClock interface {
	Now() time.Time
	Sleep(ctx context.Context, d time.Duration) error
}

// applyWhileMomentary runs apply, and while a run ends on reconcile.IsMomentary it logs the answer
// with the time on stderr and runs apply again after momentaryPause on c, until a run ends
// otherwise or ctx ends. A positive bound also ends it once bound has passed on c since the first
// such end, a last pause ending where the bound does; 0 sets no bound, since a span of its own
// would let a loaded machine, which delays a member's STATSZ, decide the result. It returns the
// changes of every run, each once, in the order they were first made or tried, and the last run's
// error, its refusals among them. A write the hub answered "temporarily unavailable"
// (reconcile.UnansweredWrite) may have been made, so its changes count where a later run is taken,
// which leaves each store as declared, and where the wait ends on an error only those a later run
// made. A ctx that ends during a pause, or as it ends, adds ctx's error to that one; a ctx that
// ends during a later run, which then fails, adds the last such answer to that run's error, so an
// answer that lasts until the caller's signal is named either way.
//
// Running reconcile.Apply whole again is safe: it reads each declared store before it writes it,
// so a store one run made the next compares as one the hub held, and sends it nothing where it
// matches. A store that a lagging member still answers as missing it creates again, which
// nats-server answers as made where the configuration is equal (jsClusteredStreamRequest,
// server/jetstream_cluster.go:11589-11604), so a change two runs report is listed once.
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
		fmt.Fprintf(stderr, "%s %v; applying again until %s\n", now.Format(time.RFC3339Nano), err, until)
		ended := c.Sleep(ctx, pause)
		if ended == nil {
			// Sleep can report its timer when ctx ended at the same moment.
			ended = ctx.Err()
		}
		if ended != nil {
			return finish(errors.Join(err, ended))
		}
	}
}

// authorizationRefusal is the same set of credential refusals the bus's connection loop uses.
// No dial, protocol or file-read error belongs to this set.
func authorizationRefusal(err error) bool {
	return errors.Is(err, nats.ErrAuthorization) || errors.Is(err, nats.ErrAuthExpired) ||
		errors.Is(err, nats.ErrAuthRevoked) || errors.Is(err, nats.ErrAccountAuthExpired)
}

// requestError preserves the request's error and any asynchronous permission refusal that
// cancelled it, so a refused publish is not reported merely as context cancellation.
func requestError(ctx context.Context, err error) error {
	if errors.Is(err, context.Canceled) && !errors.Is(context.Cause(ctx), context.Canceled) {
		return errors.Join(err, context.Cause(ctx))
	}
	return err
}

// printErrors prints every joined error on its own line, including each Refusal Apply returns.
func printErrors(w io.Writer, program string, err error) {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, child := range joined.Unwrap() {
			printErrors(w, program, child)
		}
		return
	}
	fmt.Fprintf(w, "%s: %v\n", program, err)
}
