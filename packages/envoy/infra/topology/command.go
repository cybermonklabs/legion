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
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/redact"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

const usageText = `usage: envoy-infra topology apply --servers <urls> (--token-file <path> | --seed-file <path> | --no-credential) [--admit-wait <duration>] [--session-max-age <duration>]
       envoy-infra topology check --servers <urls> (--token-file <path> | --seed-file <path> | --no-credential) [--admit-wait <duration>] [--session-max-age <duration>]
       envoy-infra topology list --json [--session-max-age <duration>]
  apply makes missing stores and, in fixed consumer-name mode, their declared consumers, and
    updates toward the declared settings without deleting anything, setting a byte limit below
    the bytes a store holds or lowering another limit. It sends nothing for a table whose
    streams' subjects overlap.
  check reads the declared stores and consumers without changing anything; each difference is
    printed on its own line. A missing fresh-mode durable of Dispatch's is reported as owed to
    Dispatch, not as a difference.
  list prints every declared store as JSON, with the table's version, the inputs' digest and the
    file store each hub member needs, in bytes. It connects to no server and reads no credential.
  apply and check take every store and declared consumer at one copy on a server in no cluster,
    which refuses more, and at the table's 3 on a server in a cluster, however many of its
    servers run; they log the count. Nothing else changes it, and the inputs' digest on every
    store names any count but 3.
  --servers is the hub's NATS URLs, comma-separated.
  --token-file holds the topology service's token for the auth service. --seed-file instead
    holds a static topology user's nkey seed. --no-credential connects with none, for a hub with
    no authorization; a hub that requires one refuses it. Exactly one of the three is required.
  --admit-wait defaults to 0. Authorization refusals are logged with the time and retried every
    10 seconds until this duration passes. Any other connection error ends the command at once.
  --session-max-age is the session bucket's age, 2h0m0s when unset, and must be greater than 0.
    Every store records the digest of the inputs it was applied for, so check names each store
    applied for another age.
  --json selects list's one output, JSON; list requires it.
  --help prints this help.
  ENVOY_CONSUMER_NAMES: unset or fixed makes declared consumers; fresh leaves the creation of
    Dispatch's durable to Dispatch. Any other value is a usage error.
  Exit codes: 0 applied, no differences or listed; 1 a difference, refusal or failed request;
    2 usage.
`

// admissionInterval is the fixed wait between authorization refusals, not a reconnect backoff.
const admissionInterval = 10 * time.Second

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
	noCredential := flags.Bool("no-credential", false, "connect with no credential")
	admitWait := flags.Duration("admit-wait", 0, "the bound on waiting for authorization")
	sessionMaxAge := flags.Duration("session-max-age", topology.DefaultInputs().SessionMaxAge, "the session bucket's age")
	if code, done := parse(flags, program, args[1:], stderr); done {
		return code
	}
	if countSet(*tokenFile != "", *seedFile != "", *noCredential) != 1 {
		return usage(stderr, program, "exactly one of --token-file, --seed-file and --no-credential is required, not two or none")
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
	conn, err := awaitAdmission(work, *servers, *tokenFile, *seedFile, *admitWait, stderr, handler)
	if err != nil {
		fmt.Fprintf(stderr, "%s: connect: %v\n", program, err)
		return 1
	}
	defer conn.Close()
	rows, copies := reconcile.Rows(conn, inputs)
	fmt.Fprintln(stderr, copiesLine(program, copies, conn.ConnectedClusterName() != ""))
	js, err := conn.JetStream()
	if err != nil {
		printErrors(stderr, program, err)
		return 1
	}
	if word == "apply" {
		updater, err := jetstream.New(conn)
		if err != nil {
			printErrors(stderr, program, err)
			return 1
		}
		changes, err := reconcile.Apply(work, js, updater, rows, names)
		for _, change := range changes {
			fmt.Fprintln(stdout, change.String())
		}
		if err != nil {
			printErrors(stderr, program, requestError(work, err))
			return 1
		}
		return 0
	}
	differences, owed, err := reconcile.Check(work, js, rows, names)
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
	case tokenFile != "":
		token, err := natscred.ServiceFile(tokenFile, "--token-file").Read()
		if err != nil {
			return nil, err
		}
		options = append(options, nats.UserInfo(natscred.ServiceUser, token))
	}
	return nats.Connect(servers, options...)
}

// awaitAdmission retries only the server's authorization refusals, every ten seconds, until
// wait passes. A cancelled context interrupts the wait without another connection attempt.
func awaitAdmission(ctx context.Context, servers, tokenFile, seedFile string, wait time.Duration, stderr io.Writer, handler nats.Option) (*nats.Conn, error) {
	end := time.Now().Add(wait)
	ended := func(err error) error {
		return fmt.Errorf("admission wait of %s ended; last refusal: %w", wait, err)
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		conn, err := connect(servers, tokenFile, seedFile, handler)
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
		timer := time.NewTimer(min(admissionInterval, remaining))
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
