package streams

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/infra/internal/flagerr"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

// CheckUsage is `envoy-infra streams check`'s usage, which Command prints with a usage error and
// writerhold.StreamsCommand prints before the held words' usage.
const CheckUsage = `usage:
  envoy-infra streams check --nats-url <urls> (--token-file <file> | --nkey-seed-file <file>) [settings]

check runs as the measurement job: the token file holds the platform token the hub's auth service
admits it by (user service); a static hub's measurement user connects by its nkey seed instead.
streams update and streams census are the writer hold's held commands, registered with it, which
write the hold journal's entries; update makes every stream check reports missing or below its
copies. topology apply alone makes KV_envoy_webhook_handled, with --webhook-intake, and the stores
that wait for the hub's accounts: KV_envoy_session_records, KV_envoy_fanout and
KV_envoy_fanout_liveness. A hub without one of these four is clean: check does not report it missing,
and update does not make it. Exit: 0 clean, 1 a failure, 2 UNKNOWN or a usage error.
settings: --replicas (ENVOY_NATS_REPLICAS, default 1), --stream-max-bytes (ENVOY_STREAM_MAX_BYTES),
          --session-max-age (ENVOY_SESSION_MAX_AGE),
          --notifications-allow-msg-ttl (ENVOY_NOTIFICATIONS_ALLOW_MSG_TTL)`

// Command runs `envoy-infra streams check` with args, the words after check, and returns its exit
// code: the report's (Report.ExitCode), and 2 for a usage error. writerhold.StreamsCommand routes
// the words of `envoy-infra streams` and hands it check's alone. No word it cannot read as its own
// is echoed, since a seed may have been pasted there (internal/flagerr): its flags are parsed by
// flagerr.Parse, which names a stray word by its position, a flag value that holds a seed by its
// flag and an unknown flag not at all.
func Command(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	const program = "envoy-infra streams check"
	flags := flag.NewFlagSet(program, flag.ContinueOnError)
	natsURLs := flags.String("nats-url", "", "the hub's NATS URLs, comma-separated")
	tokenFile := flags.String("token-file", "", "the platform token the hub's auth service admits the measurement job by")
	seedFile := flags.String("nkey-seed-file", "", "a static hub's measurement user's nkey seed")
	replicas := flags.String("replicas", os.Getenv(bus.ReplicasEnvVar), "the deployment's replica count")
	maxBytes := flags.String("stream-max-bytes", os.Getenv(bus.StreamMaxBytesEnvVar), "the notification stream's byte limit")
	maxAge := flags.String("session-max-age", os.Getenv(bus.SessionMaxAgeEnvVar), "the session bucket's age")
	allowMsgTTL := flags.String("notifications-allow-msg-ttl", os.Getenv(bus.NotificationsAllowMsgTTLEnvVar), "whether the notification stream allows per-message TTL")
	if code := flagerr.Parse(flags, args, "streams", CheckUsage+"\n", stderr); code >= 0 {
		return code
	}
	usage := func(format string, a ...any) int {
		fmt.Fprintf(stderr, program+": "+format+"\n", a...)
		fmt.Fprintln(stderr, CheckUsage)
		return 2
	}
	settings, err := ReadSettings(*replicas, *maxBytes, *maxAge, *allowMsgTTL)
	if err != nil {
		return usage("%v", err)
	}
	switch {
	case *natsURLs == "":
		return usage("--nats-url is required")
	case *tokenFile == "" && *seedFile == "":
		return usage("--token-file or --nkey-seed-file is required")
	case *tokenFile != "" && *seedFile != "":
		return usage("name --token-file or --nkey-seed-file, not both")
	}
	conn, err := connect(*natsURLs, *tokenFile, *seedFile, natsgrant.MeasureInbox, "envoy-infra streams check")
	if err != nil {
		fmt.Fprintf(stderr, "envoy-infra streams check: connect: %v\n", err)
		return 2
	}
	defer conn.Close()
	return printReport(stdout, Check(ctx, conn, settings))
}

// ReadSettings reads the deployment's settings as each program reads them (bus.ParseNATSReplicas,
// bus.ParseStreamMaxBytes, bus.ParseSessionMaxAge, bus.ParseNotificationsAllowMsgTTL): `envoy-infra
// streams check` here, and the writer hold's `streams update|census`.
func ReadSettings(replicas, maxBytes, maxAge, allowMsgTTL string) (streamset.Settings, error) {
	var settings streamset.Settings
	var err error
	if settings.Replicas, err = bus.ParseNATSReplicas(replicas); err != nil {
		return settings, err
	}
	if settings.StreamMaxBytes, err = bus.ParseStreamMaxBytes(maxBytes); err != nil {
		return settings, err
	}
	if settings.SessionMaxAge, err = bus.ParseSessionMaxAge(maxAge); err != nil {
		return settings, err
	}
	if settings.NotificationsAllowMsgTTL, err = bus.ParseNotificationsAllowMsgTTL(allowMsgTTL); err != nil {
		return settings, err
	}
	return settings, nil
}

// connect connects to the hub at urls as the token file's identity (user service, the token as the
// password), or as the seed file's nkey user, asking on inbox. Neither file's path is printed in an
// error, since a pasted token or seed may sit there: the token file is read as every service reads
// it (natscred.ServiceFile), named by its flag, and the seed file's failed read is named by its
// flag and the system's reason alone (redact.File).
func connect(urls, tokenFile, seedFile, inbox, name string) (*nats.Conn, error) {
	options := []nats.Option{nats.Name(name), nats.CustomInboxPrefix(inbox), nats.Timeout(10 * time.Second), nats.MaxReconnects(0)}
	if seedFile != "" {
		credential, err := nats.NkeyOptionFromSeed(seedFile)
		if err != nil {
			if errors.As(err, new(*fs.PathError)) {
				err = redact.File(err)
			}
			return nil, fmt.Errorf("--nkey-seed-file names a seed file that could not be read: %w", err)
		}
		options = append(options, credential)
	} else {
		token, err := natscred.ServiceFile(tokenFile, "--token-file").Read()
		if err != nil {
			return nil, err
		}
		options = append(options, nats.UserInfo(natscred.ServiceUser, token))
	}
	return nats.Connect(urls, options...)
}

// printReport prints report's lines and returns its exit code.
func printReport(stdout io.Writer, report Report) int {
	for _, line := range report.Lines() {
		fmt.Fprintln(stdout, line)
	}
	return report.ExitCode()
}
