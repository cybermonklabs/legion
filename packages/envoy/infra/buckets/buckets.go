package buckets

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/infra/internal/flagerr"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsurl"
)

type Runner func(ctx context.Context, name string, args ...string) ([]byte, error)

func execRunner(ctx context.Context, name string, args ...string) ([]byte, error) {
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return out, fmt.Errorf("%s: %w: %s", name, err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

func Command(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return command(ctx, clock.Real(), os.LookupEnv, args, stdout, stderr, execRunner, http.DefaultClient)
}

func operatorEnvironment(env func(string) (string, bool)) func(string) (string, bool) {
	return func(name string) (string, bool) {
		switch name {
		case bus.AllowRemoteEnvVar:
			return "1", true
		case bus.StreamsOperatorMadeEnvVar:
			return "", false
		}
		return env(name)
	}
}

const InboxPrefix = "_INBOX_envoy_buckets"

const connectionName = "envoy-infra-buckets"

func Grant() (publish, subscribe []string) {
	publish = []string{"$JS.API.INFO", "$JS.API.STREAM.INFO." + bus.Stream}
	for _, bucket := range bus.CopiedBuckets() {
		for _, verb := range []string{"INFO", "CREATE", "RESTORE"} {
			publish = append(publish, "$JS.API.STREAM."+verb+".KV_"+bucket)
		}
		publish = append(publish, "$JS.SNAPSHOT.RESTORE.KV_"+bucket+".*")
	}
	return publish, []string{InboxPrefix + ".>"}
}

const recreateRefusal = `envoy-infra buckets recreate: refused: recreate deletes no bucket outside the writer hold, envoy-infra hold,
and this build carries no recreate that runs inside that hold. No reading of pods, processes or
connections proves that no writer runs, and a bucket deleted under a writer loses every write it
acknowledged. Nothing was read or changed.
To make a bucket that is absent, run envoy-infra buckets create.
`

const bestEffortWarning = `envoy-infra buckets: WARNING: this proof is best effort. A writer gets past it three ways:
  - an omitted host or dev box: only the --kube-context, --host and --this-machine you name are checked;
  - a renamed binary: a host is checked by process name (envoy-listener, listener, dispatch, ...);
  - an unheld restore: check holds nothing through a later nats stream restore.
Before a check, stop every envoy-listener of the deployment (and every envoy-dispatch, for
envoy_ci_state) and confirm on each host that it has ended. A create takes no proof: it makes
only a bucket that is absent. A server-side hold, which leaves no writer a connection, replaces
this.
`

const usage = `usage: envoy-infra buckets create|recreate|check --nats URL [options]
       envoy-infra buckets create --break-glass --operator NAME --bucket NAME --nats URL

  create     make every absent operator-managed bucket (or each --bucket), at --replicas copies
             with its own configuration, and take no writer proof: an absent bucket holds no
             write to lose. A bucket there at those copies with that configuration is present
             and left as it is (exit 0); one there with other copies or another configuration
             refuses the run, naming each difference, and nothing is created (exit 1)
  recreate   refused: it deletes no bucket outside the writer hold, envoy-infra hold, which this
             build does not carry. It reads, connects to and deletes nothing, whatever its flags
             (exit 1)
  check      prove no writer runs, and change nothing

The writers are every envoy-listener of the deployment, and every envoy-dispatch when the CI state
bucket is among the buckets. check requires the proof, and create refuses its flags, which would
check nothing:
  --kube-context CTX   a Kubernetes context to check, repeatable ("" is kubectl's current one)
  --host TARGET        a machine to query through ssh, repeatable
  --ssh PROGRAM        the program run as ssh (default ssh), such as a wrapper over SSM
  --this-machine       the machine the command runs on, queried here with no ssh; in a container
                       it sees the machine's processes only with the machine's PID namespace
                       (docker --pid host, compose pid: host)
  --connz URL          a hub server's monitoring URL whose connections to read, repeatable
  --first-deployment   also require that the server holds no notification stream and no bucket

  --nats URL           the NATS server, as a user that may read and create the buckets'
                       streams: the environment's credential (NATS_NKEY_SEED_FILE,
                       NATS_NKEY_SEED, NATS_SERVICE_TOKEN_FILE or NATS_SERVICE_GOOGLE_AUDIENCE),
                       or the buckets service that one of the next two signs in
  --token-file PATH    sign in through the auth service as the buckets service with the token
                       this file holds, read again at each login, such as an AWS role token
                       that a sidecar renews
  --google-audience A  sign in through the auth service as the buckets service with this
                       machine's Google identity token for the audience A
  --inbox-prefix P     the prefix of the run's reply inboxes, which its user must subscribe
                       (default _INBOX_envoy_buckets, the buckets user's; _INBOX. for a
                       listener's user, which subscribes _INBOX.>)
  --bucket NAME        an operator-managed bucket to act on, repeatable (default: every one, for create)
  --replicas N         the copies a bucket is created with, 1 to 5 (default ENVOY_NATS_REPLICAS, else 1)

create sends a request its user's grant refuses again every 5s, for up to 180s from its start, since
a grant just applied reaches a hub at its next reload; then the refusal fails the run.

Until the auth service's cutover, create runs with a listener's credential instead:
  --break-glass        run create as a listener's NATS user (NATS_NKEY_SEED_FILE or
                       NATS_NKEY_SEED), its replies on the default _INBOX. prefix; each --bucket
                       is judged and made as create does, and nothing is updated or deleted
  --operator NAME      who runs it, named in the line logged before each create; required with
                       --break-glass
`

type stringList []string

func (l *stringList) String() string     { return strings.Join(*l, ",") }
func (l *stringList) Set(v string) error { *l = append(*l, v); return nil }

func command(ctx context.Context, clk clock.Clock, env func(string) (string, bool), args []string, stdout, stderr io.Writer, run Runner, client *http.Client, options ...bus.ConnectOption) int {
	if len(args) > 0 && args[0] == "recreate" {
		stderrf(stderr, "%s", recreateRefusal)
		return 1
	}
	if len(args) == 0 || (args[0] != "create" && args[0] != "check") {
		stderrf(stderr, "%s", bestEffortWarning)
		help := len(args) > 0 && (args[0] == "-h" || args[0] == "-help" || args[0] == "--help")
		stderrf(stderr, "%s", usage)
		if help {
			return 0
		}
		return 2
	}
	action := args[0]
	flags := flag.NewFlagSet("envoy-infra buckets "+action, flag.ContinueOnError)
	var parsed bytes.Buffer
	flags.SetOutput(&parsed)
	var f fence
	var buckets stringList
	var natsURL, operator, inboxPrefix, tokenFile, googleAudience string
	var breakGlass bool
	replicas := 0
	flags.Var((*stringList)(&f.kubeContexts), "kube-context", "a Kubernetes context to check")
	flags.Var((*stringList)(&f.hosts), "host", "a machine to query through ssh")
	flags.BoolVar(&f.thisMachine, "this-machine", false, "the machine the command runs on, queried with no ssh")
	flags.StringVar(&f.ssh, "ssh", "ssh", "the program run as ssh")
	flags.Var((*stringList)(&f.connz), "connz", "a hub server's monitoring URL")
	flags.BoolVar(&f.firstDeployment, "first-deployment", false, "the server has never served a listener")
	flags.StringVar(&natsURL, "nats", "", "the NATS server")
	flags.StringVar(&tokenFile, "token-file", "", "the buckets service's token file")
	flags.StringVar(&googleAudience, "google-audience", "", "the buckets service's Google identity token audience")
	flags.StringVar(&inboxPrefix, "inbox-prefix", InboxPrefix, "the prefix of the run's reply inboxes")
	flags.Var(&buckets, "bucket", "an operator-managed bucket")
	flags.IntVar(&replicas, "replicas", 0, "the copies a bucket is created with")
	flags.BoolVar(&breakGlass, "break-glass", false, "run create as a listener's NATS user")
	flags.StringVar(&operator, "operator", "", "who runs a --break-glass create")
	err := flags.Parse(args[1:])
	if action == "check" {
		stderrf(stderr, "%s", bestEffortWarning)
	}
	if err != nil {
		switch {
		case errors.Is(err, flag.ErrHelp):
			stderrf(stderr, "%s", parsed.String())
		case strings.HasPrefix(err.Error(), "flag needs an argument: -"):
			stderrf(stderr, "envoy-infra buckets: %v\n%s", err, usage)
		default:
			if name := flagerr.Malformed(flags, err); name != "" {
				stderrf(stderr, "envoy-infra buckets: --%s: a malformed value (not echoed: a seed may have been pasted there)\n%s", name, usage)
			} else {
				stderrf(stderr, "envoy-infra buckets: a flag this command does not take, or a malformed one (not echoed: a seed may have been pasted there)\n%s", usage)
			}
		}
		return 2
	}
	if flags.NArg() > 0 {
		stderrf(stderr, "envoy-infra buckets: word %d after \"buckets\" is no flag and no flag's value (not echoed: a seed may have been pasted there)\n%s", len(args)-flags.NArg()+1, usage)
		return 2
	}
	var seeded []string
	flags.Visit(func(set *flag.Flag) {
		if bus.HoldsSeed(set.Value.String()) {
			seeded = append(seeded, "--"+set.Name)
		}
	})
	if len(seeded) > 0 {
		stderrf(stderr, "envoy-infra buckets: %s: an nkey seed, which is never an argument (not echoed)\n", strings.Join(seeded, ", "))
		return 2
	}
	if natsURL == "" {
		stderrf(stderr, "envoy-infra buckets: --nats is required\n%s", usage)
		return 2
	}
	for _, bucket := range buckets {
		if _, ok := bus.CopiedBucketConfig(bucket, 1); !ok {
			stderrf(stderr, "envoy-infra buckets: --bucket %q is outside the operator-managed set (%s)\n", bucket, strings.Join(bus.CopiedBuckets(), ", "))
			return 2
		}
	}
	named := map[string]bool{}
	buckets = slices.DeleteFunc(buckets, func(bucket string) bool {
		again := named[bucket]
		named[bucket] = true
		return again
	})
	if refusal := createUsage(flags, action, breakGlass, operator, len(buckets)); refusal != "" {
		stderrf(stderr, "envoy-infra buckets: %s\n", refusal)
		return 2
	}
	service, refusal := serviceReader(ctx, env, flags, natsURL, tokenFile, googleAudience, breakGlass)
	if refusal != "" {
		stderrf(stderr, "envoy-infra buckets: %s\n", refusal)
		return 2
	}
	if breakGlass {
		inboxPrefix = nats.InboxPrefix
	}
	inbox, ok := inboxOption(inboxPrefix)
	if !ok {
		stderrf(stderr, "envoy-infra buckets: --inbox-prefix is no inbox prefix: want one or more subject tokens joined by dots, such as %s or %s, with no wildcard and no white space\n%s", InboxPrefix, nats.InboxPrefix, usage)
		return 2
	}
	options = slices.Concat(options, []bus.ConnectOption{bus.WithEnvironment(operatorEnvironment(env))}, inbox)
	if len(buckets) == 0 {
		buckets = bus.CopiedBuckets()
	}
	replicasSet := false
	flags.Visit(func(set *flag.Flag) { replicasSet = replicasSet || set.Name == "replicas" })
	if replicasSet {
		if replicas < 1 || replicas > bus.MaxReplicas {
			stderrf(stderr, "envoy-infra buckets: --replicas %d is no replica count: want a whole number of copies from 1 to %d\n", replicas, bus.MaxReplicas)
			return 2
		}
	} else {
		replicasText, _ := env(bus.ReplicasEnvVar)
		if replicas, err = bus.ParseNATSReplicas(replicasText); err != nil {
			stderrf(stderr, "envoy-infra buckets: %v\n", err)
			return 2
		}
	}
	if action == "create" {
		return createCommand(ctx, clk, stdout, stderr, natsURL, service, options, breakGlass, operator, buckets, replicas)
	}
	if len(f.kubeContexts) == 0 && len(f.hosts) == 0 && !f.thisMachine {
		stderrf(stderr, "envoy-infra buckets: name every place a writer of the deployment runs: --kube-context for each cluster, --host for each machine and --this-machine for the one the command runs on; --first-deployment proves no writer absent and needs them too\n")
		return 2
	}
	f.run, f.http, f.pid, f.clock = run, client, os.Getpid(), clk
	f.dispatch = slices.Contains(buckets, bus.CIStateBucket)

	nc := connect(ctx, stderr, natsURL, service, append(options, bus.WithName(connectionName), bus.WithDialClock(clk))...)
	if nc == nil {
		return 1
	}
	defer nc.Close()
	js := nc.JS()

	blockers, printErr := f.prove(ctx, stdout, js)
	if len(blockers) > 0 {
		refuse(stderr, blockers)
		return 1
	}
	if code := printResult(stderr, printErr); code != 0 {
		return code
	}
	_, err = fmt.Fprintln(stdout, "proven: no writer of the buckets runs")
	return printResult(stderr, err)
}

func refuse(stderr io.Writer, blockers []string) {
	stderrf(stderr, "envoy-infra buckets check: refused: a writer of the buckets may still run, and a bucket created under it loses every write the deleted one acknowledged\n")
	for _, blocker := range blockers {
		stderrf(stderr, "  blocked: %s\n", blocker)
	}
}

func createUsage(flags *flag.FlagSet, action string, breakGlass bool, operator string, buckets int) string {
	if !breakGlass && operator != "" {
		return "--operator names who runs a --break-glass create; leave it off without --break-glass"
	}
	if breakGlass && action != "create" {
		return "--break-glass is create's alone: it creates an absent bucket and does nothing else, so it does not prove that no writer runs (check)"
	}
	if action != "create" {
		return ""
	}
	var proof []string
	inboxSet := false
	flags.Visit(func(set *flag.Flag) {
		switch set.Name {
		case "kube-context", "host", "this-machine", "ssh", "connz", "first-deployment":
			proof = append(proof, "--"+set.Name)
		case "inbox-prefix":
			inboxSet = true
		}
	})
	if len(proof) > 0 {
		return "create takes no writer proof, so " + strings.Join(proof, " and ") + " would check nothing: leave them off (check takes them)"
	}
	if !breakGlass {
		return ""
	}
	if inboxSet {
		return "--break-glass takes its replies on " + nats.InboxPrefix + " already: leave --inbox-prefix off"
	}
	if strings.TrimSpace(operator) == "" || strings.ContainsFunc(operator, unicode.IsControl) {
		return "--break-glass needs --operator, who runs it, on one line: the run logs it"
	}
	if buckets == 0 {
		return "--break-glass needs each --bucket it creates"
	}
	return ""
}

func inboxOption(prefix string) ([]bus.ConnectOption, bool) {
	prefix = strings.TrimSuffix(prefix, ".")
	if prefix == "" || strings.ContainsAny(prefix, "*>") || strings.ContainsFunc(prefix, unicode.IsSpace) || slices.Contains(strings.Split(prefix, "."), "") {
		return nil, false
	}
	if prefix+"." == nats.InboxPrefix {
		return nil, true
	}
	return []bus.ConnectOption{bus.WithInboxPrefix(prefix)}, true
}

func createCommand(ctx context.Context, clk clock.Clock, stdout, stderr io.Writer, natsURL string, service natscred.TokenReader, options []bus.ConnectOption, breakGlass bool, operator string, buckets []string, replicas int) int {
	name := connectionName
	if breakGlass {
		name += "-break-glass"
	}
	nc := connect(ctx, stderr, natsURL, service, append(options, bus.WithName(name), bus.WithDialClock(clk), bus.WithPublishRefusalsUnlogged())...)
	if nc == nil {
		return 1
	}
	defer nc.Close()
	announce := func(string) {}
	if breakGlass {
		hub := bus.NATSURLWithoutUserinfo(natsURL)
		announce = func(bucket string) {
			stderrf(stderr, "envoy-infra buckets: break-glass: operator %s creates %s on %s, as the environment's NATS user and with no writer proof\n", operator, bucket, hub)
		}
	}
	return createBuckets(ctx, clk, stdout, stderr, nc.Conn, nc.JS(), buckets, replicas, announce)
}

func createBuckets(ctx context.Context, clk clock.Clock, stdout, stderr io.Writer, conn *nats.Conn, js nats.JetStreamContext, buckets []string, replicas int, announce func(bucket string)) int {
	deadline := clk.Now().Add(refusalWait)
	version, err := bus.ServerVersion(conn)
	if err != nil {
		return noServerVersion(stderr, "nothing is read or created")
	}
	var absent, differ []string
	for _, bucket := range buckets {
		missing, differences, err := judgeBucket(ctx, clk, stderr, deadline, conn, version, bucket, replicas)
		switch {
		case ctx.Err() != nil:
			return stopped(ctx, stderr)
		case err != nil:
			stderrf(stderr, "envoy-infra buckets: %v\n", err)
			return 1
		case missing:
			absent = append(absent, bucket)
		case len(differences) > 0:
			differ = append(differ, fmt.Sprintf("KV_%s: %s", bucket, strings.Join(differences, "; ")))
		}
	}
	if len(differ) > 0 {
		stderrf(stderr, "envoy-infra buckets create: refused: a bucket named is there with other copies or another configuration than its own at %d copies, and is left as it is; nothing is created\n", replicas)
		for _, line := range differ {
			stderrf(stderr, "  differs: %s\n", line)
		}
		return 1
	}
	for _, bucket := range buckets {
		if !slices.Contains(absent, bucket) {
			if _, err := fmt.Fprintf(stdout, "%s present at %d copies with its own configuration: left as it is\n", bucket, replicas); err != nil {
				return printResult(stderr, err)
			}
		}
	}
	var printErr error
	printed := func(_ int, err error) {
		if printErr == nil && err != nil {
			printErr = err
			stdout = io.Discard
		}
	}
	for _, bucket := range absent {
		if ctx.Err() != nil {
			return stopped(ctx, stderr)
		}
		announce(bucket)
		var sent bool
		kv, err := untilGranted(ctx, clk, stderr, deadline, "create KV_"+bucket, func() (bus.KeyValue, error) {
			kv, err := bus.CreateMissingCopiedBucket(ctx, conn, js, bucket, replicas)
			sent = sent || errors.Is(err, bus.ErrStreamCreateSent)
			return kv, err
		})
		if err == nil {
			if kv.CreateConfirmedByServer() {
				printed(fmt.Fprintf(stdout, "created %s (%d copies)\n", bucket, replicas))
			} else {
				printed(fmt.Fprintf(stdout, "created %s (%d copies), unless another client created it at the same moment\n", bucket, replicas))
			}
			continue
		}
		if ctx.Err() != nil {
			return stopped(ctx, stderr)
		}
		if errors.Is(err, bus.ErrNoServerVersion) {
			if sent {
				return noServerVersion(stderr, "KV_"+bucket+" may have been created: a create of it was sent")
			}
			return noServerVersion(stderr, "KV_"+bucket+" is not created")
		}
		if !errors.Is(err, bus.ErrBucketExists) {
			stderrf(stderr, "envoy-infra buckets: create %s: %v\n", bucket, err)
			return 1
		}
		maker, made := "was made by another client after the read", ", made by another client after the read"
		if sent {
			maker, made = "was there after this run sent a create whose answer was lost", " after this run sent a create whose answer was lost"
		}
		var missing bool
		var differences []string
		var readErr error
		readFailure := "the read again failed"
		var reply *bus.BucketExistsReply
		if errors.As(err, &reply) {
			readFailure = "the create reply's configuration could not be checked"
			var have jetstream.StreamConfig
			have, readErr = reply.StreamConfig()
			if readErr == nil {
				differences, readErr = compareBucketConfig(have, version, bucket, replicas)
			}
		} else {
			missing, differences, readErr = judgeMadeBucket(ctx, clk, stderr, deadline, conn, version, bucket, replicas)
		}
		switch {
		case ctx.Err() != nil:
			return stopped(ctx, stderr)
		case readErr != nil:
			stderrf(stderr, "envoy-infra buckets create: KV_%s %s (%v), and %s: %v\n", bucket, maker, err, readFailure, readErr)
			return 1
		case missing:
			stderrf(stderr, "envoy-infra buckets create: KV_%s %s (%v), and the read again reports it missing\n", bucket, maker, err)
			return 1
		case len(differences) > 0:
			stderrf(stderr, "envoy-infra buckets create: refused: KV_%s %s (%v), with other copies or another configuration than its own at %d copies, and is left as it is\n", bucket, maker, err, replicas)
			stderrf(stderr, "  differs: KV_%s: %s\n", bucket, strings.Join(differences, "; "))
			return 1
		}
		printed(fmt.Fprintf(stdout, "%s present at %d copies with its own configuration%s: left as it is\n", bucket, replicas, made))
	}
	return printResult(stderr, printErr)
}

func noServerVersion(stderr io.Writer, undone string) int {
	stderrf(stderr, "envoy-infra buckets create: refused: the connection reports no server version, as one that is not connected does, and each bucket is judged against the stream its create makes on the hub's version; %s: run create again\n", undone)
	return 1
}

func stopped(ctx context.Context, stderr io.Writer) int {
	stderrf(stderr, "envoy-infra buckets create: stopped: %v; it starts no create after this, but one it had sent may still land: run create again to see what the hub holds\n", context.Cause(ctx))
	return 1
}

func printResult(stderr io.Writer, err error) int {
	if err != nil {
		stderrf(stderr, "envoy-infra buckets: could not print its result: %v\n", err)
		return 1
	}
	return 0
}

func stderrf(stderr io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(stderr, format, args...)
}

const (
	refusalWait  = 180 * time.Second
	refusalRetry = 5 * time.Second
)

func untilGranted[T any](ctx context.Context, clk clock.Clock, stderr io.Writer, deadline time.Time, what string, send func() (T, error)) (T, error) {
	for logged := false; ; logged = true {
		value, err := send()
		if ctx.Err() != nil || !errors.Is(err, bus.ErrPublishDenied) || !clk.Now().Add(refusalRetry).Before(deadline) {
			return value, err
		}
		if !logged {
			stderrf(stderr, "envoy-infra buckets: %s: refused under this user's grant, sent again every %s for up to %s from the start, since a grant just applied reaches the hub at its next reload: %v\n", what, refusalRetry, refusalWait, err)
		}
		if err := clk.Sleep(ctx, refusalRetry); err != nil {
			return value, err
		}
	}
}

func judgeBucket(ctx context.Context, clk clock.Clock, stderr io.Writer, deadline time.Time, conn *nats.Conn, version, bucket string, replicas int) (missing bool, differences []string, err error) {
	have, err := untilGranted(ctx, clk, stderr, deadline, "read KV_"+bucket, func() (jetstream.StreamConfig, error) {
		read, cancel := clock.WithShownTimeout(clk, ctx, bus.RequestTimeout)
		defer cancel()
		return bus.ServedStreamConfig(read, conn, "KV_"+bucket)
	})
	if errors.Is(err, nats.ErrStreamNotFound) {
		return true, nil, nil
	}
	if err != nil {
		return false, nil, fmt.Errorf("read %s: %w", bucket, err)
	}
	differences, err = compareBucketConfig(have, version, bucket, replicas)
	return false, differences, err
}

func compareBucketConfig(have jetstream.StreamConfig, version, bucket string, replicas int) ([]string, error) {
	stream, ok := bus.CopiedBucketStreamConfig(bucket, replicas, version)
	if !ok {
		return nil, fmt.Errorf("compare %s: no copied bucket's stream", bucket)
	}
	want, err := asServed(stream)
	if err != nil {
		return nil, fmt.Errorf("compare %s: %w", bucket, err)
	}
	return bucketDifferences(bucket, have, want), nil
}

func asServed(stream nats.StreamConfig) (jetstream.StreamConfig, error) {
	sent, err := json.Marshal(stream)
	if err != nil {
		return jetstream.StreamConfig{}, err
	}
	var served jetstream.StreamConfig
	if err := json.Unmarshal(sent, &served); err != nil {
		return jetstream.StreamConfig{}, err
	}
	return served, nil
}

const appliedRetry = 100 * time.Millisecond

func judgeMadeBucket(ctx context.Context, clk clock.Clock, stderr io.Writer, deadline time.Time, conn *nats.Conn, version, bucket string, replicas int) (missing bool, differences []string, err error) {
	for {
		missing, differences, err = judgeBucket(ctx, clk, stderr, deadline, conn, version, bucket, replicas)
		if err != nil || !missing || !clk.Now().Add(appliedRetry).Before(deadline) {
			return missing, differences, err
		}
		if clk.Sleep(ctx, appliedRetry) != nil {
			return missing, differences, err
		}
	}
}

func bucketDifferences(bucket string, have, want jetstream.StreamConfig) []string {
	if bucket == bus.SessionBucket {
		have.MaxAge = want.MaxAge
	}
	have.Metadata, want.Metadata = withoutServerMetadata(have.Metadata), withoutServerMetadata(want.Metadata)
	haveFields, wantFields := reflect.ValueOf(have), reflect.ValueOf(want)
	config := haveFields.Type()
	names := make(map[string]string, len(differenceNames))
	var fields []reflect.StructField
	for _, named := range differenceNames {
		field, _ := config.FieldByName(named.field)
		names[named.field] = named.name
		fields = append(fields, field)
	}
	for i := range config.NumField() {
		if field := config.Field(i); names[field.Name] == "" {
			fields = append(fields, field)
		}
	}
	var differences []string
	for _, field := range fields {
		haveField, wantField := haveFields.FieldByIndex(field.Index), wantFields.FieldByIndex(field.Index)
		if sameField(haveField, wantField) {
			continue
		}
		name := names[field.Name]
		if name == "" {
			name, _, _ = strings.Cut(field.Tag.Get("json"), ",")
		}
		differences = append(differences, fmt.Sprintf("%s %s, want %s", name, shownField(haveField), shownField(wantField)))
	}
	return differences
}

var differenceNames = []struct{ field, name string }{
	{"Replicas", "replicas"},
	{"MaxMsgsPerSubject", "history"},
	{"MaxAge", "max age"},
	{"Storage", "storage"},
	{"MaxBytes", "max bytes"},
	{"MaxMsgSize", "max value size"},
	{"Compression", "compression"},
	{"Discard", "discard policy"},
	{"AllowDirect", "direct get"},
	{"Subjects", "subjects"},
	{"Mirror", "mirror"},
	{"Sources", "sources"},
	{"RePublish", "republish"},
}

const serverMetadataPrefix = "_nats."

func withoutServerMetadata(metadata map[string]string) map[string]string {
	kept := map[string]string{}
	for key, value := range metadata {
		if !strings.HasPrefix(key, serverMetadataPrefix) {
			kept[key] = value
		}
	}
	return kept
}

func sameField(have, want reflect.Value) bool {
	switch have.Kind() {
	case reflect.Slice, reflect.Map:
		if have.Len() == 0 && want.Len() == 0 {
			return true
		}
	}
	return reflect.DeepEqual(have.Interface(), want.Interface())
}

func shownField(field reflect.Value) string {
	switch value := field.Interface().(type) {
	case []string:
		return listed(value)
	case *jetstream.StreamSource:
		return sourcesNamed(value)
	case []*jetstream.StreamSource:
		return sourcesNamed(value...)
	case *jetstream.RePublish:
		return republished(value)
	}
	if field.Kind() == reflect.Pointer {
		if field.IsNil() {
			return "none"
		}
		field = field.Elem()
	}
	return fmt.Sprintf("%+v", field.Interface())
}

func listed(subjects []string) string {
	if len(subjects) == 0 {
		return "none"
	}
	return strings.Join(subjects, ",")
}

func sourcesNamed(sources ...*jetstream.StreamSource) string {
	var names []string
	for _, source := range sources {
		if source != nil {
			names = append(names, source.Name)
		}
	}
	return listed(names)
}

func republished(republish *jetstream.RePublish) string {
	if republish == nil {
		return "none"
	}
	if republish.HeadersOnly {
		return republish.Source + " to " + republish.Destination + " (headers only)"
	}
	return republish.Source + " to " + republish.Destination
}

const (
	unreadableURL = "envoy-infra buckets: connect: the --nats URL does not parse as user info and a server, so no part of it is printed: percent-encode every character of its user and its password but letters, digits and `-._~` (`/`, `?`, `#`, `@` and `:` among them)"
	paddedURL     = "envoy-infra buckets: connect: the --nats URL starts or ends with white space (a space, a tab or a line break), so it is not dialed and no part of it is printed: give it with none"
)

var credentialVariables = [...]string{natscred.NkeySeedFileEnvVar, natscred.NkeySeedEnvVar, natscred.ServiceTokenFileEnvVar, natscred.ServiceGoogleAudienceEnvVar}

func serviceReader(ctx context.Context, env func(string) (string, bool), flags *flag.FlagSet, natsURL, tokenFile, googleAudience string, breakGlass bool) (natscred.TokenReader, string) {
	var named []string
	flags.Visit(func(set *flag.Flag) {
		if set.Name == "token-file" || set.Name == "google-audience" {
			named = append(named, "--"+set.Name)
		}
	})
	switch {
	case len(named) == 0:
		return nil, ""
	case len(named) > 1:
		return nil, "--token-file and --google-audience are both set; a run connects to NATS as one identity, so give one"
	case breakGlass:
		return nil, named[0] + " signs in as the buckets service, and --break-glass runs as a listener's user from the environment: leave one off"
	}
	for _, variable := range credentialVariables {
		if _, set := env(variable); set {
			return nil, named[0] + " signs in as the buckets service, and " + variable + " is set in the environment; a run connects to NATS as one identity, so unset it"
		}
	}
	switch _, why := natsurl.TokenRefusal([]string{natsURL}); why {
	case natsurl.TokenUserinfoReason, natsurl.TokenSchemeReason, natsurl.TokenHostReason:
		return nil, named[0] + " signs in as the buckets service, and the --nats URL cannot carry the service's token: " + why
	}
	if named[0] == "--token-file" {
		if tokenFile == "" {
			return nil, "--token-file is set but names no file"
		}
		if info, err := os.Stat(tokenFile); err == nil && !info.Mode().IsRegular() {
			return nil, "--token-file names no regular file, and a read of anything else, such as a named pipe, can wait without end: name the file that holds the token"
		}
		return natscred.ServiceFile(tokenFile, "--token-file"), ""
	}
	audience := strings.TrimSpace(googleAudience)
	if audience == "" {
		return nil, "--google-audience is set but empty"
	}
	return &googleToken{ctx: ctx, audience: audience}, ""
}

type googleToken struct {
	ctx      context.Context
	audience string

	mu         sync.Mutex
	cached     string
	refreshing bool
}

func (g *googleToken) Read() (string, error) {
	g.mu.Lock()
	cached, left := g.cached, time.Duration(0)
	if expiry, err := natscred.ExpiryOf(cached); err == nil {
		left = time.Until(expiry)
	}
	if left > 0 {
		if left <= natscred.ServiceRenewBefore && !g.refreshing {
			g.refreshing = true
			go g.refresh()
		}
		g.mu.Unlock()
		return cached, nil
	}
	g.mu.Unlock()
	token, err := g.read()
	if err != nil {
		return "", err
	}
	g.mu.Lock()
	g.keep(token)
	g.mu.Unlock()
	return token, nil
}

func (g *googleToken) refresh() {
	token, err := g.read()
	g.mu.Lock()
	defer g.mu.Unlock()
	g.refreshing = false
	if err == nil {
		g.keep(token)
	}
}

func (g *googleToken) read() (string, error) {
	return natscred.ReadServiceGoogle(g.ctx, g.audience, "--google-audience")
}

func (g *googleToken) keep(token string) {
	newer, err := natscred.ExpiryOf(token)
	if older, held := natscred.ExpiryOf(g.cached); err == nil && held == nil && !newer.After(older) {
		return
	}
	g.cached = token
}

type firstToken struct {
	mu     sync.Mutex
	token  string
	reader natscred.TokenReader
}

func (f *firstToken) Read() (string, error) {
	f.mu.Lock()
	token := f.token
	f.token = ""
	f.mu.Unlock()
	if token != "" {
		return token, nil
	}
	return f.reader.Read()
}

func endpoint(natsURL string) string {
	u, err := url.Parse(natsurl.Named([]string{bus.NATSURLWithoutUserinfo(natsURL)})[0])
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "the --nats URL"
	}
	return u.Scheme + "://" + u.Host
}

func connect(ctx context.Context, stderr io.Writer, natsURL string, service natscred.TokenReader, options ...bus.ConnectOption) *bus.Client {
	if natsURL != strings.TrimSpace(natsURL) {
		stderrf(stderr, "%s\n", paddedURL)
		return nil
	}
	var keeper natscred.Keeper
	if service != nil {
		if _, _, why := natsurl.Check([]string{natsURL}); why != "" {
			stderrf(stderr, "%s\n", unreadableURL)
			return nil
		}
		token, err := service.Read()
		if err != nil {
			stderrf(stderr, "envoy-infra buckets: connect: %v\n", err)
			return nil
		}
		var credential nats.Option
		credential, keeper = natscred.Service(&firstToken{token: token, reader: service})
		options = append(slices.Clip(options), bus.WithCredential(credential, nil))
	}
	nc, err := bus.Connect([]string{natsURL}, append(slices.Clip(options), bus.WithStartContext(ctx))...)
	switch {
	case errors.Is(err, bus.ErrUnreadableNATSURL):
		stderrf(stderr, "%s\n", unreadableURL)
		return nil
	case err != nil:
		stderrf(stderr, "envoy-infra buckets: connect to %s: %v\n", endpoint(natsURL), err)
		return nil
	}
	if keeper != nil {
		go keeper.Keep(ctx, nc.Conn)
	}
	return nc
}

type fence struct {
	kubeContexts    []string
	hosts           []string
	thisMachine     bool
	pid             int
	ssh             string
	connz           []string
	firstDeployment bool
	dispatch        bool
	run             Runner
	http            *http.Client
	clock           clock.Clock
}

func (f fence) writerContainers() []string {
	names := []string{"listener", "envoy-listener"}
	if f.dispatch {
		names = append(names, "envoy-dispatch")
	}
	return names
}

func (f fence) writerProcesses() []string {
	names := []string{"envoy-listener", "envoy-listener-*", "listener"}
	if f.dispatch {
		names = append(names, "envoy-dispatch", "dispatch", "dispatch-*")
	}
	return names
}

func (f fence) writerConnections() []string {
	names := []string{"envoy-role-lane", "envoy-session-consumers"}
	if f.dispatch {
		names = append(names, "dispatch")
	}
	return names
}

func (f fence) prove(ctx context.Context, out io.Writer, js nats.JetStreamContext) ([]string, error) {
	var blockers []string
	var printErr error
	add := func(found []string, err error) {
		blockers = append(blockers, found...)
		if printErr == nil && err != nil {
			printErr = err
			out = io.Discard
		}
	}
	if f.firstDeployment {
		blockers = append(blockers, firstDeploymentBlockers(js)...)
		if len(blockers) == 0 {
			_, err := fmt.Fprintln(out, "proven: the server holds no notification stream and no copied bucket, so no listener has connected to it")
			add(nil, err)
		}
	}
	for _, kube := range f.kubeContexts {
		add(f.provePods(ctx, out, kube))
	}
	for _, host := range f.hosts {
		add(f.proveHost(ctx, out, host))
	}
	if f.thisMachine {
		add(f.proveThisMachine(ctx, out))
	}
	for _, monitor := range f.connz {
		add(f.census(ctx, out, monitor))
	}
	return blockers, printErr
}

func firstDeploymentBlockers(js nats.JetStreamContext) []string {
	var blockers []string
	for _, stream := range append([]string{bus.Stream}, prefixed(bus.CopiedBuckets())...) {
		_, err := js.StreamInfo(stream)
		switch {
		case errors.Is(err, nats.ErrStreamNotFound):
		case err != nil:
			blockers = append(blockers, fmt.Sprintf("--first-deployment: could not read %s: %v", stream, err))
		default:
			blockers = append(blockers, fmt.Sprintf("--first-deployment: the server holds %s, so a writer has run against it: name the writers to prove ended instead", stream))
		}
	}
	return blockers
}

func prefixed(buckets []string) []string {
	streams := make([]string, len(buckets))
	for i, bucket := range buckets {
		streams[i] = "KV_" + bucket
	}
	return streams
}

const subprocessTimeout = time.Minute

const kubectlRequestTimeout = "45s"

func (f fence) call(ctx context.Context, name string, args ...string) ([]byte, error) {
	bounded, cancel := f.clock.WithTimeout(ctx, subprocessTimeout)
	defer cancel()
	out, err := f.run(bounded, name, args...)
	if errors.Is(bounded.Err(), context.DeadlineExceeded) {
		return out, fmt.Errorf("%s did not finish within %s: %w", name, subprocessTimeout, bounded.Err())
	}
	return out, err
}

func (f fence) kubectl(ctx context.Context, kube string, args ...string) ([]byte, error) {
	if kube != "" {
		args = append([]string{"--context", kube, "--request-timeout=" + kubectlRequestTimeout}, args...)
	}
	return f.call(ctx, "kubectl", args...)
}

type podList struct {
	Items []struct {
		Metadata struct {
			Name      string `json:"name"`
			Namespace string `json:"namespace"`
			UID       string `json:"uid"`
		} `json:"metadata"`
		Spec struct {
			NodeName   string `json:"nodeName"`
			Containers []struct {
				Name string `json:"name"`
			} `json:"containers"`
		} `json:"spec"`
		Status struct {
			ContainerStatuses []struct {
				Name  string `json:"name"`
				State struct {
					Terminated *struct{} `json:"terminated"`
				} `json:"state"`
			} `json:"containerStatuses"`
		} `json:"status"`
	} `json:"items"`
}

func (f fence) provePods(ctx context.Context, out io.Writer, kube string) ([]string, error) {
	label := kube
	if label == "" {
		label = "the current context"
	}
	writers := f.writerContainers()
	var blockers []string
	raw, err := f.kubectl(ctx, kube, "get", "pods", "--all-namespaces", "-o", "json")
	var pods podList
	if err == nil {
		err = json.Unmarshal(raw, &pods)
	}
	if err != nil {
		return []string{fmt.Sprintf("kubernetes %s: list pods: %v", label, err)}, nil
	}
	for _, pod := range pods.Items {
		for _, container := range pod.Spec.Containers {
			if !slices.Contains(writers, container.Name) {
				continue
			}
			terminated := false
			for _, status := range pod.Status.ContainerStatuses {
				if status.Name == container.Name && status.State.Terminated != nil {
					terminated = true
				}
			}
			if !terminated {
				blockers = append(blockers, fmt.Sprintf("kubernetes %s: pod %s/%s (uid %s, node %s) runs container %s",
					label, pod.Metadata.Namespace, pod.Metadata.Name, pod.Metadata.UID, pod.Spec.NodeName, container.Name))
			}
		}
	}
	raw, err = f.kubectl(ctx, kube, "get", "nodes", "-o", "jsonpath={.items[*].metadata.name}")
	if err != nil {
		return append(blockers, fmt.Sprintf("kubernetes %s: list nodes: %v", label, err)), nil
	}
	nodes := strings.Fields(string(raw))
	if len(nodes) == 0 {
		return append(blockers, fmt.Sprintf("kubernetes %s: the node list is empty, so no runtime was read", label)), nil
	}
	for _, node := range nodes {
		raw, err := f.kubectl(ctx, kube, "get", "--raw", "/api/v1/nodes/"+url.PathEscape(node)+"/proxy/runningpods/")
		var running podList
		if err == nil {
			err = json.Unmarshal(raw, &running)
		}
		if err != nil {
			blockers = append(blockers, fmt.Sprintf("kubernetes %s: node %s: read its runtime's running pods: %v", label, node, err))
			continue
		}
		for _, pod := range running.Items {
			for _, container := range pod.Spec.Containers {
				if slices.Contains(writers, container.Name) {
					blockers = append(blockers, fmt.Sprintf("kubernetes %s: node %s's runtime still runs pod %s/%s (uid %s) container %s, whatever the API lists",
						label, node, pod.Metadata.Namespace, pod.Metadata.Name, pod.Metadata.UID, container.Name))
				}
			}
		}
	}
	if len(blockers) == 0 {
		_, err := fmt.Fprintf(out, "proven: kubernetes %s: no pod the API lists and no running pod of %d nodes' runtimes runs %s\n", label, len(nodes), strings.Join(writers, " or "))
		return nil, err
	}
	return blockers, nil
}

const hostQueryDone = "envoy-buckets-host-query-done"

func hostQuery(names []string) string {
	return `n=0; l=; for d in /proc/[0-9]*; do [ "$d" != "$l" ] || continue; l=$d; read -r c < "$d/comm" 2>/dev/null || continue; n=$((n+1)); case "$c" in ` +
		strings.Join(names, "|") + `) echo "${d#/proc/} $c";; esac; done; echo "processes=$n"; echo ` + hostQueryDone
}

func (f fence) proveHost(ctx context.Context, out io.Writer, host string) ([]string, error) {
	raw, err := f.call(ctx, f.ssh, "-o", "BatchMode=yes", "-o", "ConnectTimeout=10", host, hostQuery(f.writerProcesses()))
	if err != nil {
		return []string{fmt.Sprintf("host %s: unreachable or the query failed: %v", host, err)}, nil
	}
	return f.processBlockers(out, "host "+host, raw)
}

func (f fence) proveThisMachine(ctx context.Context, out io.Writer) ([]string, error) {
	if f.pid == 1 {
		return []string{"this machine: the command is process 1 of its PID namespace, so it runs in a container that does not share the machine's, and its query would read that container's processes alone: run it with docker's --pid host, or compose's pid: host"}, nil
	}
	raw, err := f.call(ctx, "sh", "-c", hostQuery(f.writerProcesses()))
	if err != nil {
		return []string{fmt.Sprintf("this machine: the query failed: %v", err)}, nil
	}
	return f.processBlockers(out, "this machine", raw)
}

func (f fence) processBlockers(out io.Writer, place string, raw []byte) ([]string, error) {
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) < 2 || lines[len(lines)-1] != hostQueryDone {
		return []string{fmt.Sprintf("%s: the query did not run to its end: %q", place, string(raw))}, nil
	}
	count, err := strconv.Atoi(strings.TrimPrefix(lines[len(lines)-2], "processes="))
	if err != nil || count == 0 {
		return []string{fmt.Sprintf("%s: the query read no process at all, so it proves nothing: %q", place, string(raw))}, nil
	}
	var blockers []string
	for _, line := range lines[:len(lines)-2] {
		blockers = append(blockers, fmt.Sprintf("%s: process %s runs", place, line))
	}
	if len(blockers) == 0 {
		_, err := fmt.Fprintf(out, "proven: %s: none of its %d processes is %s\n", place, count, strings.Join(f.writerProcesses(), " or "))
		return nil, err
	}
	return blockers, nil
}

type connzPage struct {
	Total       int `json:"total"`
	Offset      int `json:"offset"`
	Connections []struct {
		Name string `json:"name"`
		IP   string `json:"ip"`
		Port int    `json:"port"`
		User string `json:"authorized_user"`
	} `json:"connections"`
}

func (f fence) census(ctx context.Context, out io.Writer, monitor string) ([]string, error) {
	names := f.writerConnections()
	var blockers []string
	read := 0
	for offset := 0; ; {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(monitor, "/")+"/connz?auth=true&limit=1024&offset="+strconv.Itoa(offset), nil)
		if err != nil {
			cancel()
			return append(blockers, fmt.Sprintf("connz %s: %v", monitor, err)), nil
		}
		response, err := f.http.Do(request)
		var page connzPage
		if err == nil {
			err = json.NewDecoder(response.Body).Decode(&page)
			_ = response.Body.Close()
		}
		cancel()
		if err != nil {
			return append(blockers, fmt.Sprintf("connz %s: %v", monitor, err)), nil
		}
		for _, connection := range page.Connections {
			if slices.Contains(names, connection.Name) {
				blockers = append(blockers, fmt.Sprintf("connz %s: connection %q from %s:%d as %q is open", monitor, connection.Name, connection.IP, connection.Port, connection.User))
			}
		}
		read += len(page.Connections)
		offset += len(page.Connections)
		if len(page.Connections) == 0 || offset >= page.Total {
			break
		}
	}
	if len(blockers) == 0 {
		_, err := fmt.Fprintf(out, "census: connz %s: none of %d connections is named %s (this adds to the proof above and is none on its own)\n", monitor, read, strings.Join(names, " or "))
		return nil, err
	}
	return blockers, nil
}
