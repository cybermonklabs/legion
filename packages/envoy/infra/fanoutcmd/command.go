// Package fanoutcmd runs read-only fan-out progress commands with the caller's credential.
package fanoutcmd

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/fanoutread"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
)

// InboxPrefix is the reply prefix of this command, separate from topology's credential scope.
const InboxPrefix = "_INBOX_envoy._fanout_progress"

const usage = `usage: envoy-infra fanout copied-through <seq> --servers <urls> (--token-file <path> | --seed-file <path>)
       envoy-infra fanout applied-through <seq> --servers <urls> (--token-file <path> | --seed-file <path>)
  Read committed fan-out progress without changing any store.
  The sequence is a whole number from 0 through 9007199254740991.
  --servers names the hub's NATS URLs, comma-separated.
  Choose exactly one credential: the caller's service token file or a static user's NKey seed file.
  Both commands print one JSON line. The copied field reports the requested barrier.
  Exit codes: 0 for a completed read, including not yet; 1 for a failed read; 2 for invalid arguments.
`

// Command runs the words after `envoy-infra fanout` and returns its exit code.
func Command(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fail := func(code int, format string, values ...any) int {
		_, _ = fmt.Fprintf(stderr, "envoy-infra fanout: "+format+"\n", values...)
		if code == 2 {
			_, _ = io.WriteString(stderr, usage)
		}
		return code
	}
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h" || args[0] == "-help") {
		_, _ = io.WriteString(stderr, usage)
		return 0
	}
	if len(args) < 2 || args[0] != "copied-through" && args[0] != "applied-through" {
		return fail(2, "the subcommand is copied-through or applied-through, followed by one sequence")
	}
	seq, err := strconv.ParseUint(args[1], 10, 64)
	if err != nil || seq > native.JSONSequenceMax || strconv.FormatUint(seq, 10) != args[1] {
		return fail(2, "sequence must be a whole number from 0 through %d", uint64(native.JSONSequenceMax))
	}
	flags := flag.NewFlagSet("envoy-infra fanout "+args[0], flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	servers := flags.String("servers", "", "the hub's NATS URLs")
	tokenFile := flags.String("token-file", "", "the caller's service token file")
	seedFile := flags.String("seed-file", "", "the caller's NKey seed file")
	if err := flags.Parse(args[2:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, _ = io.WriteString(stderr, usage)
			return 0
		}
		return fail(2, "a flag is unknown or its value is missing")
	}
	if flags.NArg() != 0 || strings.TrimSpace(*servers) == "" {
		return fail(2, "--servers is required and no extra arguments are accepted")
	}
	if (*tokenFile == "") == (*seedFile == "") {
		return fail(2, "choose exactly one of --token-file and --seed-file")
	}
	options := []nats.Option{nats.Name("envoy-infra-fanout"), nats.CustomInboxPrefix(InboxPrefix), nats.NoReconnect(), nats.Timeout(10 * time.Second), nats.ErrorHandler(func(*nats.Conn, *nats.Subscription, error) {})}
	if *seedFile != "" {
		credential, err := nats.NkeyOptionFromSeed(*seedFile)
		if err != nil {
			if errors.As(err, new(*fs.PathError)) {
				err = redact.File(err)
			}
			return fail(1, "--seed-file cannot be read: %v", err)
		}
		options = append(options, credential)
	} else {
		token, err := natscred.ServiceFile(*tokenFile, "--token-file").Read()
		if err != nil {
			return fail(1, "%v", err)
		}
		options = append(options, nats.UserInfo(natscred.ServiceUser, token))
	}
	conn, err := nats.Connect(*servers, options...)
	if err != nil {
		return fail(1, "connect: %v", err)
	}
	defer conn.Close()
	read := fanoutread.CopiedThrough
	if args[0] == "applied-through" {
		read = fanoutread.AppliedThrough
	}
	answer, err := read(ctx, conn, seq)
	if err != nil {
		return fail(1, "%v", err)
	}
	if err := json.NewEncoder(stdout).Encode(answer); err != nil {
		return fail(1, "print the answer: %v", err)
	}
	return 0
}
