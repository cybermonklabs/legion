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

	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/sessionmail"
	"github.com/sjawhar/envoy/internal/shellword"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsurl"
)

type openHub func(sessionmail.Hub) (*sessionmail.Client, error)

const usage = `usage: envoy-admin session <report|give-again|set-place|move|end> <session> [flags]
       envoy-admin old-path resume [flags]
"envoy-admin session move --help" says what move takes, and "envoy-admin session
end --help" what end and old-path resume take. The others take:
  --servers <urls>      The hub's NATS URLs, comma-separated (required).
  --token-file <path>   The operator's platform identity token (required).
  give-again also takes:
  --since <RFC3339>     Handled mail stored since this time (required).
  --mailbox <session>   Mail that came from a replaced session.
  --request-id <id>     Repeat a pending request; leave it out for a new wish.

Give-again marks one stretch, at most 72 hours back. Its bounds are not a
count of deliverable messages. After an uncertain answer, use the repeat
command it prints. A new wish can show copies again.
Set-place repairs the place of a session for which the report says place_wrong.
After an uncertain answer, send the same command again.
Waiting counts can include copies hidden by rights and entries for a gap.
Exit codes: 0 success, 1 refused or not sent, 2 usage, 3 no answer,
4 cut off or invalid answer, 5 answer from a later version.
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], sessionmail.Open, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, open openHub, stdout, stderr io.Writer) int {
	wrong := func(message string) int { fmt.Fprintf(stderr, "envoy-admin: %s\n%s", message, usage); return 2 }
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		fmt.Fprint(stdout, usage)
		return 0
	}
	if len(args) > 1 && args[0] == "old-path" {
		return oldPath(ctx, args[1:], stdout, stderr)
	}
	if len(args) < 2 || args[0] != "session" {
		return wrong("name a session command")
	}
	switch args[1] {
	case "report", "give-again", "set-place":
	case "move":
		return move(ctx, args[2:], stdout, stderr)
	case "end":
		return endSession(ctx, args[2:], stdout, stderr)
	default:
		return wrong("name report, give-again, set-place, move or end")
	}
	action := args[1]
	args = args[2:]
	flags := flag.NewFlagSet("envoy-admin session "+action, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var hub sessionmail.Hub
	var servers string
	flags.StringVar(&servers, "servers", "", "the hub's NATS URLs")
	flags.StringVar(&hub.TokenFile, "token-file", "", "the operator's token file")
	var since, mailbox, requestID string
	if action == "give-again" {
		flags.StringVar(&since, "since", "", "earliest stored time in RFC 3339")
		flags.StringVar(&mailbox, "mailbox", "", "a replaced session's mailbox")
		flags.StringVar(&requestID, "request-id", "", "the id of a pending request")
	}
	session, args := leadingSession(args)
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, usage)
			return 0
		}
		return wrong("a flag or its value cannot be read")
	}
	session, why := namedSession(flags, session)
	if why != "" {
		return wrong(why)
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
		if requestID == "" {
			request.RequestID = id.New()
		} else if !sessionmail.ValidRequestID(requestID) {
			return wrong("--request-id must be 32 lowercase hexadecimal digits")
		}
	}
	if servers == "" || hub.TokenFile == "" {
		return wrong("--servers and --token-file are required")
	}
	if hub.Servers, why = hubServers("--servers", servers); why != "" {
		return wrong(why)
	}
	failed := func(err error) int {
		fmt.Fprintln(stderr, "envoy-admin:", err)
		if action == "give-again" && (requestID != "" || sessionmail.MayHaveTakenEffect(err)) {
			fmt.Fprintf(stderr, "This request, or an earlier try with its id, may have taken effect.\nRepeat the same request:\n%s\nLeaving --request-id out is a new wish.\n", repeatCommand(request, hub))
		}
		if action == "set-place" && sessionmail.MayHaveTakenEffect(err) {
			fmt.Fprintln(stderr, "The place may have been set. The same command again tells how the place stands.")
		}
		return sessionmail.ExitCode(err)
	}
	client, err := open(hub)
	if err != nil {
		return failed(err)
	}
	defer client.Close()
	switch action {
	case "report":
		report, err := client.Report(ctx, session)
		if err != nil {
			return failed(err)
		}
		fmt.Fprint(stdout, sessionmail.ReportText(report))
		return 0
	case "set-place":
		set, err := client.SetPlace(ctx, id.New(), session)
		if err != nil {
			return failed(err)
		}
		fmt.Fprint(stdout, sessionmail.PlaceSetText(session, set))
		return set.ExitCode()
	}
	if _, err := fmt.Fprintf(stderr, "request_id: %s\n", request.RequestID); err != nil {
		fmt.Fprintln(stdout, "envoy-admin: the request id could not be printed, so the request was not sent")
		return 1
	}
	outcome, err := client.GiveAgain(ctx, request)
	if err != nil {
		return failed(err)
	}
	fmt.Fprint(stdout, sessionmail.OutcomeText(outcome))
	if outcome.ReportErr != nil {
		fmt.Fprintln(stderr, "envoy-admin: the report after the mark:", outcome.ReportErr)
	}
	return outcome.ExitCode()
}

func leadingSession(args []string) (session string, rest []string) {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		return args[0], args[1:]
	}
	return "", args
}

func namedSession(flags *flag.FlagSet, session string) (named, why string) {
	empty := ""
	flags.Visit(func(option *flag.Flag) {
		if option.Value.String() == "" {
			empty = option.Name
		}
	})
	if empty != "" {
		return "", "--" + empty + " needs a value"
	}
	if session == "" && flags.NArg() == 1 {
		session = flags.Arg(0)
	} else if flags.NArg() != 0 {
		return "", "name exactly one session"
	}
	if !native.ValidNativeSessionID(session) {
		return "", "name one valid session id"
	}
	return session, ""
}

func hubServers(flag, servers string) (named []string, why string) {
	if strings.ContainsAny(servers, "@?") {
		return nil, flag + " must hold no credential and no query; --token-file names the token"
	}
	named, _, why = natsurl.Check(strings.Split(servers, ","))
	if why != "" || !sessionmail.NamesHub(named) {
		return nil, flag + " must name the hub's hosts as nats, tls, ws or wss URLs"
	}
	return named, ""
}

func repeatCommand(request sessionmail.GiveRequest, hub sessionmail.Hub) string {
	words := []string{"envoy-admin", "session", "give-again", "--since", time.UnixMilli(int64(request.Since)).UTC().Format(time.RFC3339Nano), "--request-id", request.RequestID}
	if request.Mailbox != "" {
		words = append(words, "--mailbox", request.Mailbox)
	}
	words = append(words, "--servers", strings.Join(hub.Servers, ","), "--token-file", hub.TokenFile, "--", request.Session)
	for i, word := range words {
		words[i] = shellword.Word(word)
	}
	return strings.Join(words, " ")
}
