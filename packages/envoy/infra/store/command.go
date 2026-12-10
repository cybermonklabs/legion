package store

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nuid"

	"github.com/sjawhar/envoy/infra/internal/flagerr"
	"github.com/sjawhar/envoy/infra/writerhold"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

const usageText = `usage: envoy-infra store backup --servers <urls> (--token-file <path> | --seed-file <path>) --dest <bucket> [--dest <bucket>]... [--prefix <path>]
       envoy-infra store restore --servers <urls> (--token-file <path> | --seed-file <path>) --as topology --bucket <bucket> --object <name> --generation <n> [--replace-empty]
       envoy-infra store new-epoch --servers <urls> (--token-file <path> | --seed-file <path>) --as topology
       envoy-infra store restore --as operator [--hold <id>] --reason <why> --bucket <bucket> --object <name> --generation <n> [--replace-empty] <the hold's flags>
       envoy-infra store new-epoch --as operator [--hold <id>] --reason <why> <the hold's flags>
  backup snapshots every store the topology table marks for backup, as the backup service
    (natsgrant.Backup, inbox prefix _INBOX_envoy._backup), and uploads each store's archive to
    every --dest bucket under a new name, <prefix>/<UTC time>-<run id>/<store>.tar.gz, in one
    create that never replaces an object. For each upload Cloud Storage accepted it prints one
    JSON line: {"event":"envoy_store_backup_upload","store":...,"bucket":...,"object":...,
    "generation":"<decimal>"}. A refused upload prints none, the run goes on to the next, and the
    command exits 1. It composes, deletes, lists and reads no object.
  restore downloads the archive --bucket, --object and --generation name, as one upload line gives
    them, never the newest object, and restores its store with a new stream id
    (envoy_stream_id), printing one JSON line {"event":"envoy_store_restore",...}. It refuses a
    store that exists; with --replace-empty it first deletes one that holds no message and no
    consumer, and still refuses one that holds either (the delete needs the hold's operator).
    A restore JetStream cannot place yet (code 10005) is sent again within the hold's restart
    limit, 10 minutes.
  new-epoch stamps a new stream id on ENVOY_NOTIFICATIONS, keeping every other setting, after a
    recovery from a lost quorum, printing one JSON line {"event":"envoy_store_new_epoch",...}.
  --as is the identity restore and new-epoch run as:
    topology, the synthetic topology user of the recovery rehearsal, whose hub runs no auth
      service and no writer hold (inbox prefix _INBOX_envoy._topology), on --servers;
    operator, the writer hold's operator, inside a store-recovery hold: with no --hold the command
      prepares and sets one, as envoy-infra hold set does, and with --hold it runs in that hold,
      setting it first when its hold set is not done. Its intent, then its done or its stop, go
      to the hold's journal, and the hold stays set: envoy-infra hold release --hold <id> ends it.
      It reaches the hub as envoy-infra hold does, with the hold's flags, and connects as the
      operator (inbox prefix _INBOX_envoy._operator, named envoy-infra hold <build> selection-ttl).
      The archive's store must be one the table marks for backup and the hold protects.
  --servers is the hub's NATS URLs, comma-separated (backup, and --as topology).
  --token-file holds the service's token for the auth service (the CONNECT user service): with
    --as operator the operator's ServiceAccount token, which the hold's broker routes take too.
    --seed-file instead holds a static user's nkey seed (backup, and --as topology). Exactly one
    credential file is required.
  --hold is the hold to run in, and --reason why, as the hold records it (--as operator).
  The hold's flags, as envoy-infra hold takes them (--as operator): --broker-url, --token-file,
  --verify-keys, --signing-key-secret, --nats URL (repeatable), --probe-token-file (with no
  --hold), --kube-namespace, --statefulset and --configmap.
  --dest is a destination bucket's name, repeatable; backup requires at least one.
  --prefix begins every object name backup writes, envoy-store when unset.
  The archive's read and write use Google Application Default Credentials.
  --help prints this help.
  Exit codes: 0 done; 1 a refusal or a failed request, upload or restore; 2 usage, or with --as
  operator an UNKNOWN reading, which is never a pass.
`

// defaultPrefix begins every object name a backup with no --prefix writes.
const defaultPrefix = "envoy-store"

// The identities restore and new-epoch run as, by --as: the synthetic topology user of the
// recovery rehearsal (natsgrant.Topology, inbox prefix natsgrant.TopologyInbox), connected on
// --servers under the command's own client name, its grant writing no key of the session
// consumers' selection bucket; and the writer hold's operator, inside a store-recovery hold
// (runHeldRestore, runHeldNewEpoch), whose connection is the hold's own (writerhold.Deps.Operator,
// ConnectOperator in a real run) and presents the operator's one client name
// (operatorname.Name).
const (
	asTopology = "topology"
	asOperator = "operator"
)

// operatorRefuses are the flags --as operator does not take: the operator reaches the hub with the
// hold's --nats and its token, never a static user's seed.
var operatorRefuses = []string{"servers", "seed-file"}

// Command runs `envoy-infra store` with args, the words after "store", on deps, and returns its
// exit code. A real run's deps are RealDeps(writerhold.RealDeps()).
func Command(ctx context.Context, args []string, stdout, stderr io.Writer, deps Deps) int {
	word := ""
	if len(args) > 0 {
		word = args[0]
	}
	switch word {
	case "-h", "-help", "--help":
		fmt.Fprint(stderr, usageText)
		return 0
	case "backup", "restore", "new-epoch":
	default:
		// A seed pasted as a word must never be repeated in a usage error.
		fmt.Fprintln(stderr, "envoy-infra store: the subcommand is backup, restore or new-epoch")
		fmt.Fprint(stderr, usageText)
		return 2
	}
	program := "envoy-infra store " + word
	flags := flag.NewFlagSet(program, flag.ContinueOnError)
	flags.Usage = func() { fmt.Fprint(flags.Output(), usageText) }
	servers := flags.String("servers", "", "the hub's NATS URLs, comma-separated")
	seedFile := flags.String("seed-file", "", "a static user's nkey seed file")
	var dests flagerr.StringList
	var prefix, as, bucket, object, generation string
	var replaceEmpty bool
	var h held
	tokenFile := &h.hub.TokenFile
	switch word {
	case "backup":
		flags.StringVar(tokenFile, "token-file", "", "the service's token file")
		flags.Var(&dests, "dest", "a destination bucket, repeatable")
		flags.StringVar(&prefix, "prefix", defaultPrefix, "the object names' first part")
	case "restore", "new-epoch":
		// The hold's flags, --token-file among them: with --as topology it is the topology
		// service's token, and the hold's other flags are refused (holdOnly).
		h.hub.Register(flags)
		flags.StringVar(&h.holdID, "hold", "", "the hold to run in (--as operator)")
		flags.StringVar(&h.reason, "reason", "", "why, as the hold records it (--as operator)")
		flags.StringVar(&as, "as", "", "topology or operator")
		if word == "restore" {
			flags.StringVar(&bucket, "bucket", "", "the archive's bucket")
			flags.StringVar(&object, "object", "", "the archive's object")
			flags.StringVar(&generation, "generation", "", "the archive's generation")
			flags.BoolVar(&replaceEmpty, "replace-empty", false, "replace a store that holds no message and no consumer")
		}
	}
	if code := flagerr.Parse(flags, args[1:], word, usageText, stderr); code >= 0 {
		return code
	}
	var given []string
	flags.Visit(func(set *flag.Flag) { given = append(given, set.Name) })
	if problem := checkFlags(word, dests, prefix, as, bucket, object, generation); problem != "" {
		return usage(stderr, program, problem)
	}
	if as == asOperator {
		if problem := h.problems(given); problem != "" {
			return usage(stderr, program, problem)
		}
		if h.hub.RefusedNATSURL(stderr, program) {
			return 1
		}
		if word == "restore" {
			opts := RestoreOptions{Archive: ArchiveRef{Bucket: bucket, Object: object, Generation: generation}, ReplaceEmpty: replaceEmpty}
			return writerhold.ExitCode(stderr, program, runHeldRestore(ctx, h, opts, deps, stdout))
		}
		return writerhold.ExitCode(stderr, program, runHeldNewEpoch(ctx, h, deps, stdout))
	}
	if only := holdOnly(given); only != "" {
		return usage(stderr, program, "--"+only+" is the hold's operator's: it is taken with --as operator alone")
	}
	if (*tokenFile == "") == (*seedFile == "") {
		return usage(stderr, program, "exactly one of --token-file and --seed-file is required, not both or neither")
	}
	if *servers == "" {
		return usage(stderr, program, "--servers is required")
	}

	// A publish the grant refuses gets an asynchronous permissions error, not a JetStream reply.
	// End that request with its refusal rather than leaving it waiting for a reply.
	work, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	handler := nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
		if errors.Is(err, nats.ErrPermissionViolation) {
			cancel(err)
		}
	})
	var err error
	switch word {
	case "backup":
		err = runBackup(work, *servers, *tokenFile, *seedFile, handler, deps,
			BackupOptions{Destinations: dests, Prefix: prefix, Started: time.Now(), RunID: nuid.Next()}, stdout)
	case "restore":
		err = runRestore(work, *servers, *tokenFile, *seedFile, handler, deps,
			RestoreOptions{Archive: ArchiveRef{Bucket: bucket, Object: object, Generation: generation}, ReplaceEmpty: replaceEmpty}, stdout)
	case "new-epoch":
		err = runNewEpoch(work, *servers, *tokenFile, *seedFile, handler, stdout)
	}
	if err != nil {
		printErrors(stderr, program, requestError(work, err))
		return 1
	}
	return 0
}

// checkFlags is the problem with word's flags, "" when there is none: backup's destinations are
// bucket names, at least one, each once, and its prefix neither begins nor ends with a slash;
// restore names its archive whole, its generation a decimal number; restore and new-epoch name the
// identity they run as.
func checkFlags(word string, dests []string, prefix, as, bucket, object, generation string) string {
	switch word {
	case "backup":
		if len(dests) == 0 {
			return "--dest is required: name each destination bucket"
		}
		for i, dest := range dests {
			if !bucketName(dest) {
				return fmt.Sprintf("--dest %q is no bucket name: name the bucket alone, with no gs:// or path", dest)
			}
			if slices.Contains(dests[:i], dest) {
				return fmt.Sprintf("--dest %q is named twice", dest)
			}
		}
		if strings.HasPrefix(prefix, "/") || strings.HasSuffix(prefix, "/") {
			return "--prefix must neither begin nor end with a slash"
		}
	case "restore", "new-epoch":
		if as != asTopology && as != asOperator {
			return "--as must be topology or operator"
		}
		if word == "new-epoch" {
			return ""
		}
		switch {
		case !bucketName(bucket):
			return "--bucket must name the archive's bucket alone, as its upload line gives it"
		case object == "":
			return "--object is required, as the archive's upload line gives it"
		case !decimal(generation):
			return "--generation must be the archive's generation, a decimal number, as its upload line gives it"
		}
	}
	return ""
}

// problems are what the flags given lack or misuse for a run --as operator, "" for none: the
// hold's flags (writerhold.HubFlags.Problems, --probe-token-file with no --hold), --reason, and no
// flag of operatorRefuses.
func (h held) problems(given []string) string {
	problems := h.hub.Problems(h.holdID)
	if h.reason == "" {
		problems = append(problems, "--reason is required")
	}
	for _, name := range operatorRefuses {
		if slices.Contains(given, name) {
			problems = append(problems, "--"+name+" is not taken with --as operator: the operator reaches the hub with the hold's --nats and --token-file")
		}
	}
	return strings.Join(problems, "; ")
}

// holdOnly is the first of given that only a run --as operator takes, "" for none: the hold's
// flags but --token-file, --hold and --reason.
func holdOnly(given []string) string {
	for _, name := range append(writerhold.HubFlagNames(), "hold", "reason") {
		if name != "token-file" && slices.Contains(given, name) {
			return name
		}
	}
	return ""
}

// bucketName reports whether name can be a Cloud Storage bucket's name as the flags take one: not
// empty, and holding no slash, colon or white space, so a gs:// URL or an object path is refused.
func bucketName(name string) bool {
	return name != "" && !strings.ContainsAny(name, "/: \t\r\n")
}

// runBackup is backup: the archive writes through deps' Cloud Storage, NATS as the backup
// service.
func runBackup(ctx context.Context, servers, tokenFile, seedFile string, handler nats.Option, deps Deps, opts BackupOptions, stdout io.Writer) error {
	storage, err := deps.Storage(ctx, WriteScope)
	if err != nil {
		return err
	}
	conn, err := connect(servers, tokenFile, seedFile, "envoy-infra-store-backup", natsgrant.BackupInbox, handler)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer conn.Close()
	_, err = Backup(ctx, conn, storage, opts, stdout)
	return err
}

// runRestore is restore --as topology: the archive read through deps' Cloud Storage, NATS as the
// topology service.
func runRestore(ctx context.Context, servers, tokenFile, seedFile string, handler nats.Option, deps Deps, opts RestoreOptions, stdout io.Writer) error {
	storage, err := deps.Storage(ctx, ReadScope)
	if err != nil {
		return err
	}
	conn, err := connect(servers, tokenFile, seedFile, "envoy-infra-store-restore", natsgrant.TopologyInbox, handler)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer conn.Close()
	_, err = Restore(ctx, conn, storage, opts, stdout)
	return err
}

// runNewEpoch is new-epoch --as topology on the notification stream.
func runNewEpoch(ctx context.Context, servers, tokenFile, seedFile string, handler nats.Option, stdout io.Writer) error {
	conn, err := connect(servers, tokenFile, seedFile, "envoy-infra-store-new-epoch", natsgrant.TopologyInbox, handler)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer conn.Close()
	js, err := conn.JetStream()
	if err != nil {
		return err
	}
	epoch, err := NewEpoch(ctx, js, topology.Stream)
	if err != nil {
		return err
	}
	return printJSON(stdout, epoch)
}

// usage prints problem and the usage text, and is the exit code of a usage error.
func usage(stderr io.Writer, program, problem string) int {
	fmt.Fprintf(stderr, "%s: %s\n", program, problem)
	fmt.Fprint(stderr, usageText)
	return 2
}

// connect connects to servers once, as name, with inbox as its inbox prefix and no reconnect, on
// the credential its file holds, read once. File errors name the flag and system reason, never the
// path: a pasted token or seed may have been given where the path belongs. It is
// envoy-infra topology's connect with the identity's name and prefix.
func connect(servers, tokenFile, seedFile, name, inbox string, handler nats.Option) (*nats.Conn, error) {
	options := []nats.Option{nats.Name(name), nats.CustomInboxPrefix(inbox),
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

// requestError preserves the request's error and any asynchronous permission refusal that
// cancelled it, so a refused publish is not reported merely as context cancellation.
func requestError(ctx context.Context, err error) error {
	if errors.Is(err, context.Canceled) && !errors.Is(context.Cause(ctx), context.Canceled) {
		return errors.Join(err, context.Cause(ctx))
	}
	return err
}

// printErrors prints every joined error on its own line, each refused upload among them.
func printErrors(w io.Writer, program string, err error) {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, child := range joined.Unwrap() {
			printErrors(w, program, child)
		}
		return
	}
	fmt.Fprintf(w, "%s: %v\n", program, err)
}
