package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/sessionmail"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsconn"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsurl"
)

type connection struct{ servers, tokenFile string }
type connectService func(context.Context, connection) (sessionmail.Service, func(), error)

const usage = `usage: envoy-admin session <report|give-again> <session> [flags]
  --servers <urls>      The hub's NATS URLs, comma-separated (required).
  --token-file <path>   The operator's platform identity token (required).
  give-again also takes:
  --since <RFC3339>     Handled mail stored since this time (required).
  --mailbox <session>   Mail that came from a replaced session.
  --request-id <id>     Repeat a pending request; leave it out for a new wish.

Give-again marks one stretch, at most 72 hours back. Its bounds are not a
count of deliverable messages. After an uncertain answer, use the repeat
command it prints. A new wish can show copies again.
Waiting counts can include copies hidden by rights and entries for a gap.
Exit codes: 0 success, 1 refused or failed, 2 usage, 3 no answer,
4 cut off or invalid answer, 5 answer from a later version.
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], connect, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, dial connectService, stdout, stderr io.Writer) int {
	wrong := func(message string) int { fmt.Fprintf(stderr, "envoy-admin: %s\n%s", message, usage); return 2 }
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		fmt.Fprint(stdout, usage)
		return 0
	}
	if len(args) < 2 || args[0] != "session" {
		return wrong("name a session command")
	}
	switch args[1] {
	case "report", "give-again":
	default:
		return wrong("name report or give-again")
	}
	action := args[1]
	args = args[2:]
	flags := flag.NewFlagSet("envoy-admin session "+action, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var settings connection
	flags.StringVar(&settings.servers, "servers", "", "the hub's NATS URLs")
	flags.StringVar(&settings.tokenFile, "token-file", "", "the operator's token file")
	var since, mailbox, requestID string
	if action == "give-again" {
		flags.StringVar(&since, "since", "", "earliest stored time in RFC 3339")
		flags.StringVar(&mailbox, "mailbox", "", "a replaced session's mailbox")
		flags.StringVar(&requestID, "request-id", "", "the id of a pending request")
	}
	session := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		session = args[0]
		args = args[1:]
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, usage)
			return 0
		}
		return wrong("a flag or its value cannot be read")
	}
	repeats := false
	flags.Visit(func(option *flag.Flag) { repeats = repeats || option.Name == "request-id" })
	if session == "" && flags.NArg() == 1 {
		session = flags.Arg(0)
	} else if flags.NArg() != 0 {
		return wrong("name exactly one session")
	}
	if !native.ValidNativeSessionID(session) {
		return wrong("name one valid session id")
	}
	request := sessionmail.GiveRequest{RequestID: requestID, Session: session, Mailbox: mailbox}
	if action == "give-again" {
		at, err := time.Parse(time.RFC3339Nano, since)
		if err != nil || at.UnixMilli() <= 0 || uint64(at.UnixMilli()) > native.JSONSequenceMax {
			return wrong("--since is required and must be an RFC 3339 time after 1970")
		}
		request.Since = uint64(at.UnixMilli())
		if mailbox != "" && !native.ValidNativeSessionID(mailbox) {
			return wrong("--mailbox must be a valid session id")
		}
		if repeats && !sessionmail.ValidRequestID(requestID) {
			return wrong("--request-id must be 32 lowercase hexadecimal digits")
		}
		if !repeats {
			if request.RequestID, err = sessionmail.NewRequestID(); err != nil {
				fmt.Fprintln(stderr, "envoy-admin: could not make a request id")
				return 1
			}
		}
	}
	if settings.servers == "" || settings.tokenFile == "" {
		return wrong("--servers and --token-file are required")
	}
	if strings.Contains(settings.servers, "@") {
		return wrong("--servers must hold no credential; --token-file names the token")
	}
	urls, _, why := natsurl.Check(strings.Split(settings.servers, ","))
	if why != "" {
		return wrong("--servers must name valid NATS URLs")
	}
	settings.servers = strings.Join(urls, ",")
	service, close, err := dial(ctx, settings)
	if err != nil {
		fmt.Fprintln(stderr, "envoy-admin:", err)
		return 1
	}
	defer close()
	if action == "report" {
		report, err := service.Report(ctx, session)
		if err != nil {
			return fail(stderr, err)
		}
		fmt.Fprint(stdout, sessionmail.ReportText(report))
		return 0
	}
	output, code, err := sessionmail.Give(ctx, service, request)
	fmt.Fprint(stdout, output)
	if err != nil {
		code = fail(stderr, err)
		if output == "" && unsettled(err) {
			fmt.Fprintf(stderr, "The request may have taken effect.\nrequest_id: %s\nRepeat the same request:\n%s\nLeaving --request-id out is a new wish.\n", request.RequestID, repeatCommand(request, settings))
		}
	}
	return code
}

func fail(stderr io.Writer, err error) int {
	switch {
	case errors.Is(err, sessionmail.ErrNoAnswer):
		fmt.Fprintln(stderr, "envoy-admin: the read service does not answer")
	case errors.Is(err, sessionmail.ErrDenied):
		fmt.Fprintln(stderr, "envoy-admin: the hub refused the operator's request or reply subscription")
	default:
		var failure *sessionmail.Failure
		if errors.As(err, &failure) {
			fmt.Fprintln(stderr, "envoy-admin:", failure)
		} else {
			fmt.Fprintln(stderr, "envoy-admin: the read service request failed")
		}
	}
	return sessionmail.ExitCode(err)
}

func unsettled(err error) bool {
	if errors.Is(err, sessionmail.ErrDenied) {
		return false
	}
	var failure *sessionmail.Failure
	return !errors.As(err, &failure) || failure.Kind != "refusal" || failure.Code == "unavailable"
}

func repeatCommand(request sessionmail.GiveRequest, settings connection) string {
	since := time.UnixMilli(int64(request.Since)).UTC().Format(time.RFC3339Nano)
	parts := []string{"envoy-admin session give-again", shellQuote(request.Session), "--since", shellQuote(since), "--request-id", shellQuote(request.RequestID)}
	if request.Mailbox != "" {
		parts = append(parts, "--mailbox", shellQuote(request.Mailbox))
	}
	parts = append(parts, "--servers", shellQuote(settings.servers), "--token-file", shellQuote(settings.tokenFile))
	return strings.Join(parts, " ")
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'"'"'`) + "'"
}

func connect(ctx context.Context, settings connection) (sessionmail.Service, func(), error) {
	token, err := natscred.ServiceFile(settings.tokenFile, "--token-file").Read()
	if err != nil {
		return nil, nil, errors.New("--token-file names an operator token that could not be read")
	}
	denied, cancel := context.WithCancelCause(ctx)
	nc, err := natsconn.Connect(settings.servers, nats.UserInfo(natscred.ServiceUser, token), nats.Name("envoy-admin"), nats.Timeout(15*time.Second), nats.NoReconnect(), nats.ReconnectBufSize(-1), nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
		if errors.Is(err, nats.ErrPermissionViolation) {
			cancel(sessionmail.ErrDenied)
		}
	}))
	if err != nil {
		cancel(nil)
		return nil, nil, fmt.Errorf("connect: %s", natsconn.ConnectionClass(err))
	}
	return sessionmail.NewNATS(nc, denied), func() { nc.Close(); cancel(nil) }, nil
}
