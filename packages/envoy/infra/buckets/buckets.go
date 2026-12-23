// Package buckets is `envoy-infra buckets`: the one command that creates the buckets a listener
// copies (bus.CopiedBuckets), and checks that no writer of them runs.
//
// A write such a bucket acknowledged is lost when the bucket is deleted and created again, and the
// listener that made it told its caller it landed: the ack names the stream and its sequence, never
// the bucket's incarnation. So no listener creates one, and recreate, which would delete one,
// refuses outside the writer hold, `envoy-infra hold` (recreateRefusal). A listener that finds a
// bucket missing serves its writes 503 and names it on /healthz until this command creates it.
//
// create takes no writer proof (createBuckets). A bucket that is absent holds no write to lose: the
// writes its deleted stream acknowledged were lost with it, and every listener has answered the
// writes that need it 503 since, so a create while listeners run loses nothing more. create makes
// each absent bucket at the copies asked for, with the bucket's own configuration
// (bus.CopiedBucketConfig, the configuration the listeners' bus declares for it), and never
// changes a bucket that is there. So it can run again: a bucket there at those copies with that
// configuration is present and left as it is, and one there with other copies or another
// configuration refuses the run, naming each difference, before anything is created. That lets a
// provisioning step run on every start, such as the single-node compose file's buckets service,
// which `docker compose up` runs again while the listener it provisioned still serves, and a Job
// run on every apply.
//
// recreate refuses before it reads or calls anything, whatever its arguments: it opens no NATS
// connection, runs no kubectl, ssh or sh, sends no HTTP request and deletes nothing. No observation
// stands in for the hold, because no observation excludes a writer: a writer can connect, write
// and leave between two reads; the canonical auth.conf shows neither the grants each server has
// loaded nor the auth service's per-connection decisions; and a server-side writer (a stream
// source, a republish, a push consumer) needs no open connection. The held recreate replaces the
// refusal. It runs only inside an established and verified `buckets-recreate` hold, from before
// its first delete through its last create.
//
// check's proof is best effort, observation of the places the operator names, and each of its runs
// says so (bestEffortWarning). It changes nothing and holds nothing once it returns, for a step
// another tool makes, such as a `nats stream restore`. It reads:
//
//   - Kubernetes, for each --kube-context: no pod the API lists runs a writer container that has
//     not terminated, and no node's kubelet runtime list (/api/v1/nodes/<node>/proxy/runningpods/)
//     holds one either, since a pod deleted with --force leaves its containers running after the
//     API forgets it. A node whose runtime list does not answer blocks.
//   - Hosts, for each --host, through ssh (or --ssh, a program taking ssh's arguments): no process
//     on the host is named envoy-listener (or envoy-dispatch). An unreachable host blocks, and so
//     does a query that did not run to its end or enumerated no process at all.
//   - This machine, with --this-machine: the same query, run here through sh with no ssh, read and
//     judged as a host's. In a container it reads the processes the container's PID namespace
//     holds, so it proves the machine only where the container shares the machine's (docker's
//     --pid host, compose's pid: host).
//   - The census, for each --connz (a hub server's monitoring URL): no connection named as a
//     writer's is open. It can only add a blocker: an empty census proves no process absent.
//
// --first-deployment adds one check to the proof, and replaces none of it: the server must hold
// neither the notification stream, which a shared listener creates at its first connect, nor any
// of the buckets. An empty server is no proof that no writer runs - a hub on a new disk is empty
// while its old clients still run - so the inventory is required with it as without.
// create takes none of these flags (createUsage): it would check nothing with them.
//
// The command takes its replies under --inbox-prefix: InboxPrefix, the buckets user's, by default,
// and _INBOX. for a listener's user, which subscribes _INBOX.> and no other reply prefix, such as
// a Job that runs create as the clustered hub's gke user. A request of create that the server
// refuses under the run's grant is sent again for up to refusalWait, since a grant just applied
// reaches a hub at its next reload (untilGranted).
//
// Until the auth service's cutover lets the operator connect through the auth service, an operator
// who holds no key of the buckets user - the deployment repository declares that user with none -
// runs `create --break-glass` as the NATS user of a listener of the same hub. That user may create
// these buckets and receive replies on nats.go's default inbox prefix. The run logs the operator
// (createCommand). The pull request that removes the create grant from listener users at the
// cutover deletes the flag with it.
//
// A check whose proof or last line cannot be written ends 1, as a refused one does: a caller that
// reads its output must not take a cut-off proof for a whole one. A create line that cannot be
// written before the first create ends the run before any change; once a create has begun, output
// failure does not interrupt the creates or replace their own error, and an otherwise completed run
// exits 1 if its output could not be written (printResult).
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
	"time"
	"unicode"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/infra/internal/flagerr"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
)

// Runner runs a program with args and returns its standard output; an error carries what it wrote
// to standard error. The command runs kubectl and ssh through it.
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

// Command runs `envoy-infra buckets` with args, the words after "buckets", and returns its exit
// code: 0 done, 1 refused or failed, 2 a usage error.
func Command(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return command(ctx, clock.Real(), args, stdout, stderr, execRunner, http.DefaultClient)
}

func operatorEnvironment(name string) (string, bool) {
	switch name {
	case bus.AllowRemoteEnvVar:
		return "1", true
	case bus.StreamsOperatorMadeEnvVar:
		return "", false
	}
	return os.LookupEnv(name)
}

// InboxPrefix is the prefix the command's reply inboxes take by default (--inbox-prefix,
// bus.WithInboxPrefix), so the deployment's buckets user is granted subscribe on InboxPrefix.>
// alone: a user granted _INBOX.> would receive every other client's replies, a session's push
// deliveries among them.
const InboxPrefix = "_INBOX_envoy_buckets"

const connectionName = "envoy-infra-buckets"

// Grant is the NATS grant the command's user needs, and nothing more. It publishes to the
// notification stream's info, which every connection reads and --first-deployment reads again, and
// for each bucket a listener copies, its stream's info, which create and --first-deployment read,
// and its create; create reads the account's JetStream info before each create, as nats.go's own
// create does. It subscribes to its own reply inboxes alone (InboxPrefix). No command sends a
// stream update (create raises and changes no bucket) or a stream delete (recreate refuses before
// it connects), so the grant holds neither. The same user runs the restore after check (`nats
// stream restore` with --inbox-prefix=_INBOX_envoy_buckets), which no command of this package
// sends, so the grant also holds each copied bucket's restore request and the subject its chunks
// go to (nats-server 2.15.1, jetstream_api.go:91-94 and 170-172).
// TestAUserGrantedExactlyTheCommandsGrantRunsEveryStep runs every step and that restore under it,
// and fails on a subject it holds that none of them sends. The deployment's buckets user is
// granted exactly this until the auth service's auth callout replaces the static user at the
// cutover.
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

  create     make every copied bucket (or each --bucket) that is absent, at --replicas copies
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
                       streams (NATS_NKEY_SEED_FILE or NATS_NKEY_SEED in the environment)
  --inbox-prefix P     the prefix of the run's reply inboxes, which its user must subscribe
                       (default _INBOX_envoy_buckets, the buckets user's; _INBOX. for a
                       listener's user, which subscribes _INBOX.>)
  --bucket NAME        a copied bucket to act on, repeatable (default: every one, for create)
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

func command(ctx context.Context, clk clock.Clock, args []string, stdout, stderr io.Writer, run Runner, client *http.Client) int {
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
	var natsURL, operator, inboxPrefix string
	var breakGlass bool
	replicas := 0
	flags.Var((*stringList)(&f.kubeContexts), "kube-context", "a Kubernetes context to check")
	flags.Var((*stringList)(&f.hosts), "host", "a machine to query through ssh")
	flags.BoolVar(&f.thisMachine, "this-machine", false, "the machine the command runs on, queried with no ssh")
	flags.StringVar(&f.ssh, "ssh", "ssh", "the program run as ssh")
	flags.Var((*stringList)(&f.connz), "connz", "a hub server's monitoring URL")
	flags.BoolVar(&f.firstDeployment, "first-deployment", false, "the server has never served a listener")
	flags.StringVar(&natsURL, "nats", "", "the NATS server")
	flags.StringVar(&inboxPrefix, "inbox-prefix", InboxPrefix, "the prefix of the run's reply inboxes")
	flags.Var(&buckets, "bucket", "a copied bucket")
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
			stderrf(stderr, "envoy-infra buckets: %s is no bucket a listener copies (%s)\n", bucket, strings.Join(bus.CopiedBuckets(), ", "))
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
	if breakGlass {
		inboxPrefix = nats.InboxPrefix
	}
	inbox, ok := inboxOption(inboxPrefix)
	if !ok {
		stderrf(stderr, "envoy-infra buckets: --inbox-prefix is no inbox prefix: want one or more subject tokens joined by dots, such as %s or %s, with no wildcard and no white space\n%s", InboxPrefix, nats.InboxPrefix, usage)
		return 2
	}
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
	} else if replicas, err = bus.ParseNATSReplicas(os.Getenv(bus.ReplicasEnvVar)); err != nil {
		stderrf(stderr, "envoy-infra buckets: %v\n", err)
		return 2
	}
	if action == "create" {
		return createCommand(ctx, clk, stdout, stderr, natsURL, inbox, breakGlass, operator, buckets, replicas)
	}
	if len(f.kubeContexts) == 0 && len(f.hosts) == 0 && !f.thisMachine {
		stderrf(stderr, "envoy-infra buckets: name every place a writer of the deployment runs: --kube-context for each cluster, --host for each machine and --this-machine for the one the command runs on; --first-deployment proves no writer absent and needs them too\n")
		return 2
	}
	f.run, f.http, f.pid, f.clock = run, client, os.Getpid(), clk
	f.dispatch = slices.Contains(buckets, bus.CIStateBucket)

	nc := connect(stderr, natsURL, append([]bus.ConnectOption{bus.WithName(connectionName), bus.WithEnvironment(operatorEnvironment), bus.WithDialClock(clk)}, inbox...)...)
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

func createCommand(ctx context.Context, clk clock.Clock, stdout, stderr io.Writer, natsURL string, inbox []bus.ConnectOption, breakGlass bool, operator string, buckets []string, replicas int) int {
	name := connectionName
	if breakGlass {
		name += "-break-glass"
	}
	nc := connect(stderr, natsURL, append([]bus.ConnectOption{bus.WithName(name), bus.WithEnvironment(operatorEnvironment), bus.WithDialClock(clk), bus.WithPublishRefusalsUnlogged()}, inbox...)...)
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
		kv, err := untilGranted(ctx, clk, stderr, deadline, "create KV_"+bucket, func() (bus.KeyValue, error) {
			return bus.CreateMissingCopiedBucket(ctx, conn, js, bucket, replicas)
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
			if errors.Is(err, bus.ErrStreamCreateSent) {
				return noServerVersion(stderr, "KV_"+bucket+" may have been created: a create of it was sent and its answer was never read")
			}
			return noServerVersion(stderr, "KV_"+bucket+" is not created")
		}
		if !errors.Is(err, bus.ErrBucketExists) {
			stderrf(stderr, "envoy-infra buckets: create %s: %v\n", bucket, err)
			return 1
		}
		maker, made := "was made by another client after the read", ", made by another client after the read"
		if errors.Is(err, bus.ErrStreamCreateSent) {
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

func connect(stderr io.Writer, natsURL string, options ...bus.ConnectOption) *bus.Client {
	if natsURL != strings.TrimSpace(natsURL) {
		stderrf(stderr, "%s\n", paddedURL)
		return nil
	}
	nc, err := bus.Connect([]string{natsURL}, options...)
	switch {
	case errors.Is(err, bus.ErrUnreadableNATSURL):
		stderrf(stderr, "%s\n", unreadableURL)
		return nil
	case err != nil:
		stderrf(stderr, "envoy-infra buckets: connect to %s: %v\n", bus.NATSURLWithoutUserinfo(natsURL), err)
		return nil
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
	args = append([]string{"--request-timeout=" + kubectlRequestTimeout}, args...)
	if kube != "" {
		args = append([]string{"--context", kube}, args...)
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
	return `n=0; for d in /proc/[0-9]*; do read -r c < "$d/comm" 2>/dev/null || continue; n=$((n+1)); case "$c" in ` +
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
