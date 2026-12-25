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
// create makes each absent bucket at the copies asked for, with every other setting of its row of
// the topology table (rowBucket), and never changes a bucket that is there. So it can run again: a
// bucket there at those copies with its row's configuration, its byte limit and the table's stamps
// not compared (bucketDifferences), is present and left as it is, and one there with other copies or
// another configuration refuses the run, naming each difference, before anything is created. That
// lets a provisioning step run on every start, such as the single-node compose file's buckets
// service, which `docker compose up` runs again while the listener it provisioned still serves, and
// a Job run on every apply.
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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/infra/internal/flagerr"
	"github.com/sjawhar/envoy/infra/writerhold"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/topology"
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

func operatorEnvironment(name string) (string, bool) {
	if name == bus.AllowRemoteEnvVar {
		return "1", true
	}
	return os.LookupEnv(name)
}

const connectionName = "envoy-infra-buckets"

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
             with its row of the topology table this build carries, at ENVOY_SESSION_MAX_AGE as the
             topology Job reads it, with no writer proof and no hold: an absent bucket holds no
             write to lose. A bucket there at those copies with its own configuration, its byte
             limit and the table's stamps not compared, is present and left as it is (exit 0); one
             there with other copies or another configuration refuses the run, naming each
             difference, and nothing is created (exit 1)
  recreate   delete each --bucket and create it again as create makes it, inside the
             buckets-recreate hold "buckets backup --workflow recreate" set (--hold ID), once that
             backup is done. With no --hold it is refused: it reads, connects to and deletes nothing
             (exit 1)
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
	// rows are the topology table create and recreate make a bucket from, at the deployment's
	// session age.
	rows []topology.Store
}

func Command(ctx context.Context, args []string, stdout, stderr io.Writer, deps writerhold.Deps) int {
	return command(ctx, productionWaits(clock.Real()), args, stdout, stderr, deps)
}

func command(ctx context.Context, w waits, args []string, stdout, stderr io.Writer, deps writerhold.Deps) int {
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
		return createCommand(ctx, w.clock, stdout, stderr, o)
	}
	return writerhold.ExitCode(stderr, "envoy-infra buckets "+o.action, run(ctx, w, o, stdout, deps))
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
	if o.action == "create" || o.action == "recreate" {
		sessionMaxAge, err := bus.ParseSessionMaxAge(os.Getenv(bus.SessionMaxAgeEnvVar))
		if err != nil {
			fmt.Fprintf(stderr, "envoy-infra buckets: %v\n", err)
			return o, 2
		}
		o.rows = topology.DeclaredFor(topology.Inputs{SessionMaxAge: sessionMaxAge})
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
func run(ctx context.Context, w waits, o options, stdout io.Writer, deps writerhold.Deps) error {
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
			return recreate(ctx, nc, stdout, o.buckets, o.replicas, o.rows, op.RestartLimit)
		}
	case "restore":
		c.Workflow, c.Command = holdrecord.WorkflowBucketsRestore, CommandRestore
		for _, bucket := range o.buckets {
			c.Inputs["sha256."+bucket] = manifest.Buckets[bucket].SHA256
		}
		c.Change = func(ctx context.Context, nc *nats.Conn, _ string) (map[string]writerhold.Change, map[string]string, error) {
			return restoreAll(ctx, w, nc, stdout, o.from, manifest, o.buckets, op.RestartLimit)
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

// recreate deletes each of buckets and creates it again as its row of rows (rowBucket) at replicas
// copies, the create made again within bound while JetStream cannot place it
// (writerhold.RetryPlacement). A rerun after a delete finds the bucket missing and creates it. A
// failure is a *writerhold.Left naming what the command left: each bucket recreated before it, and
// the failing one deleted or possibly deleted.
func recreate(ctx context.Context, nc *nats.Conn, stdout io.Writer, buckets []string, replicas int, rows []topology.Store, bound time.Duration) (map[string]writerhold.Change, map[string]string, error) {
	table, err := rowBuckets(rows, buckets, replicas)
	if err != nil {
		return nil, nil, err
	}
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
			_, err := bus.RecreateCopiedBucket(ctx, nc, js, table[bucket].config, table[bucket].metadata)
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

func createCommand(ctx context.Context, clk clock.Clock, stdout, stderr io.Writer, o options) int {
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
	nc := connect(stderr, natsURL, append([]bus.ConnectOption{bus.WithName(connectionName), bus.WithEnvironment(operatorEnvironment), bus.WithDialClock(clk), bus.WithPublishRefusalsUnlogged()}, inbox...)...)
	if nc == nil {
		return 1
	}
	defer nc.Close()
	return createBuckets(ctx, clk, stdout, stderr, nc.Conn, nc.JS(), o.buckets, o.replicas, o.rows)
}

// rowBucket is what create and recreate make a copied bucket with, and what create judges one that
// is there by: its row of the topology table, the configuration and stamps the topology Job's apply
// and check compare it with, so they find nothing to change on it. Only its copies are the run's own
// (--replicas), since a single server holds one and the row states a clustered hub's.
type rowBucket struct {
	config   nats.KeyValueConfig
	metadata map[string]string
}

func rowBuckets(rows []topology.Store, buckets []string, replicas int) (map[string]rowBucket, error) {
	table := make(map[string]rowBucket, len(buckets))
	for _, bucket := range buckets {
		i := slices.IndexFunc(rows, func(row topology.Store) bool { return row.Copied && row.Bucket != nil && row.Bucket.Bucket == bucket })
		if i < 0 {
			return nil, fmt.Errorf("no copied row of the topology table declares %s", bucket)
		}
		config := *rows[i].Bucket
		config.Replicas = replicas
		table[bucket] = rowBucket{config: config, metadata: rows[i].Config().Metadata}
	}
	return table, nil
}

func createBuckets(ctx context.Context, clk clock.Clock, stdout, stderr io.Writer, conn *nats.Conn, js nats.JetStreamContext, buckets []string, replicas int, rows []topology.Store) int {
	table, err := rowBuckets(rows, buckets, replicas)
	if err != nil {
		fmt.Fprintf(stderr, "envoy-infra buckets create: %v, so this build cannot make it; nothing is read or created\n", err)
		return 1
	}
	deadline := clk.Now().Add(refusalWait)
	version, err := bus.ServerVersion(conn)
	if err != nil {
		return noServerVersion(stderr, "nothing is read or created")
	}
	var absent, differ []string
	for _, bucket := range buckets {
		missing, differences, err := judgeBucket(ctx, clk, stderr, deadline, conn, version, table[bucket])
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
		kv, err := untilGranted(ctx, clk, stderr, deadline, "create KV_"+bucket, func() (bus.KeyValue, error) {
			return bus.CreateMissingCopiedBucket(ctx, conn, js, table[bucket].config, table[bucket].metadata)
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
			fmt.Fprintf(stderr, "envoy-infra buckets: create %s: %v\n", bucket, err)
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
				differences, readErr = compareBucketConfig(have, version, table[bucket])
			}
		} else {
			missing, differences, readErr = judgeMadeBucket(ctx, clk, stderr, deadline, conn, version, table[bucket])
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

func noServerVersion(stderr io.Writer, undone string) int {
	fmt.Fprintf(stderr, "envoy-infra buckets create: refused: the connection reports no server version, as one that is not connected does, and each bucket is judged against the stream its create makes on the hub's version; %s: run create again\n", undone)
	return 1
}

func printResult(stderr io.Writer, err error) int {
	if err != nil {
		fmt.Fprintf(stderr, "envoy-infra buckets: could not print its result: %v\n", err)
		return 1
	}
	return 0
}

func stopped(ctx context.Context, stderr io.Writer) int {
	fmt.Fprintf(stderr, "envoy-infra buckets create: stopped: %v; it starts no create after this, but one it had sent may still land: run create again to see what the hub holds\n", context.Cause(ctx))
	return 1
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
			fmt.Fprintf(stderr, "envoy-infra buckets: %s: refused under this user's grant, sent again every %s for up to %s from the start, since a grant just applied reaches the hub at its next reload: %v\n", what, refusalRetry, refusalWait, err)
		}
		if err := clk.Sleep(ctx, refusalRetry); err != nil {
			return value, err
		}
	}
}

func judgeBucket(ctx context.Context, clk clock.Clock, stderr io.Writer, deadline time.Time, conn *nats.Conn, version string, made rowBucket) (missing bool, differences []string, err error) {
	bucket := made.config.Bucket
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
	differences, err = compareBucketConfig(have, version, made)
	return false, differences, err
}

func compareBucketConfig(have jetstream.StreamConfig, version string, made rowBucket) ([]string, error) {
	bucket := made.config.Bucket
	stream, ok := bus.CreatedCopiedBucketStream(made.config, made.metadata, version)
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

func judgeMadeBucket(ctx context.Context, clk clock.Clock, stderr io.Writer, deadline time.Time, conn *nats.Conn, version string, made rowBucket) (missing bool, differences []string, err error) {
	for {
		missing, differences, err = judgeBucket(ctx, clk, stderr, deadline, conn, version, made)
		if err != nil || !missing || !clk.Now().Add(appliedRetry).Before(deadline) {
			return missing, differences, err
		}
		if clk.Sleep(ctx, appliedRetry) != nil {
			return missing, differences, err
		}
	}
}

// bucketDifferences compares a bucket that is there with the stream create would make of its row,
// its byte limit and the topology stamps left out: the topology Job's apply raises the one and sets
// the others, and a bucket an older create made holds neither, which a create run again must leave
// as it is.
func bucketDifferences(bucket string, have, want jetstream.StreamConfig) []string {
	if bucket == bus.SessionBucket {
		have.MaxAge = want.MaxAge
	}
	have.MaxBytes = want.MaxBytes
	have.Metadata, want.Metadata = comparedMetadata(have.Metadata), comparedMetadata(want.Metadata)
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

func comparedMetadata(metadata map[string]string) map[string]string {
	kept := map[string]string{}
	for key, value := range metadata {
		if !strings.HasPrefix(key, serverMetadataPrefix) && key != topology.VersionMetadataKey && key != topology.InputsMetadataKey {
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

const unreadableURL = "envoy-infra buckets: connect: the --nats URL does not parse as user info and a server, so no part of it is printed: percent-encode every character of its user and its password but letters, digits and `-._~` (`/`, `?`, `#`, `@` and `:` among them)"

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
