// Package buckets is `envoy-infra buckets`: the one command that creates the buckets a listener
// copies (bus.CopiedBuckets), recreates one, restores one from a backup, and backs them up.
//
// A write such a bucket acknowledged is lost when the bucket is deleted and created again, and the
// listener that made it told its caller it landed: the ack names the stream and its sequence, never
// the bucket's incarnation. So no listener creates one, and this command deletes or replaces a
// bucket only inside the NATS writer hold (package writerhold) on the clustered hub: while the hold
// is set, no client but the operator and the auth service is connected to any server of the hub,
// none can connect, and every server has restarted since the hold began. The hold is exclusion at
// the server, so no writer gets past it by running where nobody looked, under another name, after a
// check, or during a restore. A listener that finds a bucket missing serves its writes 503 and names
// it on /healthz until `create` makes it.
//
// `create` takes no writer proof and no hold (createBuckets). A bucket that is absent holds no write
// to lose: the writes its deleted stream acknowledged were lost with it, and every listener has
// answered the writes that need it 503 since, so a create while listeners run loses nothing more.
// create makes each absent bucket at the copies asked for, with the bucket's own configuration
// (bus.CopiedBucketConfig, the configuration the listeners' bus declares for it), and never changes
// a bucket that is there. So it can run again: a bucket there at those copies with that
// configuration is present and left as it is, and one there with other copies or another
// configuration refuses the run, naming each difference, before anything is created. That lets a
// provisioning step run on every start, such as the single-node compose file's buckets service,
// which `docker compose up` runs again while the listener it provisioned still serves, and a Job
// run on every apply.
//
// create connects as the user the environment names (NATS_NKEY_SEED_FILE or NATS_NKEY_SEED, such
// as a listener's NATS user on a hub), as the user the --nats URL's user info names, or with no
// credential, and takes its replies under --inbox-prefix: nats.go's own _INBOX. by default, which a
// listener's user subscribes (_INBOX.>), as a Job running as the clustered hub's gke user does. A
// request of create that the server refuses under the run's grant is sent again for up to
// refusalWait, since a grant just applied reaches a hub at its next reload (untilGranted). It
// refuses, before it connects, a platform token in the environment or a service user in the URL's
// user info (createCommand): under a hold the auth service answers the operator's token with the
// held grant, which holds the copied buckets' create, so such a run would make a bucket outside the
// hold's journal and postcheck. So outside a hold create makes a missing copied bucket only as a
// static user or a --nats URL user the hub admits: it cannot run on a hub whose only static user
// is the auth service's own, as `hold set` requires, nor once the hub's streamsOperatorMade input
// and the broker's BROKER_NATS_STREAMS_OPERATOR_MADE are both on, which leave no static user and
// no token a copied bucket's create. There, only `restore`, inside its hold, makes such a bucket
// again, and only from a backup.
//
// `recreate`, `restore` and `backup` are the hold's commands. `recreate` and `restore` each run as
// their workflow's final command (buckets-recreate, buckets-restore), and `backup` as the first
// command of either. `recreate` deletes each bucket, so it runs only with --hold, in the
// buckets-recreate hold whose `backup` is done; with no --hold it refuses before it reads anything
// else (recreateRefusal). With no --hold, `restore` prepares and sets a hold of its workflow itself,
// the preflight recording each target bucket as possibly absent, and `backup --workflow
// recreate|restore` sets that hold. With --hold each runs in that hold, set already or set again
// (writerhold.RunHeld). Each then changes the buckets on the operator's one connection under the
// held grant (natsgrant.Operator(held)), checks each protected stream against what it did
// (writerhold.Postcheck), and writes its done entry. The hold stays set; `envoy-infra hold release
// --hold <id> --reason R --nats URL...` ends it.
//
// `backup` snapshots each bucket's stream into a directory of its own, with a manifest of each
// archive's sha256 and stream state, on the held grant, since a snapshot names its own deliver
// subject. `restore --from` validates that manifest before anything else and restores each named
// bucket from it, in the same hold.
//
// On every path a --nats URL with white space at either end, or one nats.go would not read as
// written, is refused before anything connects, with a fixed line that prints no part of the URL
// (writerhold.HubFlags.RefusedNATSURL, which `envoy-infra hold` and `streams` run too). A connect
// that fails after it names the server without the URL's user info (bus.NATSURLWithoutUserinfo).
package buckets

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/infra/internal/flagerr"
	"github.com/sjawhar/envoy/infra/writerhold"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/holdrecord"
)

// The hold's commands of `envoy-infra buckets`, each in the hold's table: recreate and restore each
// their workflow's final command, and backup the first command of the recreate and restore
// workflows.
const (
	CommandRecreate = "buckets recreate"
	CommandRestore  = "buckets restore"
	CommandBackup   = "buckets backup"
)

// backupWorkflows are the holds a backup with no --hold prepares, by its --workflow.
var backupWorkflows = map[string]holdrecord.Workflow{
	"recreate": holdrecord.WorkflowBucketsRecreate,
	"restore":  holdrecord.WorkflowBucketsRestore,
}

// operatorEnvironment is the environment create connects with: the process's own, but for
// ENVOY_ALLOW_REMOTE_NATS, which it always answers "1". The command is the operator's, run from a
// workstation against the deployment's hub on another machine, which bus.Connect refuses unless
// that variable says the run means it (bus.AllowRemoteEnvVar); --nats names the hub explicitly.
func operatorEnvironment(name string) (string, bool) {
	if name == bus.AllowRemoteEnvVar {
		return "1", true
	}
	return os.LookupEnv(name)
}

// connectionName is create's NATS client name.
const connectionName = "envoy-infra-buckets"

// recreateRefusal is a recreate's answer with no --hold. Command writes it before it reads any
// other argument, so such a run connects to nothing, sends no request and deletes nothing, whatever
// its other arguments. No observation stands in for the hold, because no observation excludes a
// writer: a writer can connect, write and leave between two reads; the canonical auth.conf shows
// neither the grants each server has loaded nor the auth service's per-connection decisions; and a
// server-side writer (a stream source, a republish, a push consumer) needs no open connection.
const recreateRefusal = `envoy-infra buckets recreate: refused: recreate deletes no bucket outside the writer hold, envoy-infra hold.
No reading of pods, processes or connections proves that no writer runs, and a bucket deleted
under a writer loses every write it acknowledged. Nothing was read or changed.
To recreate a bucket, run it with --hold ID in the buckets-recreate hold that
envoy-infra buckets backup --workflow recreate --to DIR set, once that backup is done.
To make a bucket that is absent, run envoy-infra buckets create.
`

const usage = `usage: envoy-infra buckets create --nats URL [--inbox-prefix P] [--bucket NAME]... [--replicas N]
       envoy-infra buckets recreate --hold ID --reason R --bucket NAME... [options]
       envoy-infra buckets restore [--hold ID] --reason R --from DIR --bucket NAME... [options]
       envoy-infra buckets backup (--workflow recreate|restore | --hold ID) --reason R --to DIR [options]

  create     make every copied bucket (or each --bucket) that is absent, at --replicas copies
             with its own configuration, with no writer proof and no hold: an absent bucket holds
             no write to lose. A bucket there at those copies with that configuration is present
             and left as it is (exit 0); one there with other copies or another configuration
             refuses the run, naming each difference, and nothing is created (exit 1)
  recreate   delete each --bucket and create it again, inside the buckets-recreate hold
             "buckets backup --workflow recreate" set (--hold ID), once that backup is done.
             With no --hold it is refused: it reads, connects to and deletes nothing (exit 1)
  restore    restore each --bucket from --from DIR, a backup's directory, inside a
             buckets-restore hold; the backup's manifest is validated first
  backup     snapshot each --bucket (default: every one) into --to DIR, inside a buckets-recreate or
             buckets-restore hold (--workflow recreate|restore, or --hold ID), as its first command

create's flags:
  --nats URL           the NATS server, as a user that may read and create the buckets' streams
                       (NATS_NKEY_SEED_FILE or NATS_NKEY_SEED in the environment, or the URL's
                       user info); a platform token in the environment or a service user in the
                       URL's user info is refused
  --inbox-prefix P     the prefix of the run's reply inboxes, which its user must subscribe
                       (default _INBOX., which a listener's user subscribes)
  --bucket NAME        a copied bucket to make, repeatable (default: every one)
  --replicas N         the copies a bucket is created with, 1 to 5 (default ENVOY_NATS_REPLICAS, else 1)

create sends a request its user's grant refuses again every 5s, for up to 180s from its start, since
a grant just applied reaches a hub at its next reload; then the refusal fails the run.

The hold's commands, recreate, restore and backup: with no --hold, restore prepares and sets a hold
of its workflow itself, as envoy-infra hold set does; recreate is refused without --hold. With
--hold they run in that hold, setting it first when its hold set is not done. The hold stays set:
envoy-infra hold release --hold ID --reason R --nats URL... ends it.

  --hold ID            the hold to run in
  --reason R           why, as the hold records it
  --bucket NAME        a copied bucket to act on, repeatable (default: every one, for backup)
  --replicas N         the copies recreate makes a bucket with, 1 to 5 (default ENVOY_NATS_REPLICAS, else 1)
  --from DIR           restore's backup directory
  --to DIR             backup's directory; one that already holds a manifest.json is refused

The hold's flags, as envoy-infra hold takes them: --broker-url, --token-file, --verify-keys,
--signing-key-secret, --nats URL (repeatable), --probe-token-file,
--kube-namespace, --statefulset and --configmap.
`

// options are a run's flags.
type options struct {
	writerhold.HubFlags
	action, holdID, reason, from, to, workflow, inboxPrefix string
	buckets                                                 flagerr.StringList
	replicas                                                int
}

// Command runs `envoy-infra buckets` with args, the words after "buckets", on deps, and returns its
// exit code: 0 done, 1 refused or failed, 2 a usage error or an UNKNOWN reading. A real run's deps
// are writerhold.RealDeps(); this package's tests give their writerhold/holdtest stack's. create
// reads no deps: it connects to its --nats server itself. The hold's flags are required and checked
// whatever deps a run takes.
func Command(ctx context.Context, args []string, stdout, stderr io.Writer, deps writerhold.Deps) int {
	actions := []string{"create", "recreate", "restore", "backup"}
	if len(args) == 0 || !slices.Contains(actions, args[0]) {
		fmt.Fprint(stderr, usage)
		if len(args) > 0 && (args[0] == "-h" || args[0] == "-help" || args[0] == "--help") {
			return 0
		}
		return 2
	}
	if args[0] == "recreate" && !namesHold(args[1:]) {
		fmt.Fprint(stderr, recreateRefusal)
		return 1
	}
	o, code := parse(args, stderr)
	if code >= 0 {
		return code
	}
	if o.HubFlags.RefusedNATSURL(stderr, "envoy-infra buckets") {
		return 1
	}
	if o.action == "create" {
		return createCommand(ctx, stdout, stderr, o)
	}
	return writerhold.ExitCode(stderr, "envoy-infra buckets "+o.action, run(ctx, o, stdout, deps))
}

// namesHold reports whether args, the words after "recreate", give --hold, in any of the flag
// package's spellings (-hold or --hold, its value next or after =), before a "--" that ends the
// flags. It reads no other word.
func namesHold(args []string) bool {
	for _, arg := range args {
		if arg == "--" {
			return false
		}
		if arg == "-hold" || arg == "--hold" || strings.HasPrefix(arg, "-hold=") || strings.HasPrefix(arg, "--hold=") {
			return true
		}
	}
	return false
}

// parse reads args into options, or answers the exit code of a usage error or of --help. create
// takes its own flags and no flag of the hold; the hold's commands take the hold's.
func parse(args []string, stderr io.Writer) (options, int) {
	o := options{action: args[0]}
	flags := flag.NewFlagSet("envoy-infra buckets "+o.action, flag.ContinueOnError)
	if o.action == "create" {
		flags.Var((*flagerr.StringList)(&o.NATS), "nats", "the NATS server")
		flags.StringVar(&o.inboxPrefix, "inbox-prefix", nats.InboxPrefix, "the prefix of the run's reply inboxes")
	} else {
		o.HubFlags.Register(flags)
		flags.StringVar(&o.holdID, "hold", "", "the hold to run in")
		flags.StringVar(&o.reason, "reason", "", "why, as the hold records it")
		flags.StringVar(&o.from, "from", "", "restore's backup directory")
		flags.StringVar(&o.to, "to", "", "backup's directory")
		flags.StringVar(&o.workflow, "workflow", "", "backup's hold, with no --hold: recreate or restore")
	}
	flags.Var(&o.buckets, "bucket", "a copied bucket")
	flags.IntVar(&o.replicas, "replicas", 0, "the copies a bucket is created with")
	if code := flagerr.Parse(flags, args[1:], "buckets", usage, stderr); code >= 0 {
		return o, code
	}
	var given []string
	replicasSet := false
	flags.Visit(func(set *flag.Flag) {
		given = append(given, set.Name)
		replicasSet = replicasSet || set.Name == "replicas"
	})
	for _, bucket := range o.buckets {
		if _, ok := bus.CopiedBucketConfig(bucket, 1); !ok {
			fmt.Fprintf(stderr, "envoy-infra buckets: %s is no bucket a listener copies (%s)\n", bucket, strings.Join(bus.CopiedBuckets(), ", "))
			return o, 2
		}
	}
	// A bucket named twice is one bucket: it is read, logged and changed once.
	named := map[string]bool{}
	o.buckets = slices.DeleteFunc(o.buckets, func(bucket string) bool {
		again := named[bucket]
		named[bucket] = true
		return again
	})
	if problem := o.usageProblem(given); problem != "" {
		fmt.Fprintf(stderr, "envoy-infra buckets %s: %s\n%s", o.action, problem, usage)
		return o, 2
	}
	if len(o.buckets) == 0 {
		o.buckets = bus.CopiedBuckets()
	}
	// The deployment's replica count: --replicas, or else ENVOY_NATS_REPLICAS read as every program
	// of the deployment reads it (bus.ParseNATSReplicas). Either outside 1 to bus.MaxReplicas is a
	// usage error, before anything connects.
	if replicasSet {
		if o.replicas < 1 || o.replicas > bus.MaxReplicas {
			fmt.Fprintf(stderr, "envoy-infra buckets: --replicas %d is no replica count: want a whole number of copies from 1 to %d\n", o.replicas, bus.MaxReplicas)
			return o, 2
		}
	} else {
		var err error
		if o.replicas, err = bus.ParseNATSReplicas(os.Getenv(bus.ReplicasEnvVar)); err != nil {
			fmt.Fprintf(stderr, "envoy-infra buckets: %v\n", err)
			return o, 2
		}
	}
	return o, -1
}

// usageProblem is what the flags given lack or misuse for the run's action, or "".
func (o options) usageProblem(given []string) string {
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	if o.action == "create" {
		if len(o.NATS) != 1 {
			add("create needs one --nats, the server")
		}
		if _, ok := inboxOption(o.inboxPrefix); !ok {
			add("--inbox-prefix is no inbox prefix: want one or more subject tokens joined by dots, such as %s, with no wildcard and no white space", nats.InboxPrefix)
		}
		return strings.Join(problems, "; ")
	}
	need := func(name, value string) {
		if value == "" {
			add("--%s is required", name)
		}
	}
	problems = append(problems, o.HubFlags.Problems(o.holdID)...)
	need("reason", o.reason)
	// Every flag the word does not read is refused, as every other flag is: --workflow is backup's
	// alone, and --replicas, the copies a bucket is made with, recreate's.
	if o.action != "backup" && o.workflow != "" {
		add("--workflow is backup's")
	}
	if (o.action == "restore" || o.action == "backup") && slices.Contains(given, "replicas") {
		add("--replicas is create's and recreate's")
	}
	switch o.action {
	case "backup":
		need("to", o.to)
		if o.from != "" {
			add("--from is restore's")
		}
		if o.holdID == "" {
			if _, ok := backupWorkflows[o.workflow]; !ok {
				add("--workflow recreate or restore is required with no --hold: a backup is the first command of a buckets-recreate or buckets-restore hold")
			}
		} else if o.workflow != "" {
			add("--workflow is not taken with --hold: the hold's workflow is in its record")
		}
		return strings.Join(problems, "; ")
	case "recreate":
		if len(o.buckets) == 0 {
			add("recreate needs each --bucket it deletes")
		}
		// namesHold let the run past recreateRefusal on --hold's spelling alone; an empty value
		// (--hold= or --hold "") would set a new hold, which RunHeld then refuses to run the
		// recreate in, leaving the hub held. A recreate deletes each bucket, so the hold's table
		// admits it only after a done backup of its hold: it runs in the hold `buckets backup
		// --workflow recreate` set.
		if o.holdID == "" {
			add("recreate needs --hold, the buckets-recreate hold whose `buckets backup --workflow recreate --to DIR` is done")
		}
	case "restore":
		need("from", o.from)
		if len(o.buckets) == 0 {
			add("restore needs each --bucket it restores")
		}
	}
	if o.to != "" {
		add("--to is backup's")
	}
	if o.action != "restore" && o.from != "" {
		add("--from is restore's")
	}
	return strings.Join(problems, "; ")
}

// run runs a held command: recreate, restore or backup.
func run(ctx context.Context, o options, stdout io.Writer, deps writerhold.Deps) error {
	var manifest *Manifest
	if o.action == "restore" {
		// The archive is validated before the hold's preflight, so a hold is set only for a
		// restore whose archive is whole.
		m, err := ReadManifest(o.from, o.buckets)
		if err != nil {
			return err
		}
		manifest = m
	}
	op, err := deps.Operator(ctx, o.HubFlags)
	if err != nil {
		return err
	}
	// records is opened after the switch; the recreate's change reads it, by then set, when RunHeld
	// runs it.
	var records *holdrecord.Client
	c := writerhold.HeldCommand{
		HoldID: o.holdID,
		Reason: o.reason,
		Absent: streams(o.buckets),
		Inputs: map[string]string{},
	}
	for _, bucket := range o.buckets {
		c.Inputs["bucket."+bucket] = bucket
	}
	switch o.action {
	case "recreate":
		c.Workflow, c.Command = holdrecord.WorkflowBucketsRecreate, CommandRecreate
		c.Change = func(ctx context.Context, nc *nats.Conn, holdID string) (map[string]writerhold.Change, map[string]string, error) {
			// Before any delete: every bucket named must be in the hold's backup.
			d, _, err := records.Journal(ctx, holdID)
			if err != nil {
				return nil, nil, err
			}
			if err := backupCovers(d, o.buckets); err != nil {
				return nil, nil, err
			}
			return recreate(ctx, nc, stdout, o.buckets, o.replicas, op.RestartLimit)
		}
	case "restore":
		c.Workflow, c.Command = holdrecord.WorkflowBucketsRestore, CommandRestore
		for _, bucket := range o.buckets {
			c.Inputs["sha256."+bucket] = manifest.Buckets[bucket].SHA256
		}
		c.Change = func(ctx context.Context, nc *nats.Conn, _ string) (map[string]writerhold.Change, map[string]string, error) {
			return restoreAll(ctx, nc, stdout, o.from, manifest, o.buckets, op.RestartLimit)
		}
	case "backup":
		// The backup is the first command of the buckets-recreate and buckets-restore workflows: a
		// snapshot names its deliver subject, which the server publishes to with no check of the
		// requester's publish rights, so no snapshot runs outside a hold. It writes only the archive,
		// and a failure leaves the hub unchanged. With --hold it runs in that hold's own workflow.
		c.Command, c.Absent = CommandBackup, nil
		if o.holdID == "" {
			c.Workflow = backupWorkflows[o.workflow]
		}
		c.Change = func(ctx context.Context, nc *nats.Conn, _ string) (map[string]writerhold.Change, map[string]string, error) {
			outputs, err := Backup(ctx, nc, o.to, o.buckets, stdout)
			return nil, outputs, err
		}
	}
	records, err = deps.Records(ctx, o.HubFlags, true)
	if err != nil {
		return err
	}
	_, err = writerhold.RunHeld(ctx, records, op, c, stdout)
	return err
}

// streams are buckets' streams.
func streams(buckets []string) []string {
	out := make([]string, len(buckets))
	for i, bucket := range buckets {
		out[i] = "KV_" + bucket
	}
	return out
}

// recreate deletes each of buckets and creates it again, the create made again within bound while
// JetStream cannot place it (writerhold.RetryPlacement). A rerun after a delete finds the bucket
// missing and creates it. A failure is a *writerhold.Left naming what the command left: each
// bucket recreated before it, and the failing one deleted or possibly deleted.
func recreate(ctx context.Context, nc *nats.Conn, stdout io.Writer, buckets []string, replicas int, bound time.Duration) (map[string]writerhold.Change, map[string]string, error) {
	js, err := nc.JetStream(nats.Context(ctx))
	if err != nil {
		return nil, nil, err
	}
	changes, outputs := map[string]writerhold.Change{}, map[string]string{}
	var left []string
	failed := func(what string, err error) (map[string]writerhold.Change, map[string]string, error) {
		return nil, nil, &writerhold.Left{What: strings.Join(append(left, what), ", "), Err: err}
	}
	for _, bucket := range buckets {
		if err := js.DeleteStream("KV_"+bucket, nats.Context(ctx)); err != nil && !errors.Is(err, nats.ErrStreamNotFound) {
			return failed("KV_"+bucket+" possibly deleted", fmt.Errorf("delete %s: %w", bucket, err))
		}
		fmt.Fprintf(stdout, "deleted %s\n", bucket)
		if err := writerhold.RetryPlacement(ctx, bound, "create KV_"+bucket+" again", stdout, func() error {
			_, err := bus.CreateCopiedBucket(ctx, nc, js, bucket, replicas)
			return err
		}); err != nil {
			return failed("KV_"+bucket+" deleted and possibly not created again", fmt.Errorf("create %s again: %w", bucket, err))
		}
		fmt.Fprintf(stdout, "created %s (%d copies)\n", bucket, replicas)
		left = append(left, "KV_"+bucket+" recreated")
		changes["KV_"+bucket] = writerhold.Change{Kind: writerhold.ChangeRecreated}
		outputs["bucket."+bucket] = "recreated"
	}
	return changes, outputs, nil
}

// inboxOption is the connection option the prefix --inbox-prefix names, or false when prefix is
// no inbox prefix: none for nats.go's own _INBOX. (written with or without its final dot), which a
// listener's user subscribes (_INBOX.>), and bus.WithInboxPrefix for any other, such as the
// operator's. A prefix is one or more subject tokens joined by dots, with no wildcard and no white
// space.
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

// createCommand is create: it connects to its one --nats server as the user the environment names
// (NATS_NKEY_SEED_FILE or NATS_NKEY_SEED), or the user the URL's user info names, its replies
// under the prefix --inbox-prefix names (inboxOption), and makes each of o.buckets that is absent
// (createBuckets) until ctx ends, which main makes an interrupt or SIGTERM do.
//
// A service's credential refuses the run before it connects: a platform token in the environment
// (the service variables bus.WithEnvironment presents one from), or a --nats URL whose user info
// names a service's user with a password, which nats.go sends in its CONNECT in place of the
// environment's credential (bus.ServiceCredentialSources). Under a hold the auth service answers
// the operator's token with the held grant, which holds the copied buckets' create, so a run with
// it would make a bucket outside the hold's journal and postcheck. Without one a run connects by a
// static user's seed, by the URL's user info when that names no service's user, or with no
// credential. A held hub has no static user but the auth service's own (hold set's render check
// refuses any other, and CheckReload stops the hold at the proof or report that reads a later
// reload), so the hub refuses a seed's connect itself; and a URL user it lists no static user for
// goes to the auth service, which admits no user that is not a service's (natscallout.Decide
// refuses it as no credential), so the hub refuses that connect too.
//
// The connection logs no line for the server's refusal of a publish
// (bus.WithPublishRefusalsUnlogged): each refused request answers that refusal, and the run sends
// it again for up to refusalWait and says so once (untilGranted), so a line of the connection's
// own would only repeat it.
func createCommand(ctx context.Context, stdout, stderr io.Writer, o options) int {
	natsURL := o.NATS[0]
	variables, positions := bus.ServiceCredentialSources(operatorEnvironment, o.NATS)
	var presents []string
	if len(variables) > 0 {
		presents = append(presents, "the environment sets "+strings.Join(variables, " and "))
	}
	if len(positions) > 0 {
		presents = append(presents, "the user info of --nats "+bus.NATSURLWithoutUserinfo(natsURL)+" names a service user")
	}
	if len(presents) > 0 {
		fmt.Fprintf(stderr, "envoy-infra buckets create: refused: %s, through which the run would present a platform token: create connects by a static user's seed (NATS_NKEY_SEED_FILE or NATS_NKEY_SEED), by a --nats user that is no service's, or with no credential, and under a hold the auth service answers the operator's token with the held grant, which holds the copied buckets' create, so the run would make a bucket outside the hold's journal and postcheck; remove it\n", strings.Join(presents, ", and "))
		return 1
	}
	inbox, _ := inboxOption(o.inboxPrefix)
	nc := connect(stderr, natsURL, append([]bus.ConnectOption{bus.WithName(connectionName), bus.WithEnvironment(operatorEnvironment), bus.WithPublishRefusalsUnlogged()}, inbox...)...)
	if nc == nil {
		return 1
	}
	defer nc.Close()
	return createBuckets(ctx, stdout, stderr, nc.Conn, nc.JS(), o.buckets, o.replicas)
}

// createBuckets reads each of buckets' streams (STREAM.INFO KV_<bucket>) and judges each against its
// own stream at replicas copies (judgeBucket):
//
//   - a bucket the server reports missing is absent, and is made below;
//   - one that matches is present: it is left as it is, and the run says so;
//   - one that differs refuses the run before anything is created, naming each difference: a bucket
//     there at other copies most often says the copies asked for are not the deployment's, and the
//     absent buckets would be made at those copies too;
//   - a read answering anything but "not found" fails the run, and nothing is created.
//
// It then makes each absent bucket with no writer proof, through bus.CreateMissingCopiedBucket,
// which creates only a bucket the server does not hold, sends a lookup or create the server left
// unanswered again, and opens, raises and updates no bucket it finds there: a create the server
// answers "stream name already in use" is answered so, with no read or update of that stream
// after it, whatever the server reports for the stream, so the run sends no STREAM.UPDATE on any
// server version. When the lookup finds the bucket or the create finds the stream already there
// (bus.ErrBucketExists), the run compares the current configuration: it uses the stream info in a
// successful clustered create reply without did_create, or reads the stream again if the reply did
// not include it (judgeMadeBucket).
// Another client made the bucket unless this run lost an earlier create answer
// (bus.ErrStreamCreateSent). A clustered answer with did_create confirms this run made the
// bucket. A standalone server answers equal creates alike, so the run qualifies the created line.
//
// The server's version decides the stream a create makes (bus.CopiedBucketStreamConfig: its
// discard policy, new from nats-server 2.7.2 on), so it is read once, before the first read, and a
// connection that reports none - ConnectedServerVersion answers "" while it is not connected -
// refuses the run with its own line and reads nothing (bus.ServerVersion): nats.go and the bus read
// "" as a server too old for a bucket, and every present bucket would be judged against a stream
// made for such a server, discard old, and refused naming its discard policy as a difference. The
// create reads the version twice more where nats.go does (bus's addBucketStream), each before any
// send: before it sends anything, and after the account's info, for the discard policy. No version
// at either answers bus.ErrNoServerVersion and the create sends no STREAM.CREATE there, where the
// second read would have made a stream of discard old. A create that fails while the connection
// reports no version is refused with the same line, which says the bucket is not created, or, when
// a send of this create did go out and its answer was lost (bus.ErrStreamCreateSent), that the
// bucket may be there.
//
// A read or a create the server refuses under the connection's grant is sent again until
// refusalWait has passed since the run began (untilGranted). Once ctx has ended the run stops where
// it is, starts no create after it and fails naming ctx's cause (stopped): every read and wait ends
// with ctx, the check before each create reads it, and the create sends no request once it has
// ended. A create it had already sent when ctx ended is not called back, and lands: the line says
// so.
func createBuckets(ctx context.Context, stdout, stderr io.Writer, conn *nats.Conn, js nats.JetStreamContext, buckets []string, replicas int) int {
	deadline := time.Now().Add(refusalWait)
	version, err := bus.ServerVersion(conn)
	if err != nil {
		return noServerVersion(stderr, "nothing is read or created")
	}
	var absent, differ []string
	for _, bucket := range buckets {
		missing, differences, err := judgeBucket(ctx, stderr, deadline, conn, version, bucket, replicas)
		switch {
		case ctx.Err() != nil:
			return stopped(ctx, stderr)
		case err != nil:
			fmt.Fprintf(stderr, "envoy-infra buckets: %v\n", err)
			return 1
		case missing:
			absent = append(absent, bucket)
		case len(differences) > 0:
			differ = append(differ, fmt.Sprintf("KV_%s: %s", bucket, strings.Join(differences, "; ")))
		}
	}
	if len(differ) > 0 {
		fmt.Fprintf(stderr, "envoy-infra buckets create: refused: a bucket named is there with other copies or another configuration than its own at %d copies, and is left as it is; nothing is created\n", replicas)
		for _, line := range differ {
			fmt.Fprintf(stderr, "  differs: %s\n", line)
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
	// Once a create has begun, a line that cannot be written must not strand the creates after it:
	// the failure is kept for the run's exit (printResult), and the lines after it are dropped.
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
		kv, err := untilGranted(ctx, stderr, deadline, "create KV_"+bucket, func() (bus.KeyValue, error) {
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
		// A connection that drops during the create reports no server version, which the create
		// classifies (bus.ErrNoServerVersion) at whichever read met it, so the run says what happened
		// without reading the connection again, which could report a version a later reconnect
		// restored. What the hub may hold is the create's own answer: a STREAM.CREATE the server
		// left unanswered is sent again, and the send after it can end at its first version read,
		// having sent nothing, while the first send still lands. The bus marks such an error
		// (bus.ErrStreamCreateSent), so the line says the bucket may be there rather than that it
		// is not created.
		if errors.Is(err, bus.ErrNoServerVersion) {
			if errors.Is(err, bus.ErrStreamCreateSent) {
				return noServerVersion(stderr, "KV_"+bucket+" may have been created: a create of it was sent and its answer was never read")
			}
			return noServerVersion(stderr, "KV_"+bucket+" is not created")
		}
		if !errors.Is(err, bus.ErrBucketExists) {
			fmt.Fprintf(stderr, "envoy-infra buckets: create %s: %v\n", bucket, err)
			return 1
		}
		// A cluster's answer without did_create shows only that the stream was there. Where this
		// run sent an earlier create whose answer it never read (bus.ErrStreamCreateSent), that
		// create may be the one that made it, so no line names another client as the maker.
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
			missing, differences, readErr = judgeMadeBucket(ctx, stderr, deadline, conn, version, bucket, replicas)
		}
		switch {
		case ctx.Err() != nil:
			return stopped(ctx, stderr)
		case readErr != nil:
			fmt.Fprintf(stderr, "envoy-infra buckets create: KV_%s %s (%v), and %s: %v\n", bucket, maker, err, readFailure, readErr)
			return 1
		case missing:
			fmt.Fprintf(stderr, "envoy-infra buckets create: KV_%s %s (%v), and the read again reports it missing\n", bucket, maker, err)
			return 1
		case len(differences) > 0:
			fmt.Fprintf(stderr, "envoy-infra buckets create: refused: KV_%s %s (%v), with other copies or another configuration than its own at %d copies, and is left as it is\n", bucket, maker, err, replicas)
			fmt.Fprintf(stderr, "  differs: KV_%s: %s\n", bucket, strings.Join(differences, "; "))
			return 1
		}
		printed(fmt.Fprintf(stdout, "%s present at %d copies with its own configuration%s: left as it is\n", bucket, replicas, made))
	}
	return printResult(stderr, printErr)
}

// noServerVersion refuses a create whose connection reports no server version where the version
// chooses the stream a bucket is judged against or created as (bus.ServerVersion), saying what the
// run left undone: a bucket a line above says was created stays.
func noServerVersion(stderr io.Writer, undone string) int {
	fmt.Fprintf(stderr, "envoy-infra buckets create: refused: the connection reports no server version, as one that is not connected does, and each bucket is judged against the stream its create makes on the hub's version; %s: run create again\n", undone)
	return 1
}

// printResult is the exit of a run whose output is err's: 1, saying so on stderr, when its output
// could not be written, so a caller that reads the output never takes a cut-off run for a whole one.
func printResult(stderr io.Writer, err error) int {
	if err != nil {
		fmt.Fprintf(stderr, "envoy-infra buckets: could not print its result: %v\n", err)
		return 1
	}
	return 0
}

// stopped fails a create whose ctx has ended, naming ctx's cause: main ends ctx on an interrupt or
// SIGTERM, whose cause names the signal. The run starts no create after it. A create it had sent
// before - the create of the bucket it was on, whose answer it stops waiting for - still reaches
// the hub and lands, so the line says so and that create run again reads what the hub holds. A
// bucket a line above says was created stays.
func stopped(ctx context.Context, stderr io.Writer) int {
	fmt.Fprintf(stderr, "envoy-infra buckets create: stopped: %v; it starts no create after this, but one it had sent may still land: run create again to see what the hub holds\n", context.Cause(ctx))
	return 1
}

// refusalWait and refusalRetry bound create's requests the server refuses under the connection's
// grant (bus.ErrPublishDenied, which the bus names as soon as the server reports the refusal). A
// grant just applied reaches a hub only when the hub's configuration reloader has reloaded its
// auth.conf, which the apply that made the grant cannot see, so a run right after that apply, such
// as a Job the same apply starts, can be refused for a while. A refused request changes nothing, so
// it is sent again every refusalRetry until refusalWait has passed since the run began, and only
// then fails the run. A test lowers both.
var (
	refusalWait  = 180 * time.Second
	refusalRetry = 5 * time.Second
)

// untilGranted is send's answer, sent again every refusalRetry while the server refuses it under the
// connection's grant, another send fits before deadline and ctx has not ended. Its first refusal is
// logged on stderr, naming what and the refusal, and no later one is: the connection logs none of
// them either (createCommand). A wait between two sends ends when ctx does, and the answer is then
// ctx's error, with no send after it.
func untilGranted[T any](ctx context.Context, stderr io.Writer, deadline time.Time, what string, send func() (T, error)) (T, error) {
	for logged := false; ; logged = true {
		value, err := send()
		if ctx.Err() != nil || !errors.Is(err, bus.ErrPublishDenied) || !time.Now().Add(refusalRetry).Before(deadline) {
			return value, err
		}
		if !logged {
			fmt.Fprintf(stderr, "envoy-infra buckets: %s: refused under this user's grant, sent again every %s for up to %s from the start, since a grant just applied reaches the hub at its next reload: %v\n", what, refusalRetry, refusalWait, err)
		}
		select {
		case <-ctx.Done():
			return value, ctx.Err()
		case <-time.After(refusalRetry):
		}
	}
}

// judgeBucket reads bucket's stream and reports whether the server holds it, and when it does, each
// way it differs from the stream the bucket's create makes at replicas copies on a server reporting
// version: bus.CopiedBucketStreamConfig, the configuration the listeners' bus declares for the
// bucket made into its stream as nats.go makes it (bucketDifferences). Both are compared as the
// server answers a stream's configuration, every field of it: the read is bus.ServedStreamConfig,
// and the create's stream is read the same way (asServed). A read the server refuses under the
// connection's grant is sent again until deadline (untilGranted). A read answering anything else
// but "not found" is an error naming the bucket. Each read ends with ctx, and at the bus's request
// bound (bus.RequestTimeout) within it.
func judgeBucket(ctx context.Context, stderr io.Writer, deadline time.Time, conn *nats.Conn, version, bucket string, replicas int) (missing bool, differences []string, err error) {
	have, err := untilGranted(ctx, stderr, deadline, "read KV_"+bucket, func() (jetstream.StreamConfig, error) {
		read, cancel := context.WithTimeout(ctx, bus.RequestTimeout)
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

// asServed is stream, a configuration nats.go's legacy API sends, as the server answers it: the
// JSON nats.go sends for it, read into jetstream.StreamConfig. Each field the legacy type does not
// hold is then its zero value, as it is on a stream that create made, since create sends none of
// them.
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

// appliedRetry is how often judgeMadeBucket reads a bucket again while the member answering
// reports it missing.
const appliedRetry = 100 * time.Millisecond

// judgeMadeBucket is judgeBucket for a bucket the create found already there (bus.ErrBucketExists).
// A cluster answers a create from its metadata group, and the member that answers a read of the
// stream reports it missing until it has applied the stream (nats-server 2.15.1's
// jsStreamInfoRequest, where a new group's preferred member answers from the streams it holds), so
// a read that reports the bucket missing is sent again every appliedRetry until deadline, the
// run's bound on a refused read, or until ctx ends. A bucket still missing then is reported missing.
func judgeMadeBucket(ctx context.Context, stderr io.Writer, deadline time.Time, conn *nats.Conn, version, bucket string, replicas int) (missing bool, differences []string, err error) {
	for {
		missing, differences, err = judgeBucket(ctx, stderr, deadline, conn, version, bucket, replicas)
		if err != nil || !missing || !time.Now().Add(appliedRetry).Before(deadline) {
			return missing, differences, err
		}
		select {
		case <-ctx.Done():
			return missing, differences, err
		case <-time.After(appliedRetry):
		}
	}
}

// bucketDifferences names each way have, the stream of bucket the server holds, differs from want,
// the stream its create makes (bus.CopiedBucketStreamConfig, a copy of nats.go@v1.55.0
// kv.go:437-523, CreateKeyValue), both as the server answers a stream's configuration
// (judgeBucket). It compares every field of that configuration, so a field that no one listed
// still refuses a bucket: a sealed stream takes no write, another retention deletes a value once
// it is consumed, a cap on its messages refuses writes once full, and a stream that persists its
// writes asynchronously can lose one it acknowledged. Two values are left out, each because it is
// not the bucket's own configuration: the session bucket's maximum age, which the listeners set on
// the running bucket from ENVOY_SESSION_MAX_AGE (bus.SetKeyValueMaxAge, internal/session), so a
// deployment that sets that variable holds the bucket at another age than the one it was made
// with; and the metadata nats-server writes on every stream itself (serverMetadataPrefix). A field
// differenceNames lists is named in its words, first and in that order; any other is named by its
// JSON name.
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

// differenceNames are the words a difference names the fields an operator meets most by, in the
// order bucketDifferences names them.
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

// serverMetadataPrefix begins each metadata key nats-server writes on a stream itself, such as the
// API level a stream needs (_nats.req.level); no create of a bucket writes one.
const serverMetadataPrefix = "_nats."

// withoutServerMetadata is metadata without the keys nats-server writes itself.
func withoutServerMetadata(metadata map[string]string) map[string]string {
	kept := map[string]string{}
	for key, value := range metadata {
		if !strings.HasPrefix(key, serverMetadataPrefix) {
			kept[key] = value
		}
	}
	return kept
}

// sameField reports whether have and want, one field of two stream configurations, are the same:
// equal, or both an empty list or map, since a configuration the server answers and one built
// here spell no subjects or no sources either way.
func sameField(have, want reflect.Value) bool {
	switch have.Kind() {
	case reflect.Slice, reflect.Map:
		if have.Len() == 0 && want.Len() == 0 {
			return true
		}
	}
	return reflect.DeepEqual(have.Interface(), want.Interface())
}

// shownField is one field of a stream configuration as a difference names it.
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

// listed is subjects as a difference names them: joined by commas, or "none".
func listed(subjects []string) string {
	if len(subjects) == 0 {
		return "none"
	}
	return strings.Join(subjects, ",")
}

// sourcesNamed is the streams a mirror or sources name, as a difference names them: each stream's
// name, joined by commas, or "none".
func sourcesNamed(sources ...*jetstream.StreamSource) string {
	var names []string
	for _, source := range sources {
		if source != nil {
			names = append(names, source.Name)
		}
	}
	return listed(names)
}

// republished is a stream's republish as a difference names it: the subjects it republishes and
// where to, or "none".
func republished(republish *jetstream.RePublish) string {
	if republish == nil {
		return "none"
	}
	if republish.HeadersOnly {
		return republish.Source + " to " + republish.Destination + " (headers only)"
	}
	return republish.Source + " to " + republish.Destination
}

// unreadableURL is the fixed line connect prints for a --nats URL nats.go would not read as written,
// which names no part of the URL, not even the host: such a URL can hold credential text there.
const unreadableURL = "envoy-infra buckets: connect: the --nats URL does not parse as user info and a server, so no part of it is printed: percent-encode every character of its user and its password but letters, digits and `-._~` (`/`, `?`, `#`, `@` and `:` among them)"

// connect is create's connect to natsURL, or nil once it has written why there is none. Command has
// already refused a URL with white space at either end or one whose user info a parse does not
// read where it is written (writerhold.HubFlags.RefusedNATSURL). bus.Connect refuses, before any
// dial, a URL nats.go would not read as written (bus.ErrUnreadableNATSURL), which prints
// unreadableURL, since the server line below would name what the parse read as the host. Any other
// failure names the server without the URL's user info (bus.NATSURLWithoutUserinfo) and the error,
// which then quotes no URL.
func connect(stderr io.Writer, natsURL string, options ...bus.ConnectOption) *bus.Client {
	nc, err := bus.Connect([]string{natsURL}, options...)
	switch {
	case errors.Is(err, bus.ErrUnreadableNATSURL):
		fmt.Fprintln(stderr, unreadableURL)
		return nil
	case err != nil:
		fmt.Fprintf(stderr, "envoy-infra buckets: connect to %s: %v\n", bus.NATSURLWithoutUserinfo(natsURL), err)
		return nil
	}
	return nc
}
