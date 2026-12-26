// Package fanoutcmd runs fan-out progress and owner credential checks with the caller's credential.
package fanoutcmd

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"slices"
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

const progressHelp = `  Read committed fan-out progress without changing any store.
  The sequence is a whole number from 0 through 9007199254740991.
  --servers names the hub's NATS URLs, comma-separated.
  Choose exactly one credential: the caller's service token file or a static user's NKey seed file.
  Both commands print one JSON line. The copied field reports the requested barrier.
  Exit codes: 0 for a completed read, including not yet; 1 for a failed read; 2 for invalid arguments.
`

const copiedThroughUsage = "usage: envoy-infra fanout copied-through <seq> --servers <urls> (--token-file <path> | --seed-file <path>)\n" + progressHelp

const appliedThroughUsage = "usage: envoy-infra fanout applied-through <seq> --servers <urls> (--token-file <path> | --seed-file <path>)\n" + progressHelp

type verb struct {
	name  string
	usage string
	run   func(ctx context.Context, args []string, stdout, stderr io.Writer) int
}

var verbs = []verb{
	{name: "copied-through", usage: copiedThroughUsage, run: copiedThroughCommand},
	{name: "applied-through", usage: appliedThroughUsage, run: appliedThroughCommand},
	{name: "marks check-read", usage: checkReadUsage, run: checkReadCommand},
}

// Command runs the envoy-infra fanout verb that args start with, and returns its exit code.
func Command(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && isHelp(args[0]) {
		printUsage(stderr)
		return 0
	}
	for _, v := range verbs {
		words := strings.Fields(v.name)
		if len(args) >= len(words) && slices.Equal(args[:len(words)], words) {
			return v.run(ctx, args[len(words):], stdout, stderr)
		}
	}
	names := make([]string, 0, len(verbs))
	for _, v := range verbs {
		names = append(names, v.name)
	}
	fmt.Fprintf(stderr, "envoy-infra fanout: the command is %s\n", strings.Join(names, ", "))
	printUsage(stderr)
	return 2
}

func printUsage(stderr io.Writer) {
	for _, v := range verbs {
		fmt.Fprint(stderr, v.usage)
	}
}

func isHelp(word string) bool {
	return word == "-h" || word == "-help" || word == "--help"
}

func copiedThroughCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return progressCommand(ctx, args, stdout, stderr, false)
}

func appliedThroughCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return progressCommand(ctx, args, stdout, stderr, true)
}

func progressCommand(ctx context.Context, args []string, stdout, stderr io.Writer, applied bool) int {
	name, usage, read := "copied-through", copiedThroughUsage, fanoutread.CopiedThrough
	if applied {
		name, usage, read = "applied-through", appliedThroughUsage, fanoutread.AppliedThrough
	}
	fail := func(code int, format string, values ...any) int {
		_, _ = fmt.Fprintf(stderr, "envoy-infra fanout: "+format+"\n", values...)
		if code == 2 {
			_, _ = io.WriteString(stderr, usage)
		}
		return code
	}
	if len(args) == 1 && isHelp(args[0]) {
		_, _ = io.WriteString(stderr, usage)
		return 0
	}
	if len(args) == 0 {
		return fail(2, "the subcommand is copied-through or applied-through, followed by one sequence")
	}
	seq, err := strconv.ParseUint(args[0], 10, 64)
	if err != nil || seq > native.JSONSequenceMax || strconv.FormatUint(seq, 10) != args[0] {
		return fail(2, "sequence must be a whole number from 0 through %d", uint64(native.JSONSequenceMax))
	}
	flags := flag.NewFlagSet("envoy-infra fanout "+name, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	servers := flags.String("servers", "", "the hub's NATS URLs")
	tokenFile := flags.String("token-file", "", "the caller's service token file")
	seedFile := flags.String("seed-file", "", "the caller's NKey seed file")
	if err := flags.Parse(args[1:]); err != nil {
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
	answer, err := read(ctx, conn, seq)
	if err != nil {
		return fail(1, "%v", err)
	}
	if err := json.NewEncoder(stdout).Encode(answer); err != nil {
		return fail(1, "print the answer: %v", err)
	}
	return 0
}
