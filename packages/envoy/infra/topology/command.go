// Package topology runs the commands that apply and check Envoy's declared JetStream topology.
package topology

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/redact"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

const usageText = `usage: envoy-infra topology apply --servers <urls> (--token-file <path> | --seed-file <path>) [--admit-wait <duration>]
       envoy-infra topology check --servers <urls> (--token-file <path> | --seed-file <path>) [--admit-wait <duration>]
       envoy-infra topology list --json
  apply makes missing stores and their declared consumers, but in fresh consumer-name mode no
    consumer Dispatch names afresh, and updates toward the declared settings without deleting
    anything or lowering a limit. While a run's only failure is a create, or an update that
    raises a stream's replicas, answered "no suitable peers for placement, peer offline" (error
    code 10005), as a hub answers for a moment after a member's route pool registers again, apply
    runs again after each pause of 1 second, a chosen length, for up to 11 seconds: one STATSZ
    interval of nats-server and one pause, a bound that holds for any pause longer than one run.
    It logs each such answer with the time.
  check reads the declared stores and consumers without changing anything and compares every
    key of each configuration; each difference is printed on its own line, named by its JSON
    key. In fresh consumer-name mode a missing consumer Dispatch names afresh is reported as owed
    to Dispatch, not as a difference.
  list prints the declared table as one JSON object without connecting: the table's version, its
    inputs' digest, fileStore (the bytes each hub member's file store needs: the byte limits of the
    stores that have one, with a tenth more for Raft; an unbounded bucket adds nothing), and each
    store's name, kind, owner, byte and message limits, age, copies and durables.
  --servers is the hub's NATS URLs, comma-separated.
  --token-file holds the topology service's token for the auth service. --seed-file instead
    holds a static topology user's nkey seed. Exactly one credential file is required.
  --admit-wait defaults to 0. Authorization refusals are logged with the time and retried every
    10 seconds until this duration passes. Any other connection error ends the command at once.
  --help prints this help.
  ENVOY_CONSUMER_NAMES: unset or fixed makes every declared consumer; fresh leaves the creation of
    each consumer Dispatch names afresh to Dispatch. Any other value is a usage error.
  ENVOY_METRICS_ADDR: when set, the address its JetStream API counts are served on, at
    /metrics, from before it connects until it exits.
  Exit codes: 0 applied or no differences; 1 a difference, refusal or failed request; 2 usage.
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
// exit code. It reads the consumer-name mode and ENVOY_METRICS_ADDR once through the caller's
// environment lookup before connecting, so concurrent calls need not change the process
// environment. Each request Apply and Check send counts in the run's one JetStream API bank
// (reconcile.CountedIn), which it serves on ENVOY_METRICS_ADDR, when that is set, before it
// connects.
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
	admitWait := flags.Duration("admit-wait", 0, "the bound on waiting for authorization")
	usage := func(problem string) int {
		fmt.Fprintf(stderr, "%s: %s\n", program, problem)
		fmt.Fprint(stderr, usageText)
		return 2
	}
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
	}
	if *servers == "" {
		return usage("--servers is required")
	}
	if *admitWait < 0 {
		return usage("--admit-wait must be 0 or greater")
	}
	value := getenv(core.EnvConsumerNames)
	if err := core.CheckConsumerNames(core.EnvConsumerNames, value); err != nil {
		return usage(err.Error())
	}
	names := reconcile.FixedNames
	if value == reconcile.FreshNames.String() {
		names = reconcile.FreshNames
	}
	met, apiBank := apiMetrics()
	metricsServer, err := metrics.Serve(met, getenv("ENVOY_METRICS_ADDR"))
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", program, err)
		return 1
	}
	if metricsServer != nil {
		defer metricsServer.Close()
	}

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
	requests := reconcile.CountedIn(apiBank, conn)
	if word == "apply" {
		changes, err := applyWhilePeerOffline(work, clock.Real(), stderr, func(ctx context.Context) ([]reconcile.Change, error) {
			return reconcile.Apply(ctx, requests, topology.Declared(), names)
		})
		for _, change := range changes {
			fmt.Fprintln(stdout, change.String())
		}
		if err != nil {
			printErrors(stderr, program, requestError(work, err))
			return 1
		}
		return 0
	}
	differences, owed, err := reconcile.Check(work, requests, topology.Declared(), names)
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

// apiMetrics is the registry the command serves on ENVOY_METRICS_ADDR: the run's one lifetime and
// the JetStream API bank its requests count in, both made before it connects.
func apiMetrics() (*metrics.Registry, *bus.JetStreamAPIBank) {
	process := metrics.NewProcessIdentity()
	met := metrics.New()
	metrics.RegisterProcessLifetime(met, process)
	bank := bus.NewJetStreamAPIBank(process)
	bank.Register(met)
	return met, bank
}

// connect reads the chosen credential on each attempt. File errors name the flag and system
// reason, never the path: a pasted token or seed may have been given where the path belongs.
func connect(servers, tokenFile, seedFile string, handler nats.Option) (*nats.Conn, error) {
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

// statszInterval is nats-server v2.15.4's statsHBInterval (server/events.go:102), the cap of the
// heartbeat at which each server sends its STATSZ, the statistics the meta leader places copies by:
// the heartbeat starts at 250 ms and doubles up to it (startStatszTimer and heartbeatStatsz,
// server/events.go:1152-1183). The server marks it "make configurable", and no option sets it.
const statszInterval = 10 * time.Second

// peerOfflinePause is the pause between two applies while a run's only error is
// reconcile.IsPeerOffline. Its length is a choice: peerOfflineWait holds for any pause longer than
// one run of apply, since the last apply then starts after the latest moment the peer's STATSZ can
// come.
const peerOfflinePause = time.Second

// peerOfflineWait is how long after the first apply that ended on reconcile.IsPeerOffline the
// command applies again. A server whose record the meta leader reset (reconcile.IsPeerOffline)
// sends its next STATSZ within statszInterval of the reset, which came before that first answer,
// so no later than one peerOfflinePause before the wait ends. The topology user holds no grant on
// $SYS, so a request's own answer is the one fact of that record it can read, and applying again
// is the wait.
const peerOfflineWait = statszInterval + peerOfflinePause

// waitClock is the part of clock.Clock that applyWhilePeerOffline reads.
type waitClock interface {
	Now() time.Time
	Sleep(ctx context.Context, d time.Duration) error
}

// applyWhilePeerOffline runs apply, and while a run ends on reconcile.IsPeerOffline it logs the
// answer with the time on stderr and runs apply again after peerOfflinePause on c, until
// peerOfflineWait has passed on c since the first such end, a last pause ending where that wait
// does. It returns the changes of every run, each once, in the order they were first made, and the
// last run's error, its refusals among them; a ctx that ends during a pause, or as it ends, adds
// ctx's error to that one.
//
// Running reconcile.Apply whole again is safe: it reads each declared store before it writes it,
// so a store one run made the next compares as one the hub held, and sends it nothing where it
// matches. A store that a lagging member still answers as missing it creates again, which
// nats-server answers as made where the configuration is equal (jsClusteredStreamRequest,
// server/jetstream_cluster.go:11589-11604), so a change two runs report is listed once.
func applyWhilePeerOffline(ctx context.Context, c waitClock, stderr io.Writer, apply func(context.Context) ([]reconcile.Change, error)) ([]reconcile.Change, error) {
	var changes []reconcile.Change
	var end time.Time
	for {
		made, err := apply(ctx)
		for _, change := range made {
			if !slices.Contains(changes, change) {
				changes = append(changes, change)
			}
		}
		if !reconcile.IsPeerOffline(err) {
			return changes, err
		}
		now := c.Now()
		if end.IsZero() {
			end = now.Add(peerOfflineWait)
		}
		if !now.Before(end) {
			return changes, err
		}
		fmt.Fprintf(stderr, "%s %v; applying again until %s\n", now.Format(time.RFC3339Nano), err, end.Format(time.RFC3339Nano))
		ended := c.Sleep(ctx, min(peerOfflinePause, end.Sub(now)))
		if ended == nil {
			// Sleep can report its timer when ctx ended at the same moment.
			ended = ctx.Err()
		}
		if ended != nil {
			return changes, errors.Join(err, ended)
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
