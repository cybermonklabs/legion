package fanoutcmd

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/fanout/newidentity"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

const recoverProgram = "envoy-infra fanout recover"

const restart = "restart fan-out, and where the log has a new identity the listener too: a running listener does not see it"

const recoverUsage = `usage: ` + logURLsSetting + `=<urls> [` + nativeURLsSetting + `=<urls>] ` + recoverProgram + ` --token-file <path> --topology-token-file <path> [--write]
  ends the stop of fan-out where no server holds the noted messages any more, as sign says. It gives the
    mailboxes, and the log too where a note says that the log lost messages, a new identity in place. Beside
    it, it writes the identity before, the last number that still counts under both, and that message's time.
    Fan-out can then go on behind the loss. The command copies no message back, and removes no note.
  Without --write it prints what it would write and why, and changes nothing.
  ` + logURLsSetting + ` and ` + nativeURLsSetting + ` are the NATS addresses of fan-out itself, as for sign.
  --token-file holds an operator's token for the auth service, with which the command reads the notes and the
    messages. --topology-token-file holds a token of the login that runs envoy-infra topology apply. With that
    one it reads and changes the settings of the stores.
  While it runs, nothing else may change these stores: no envoy-infra topology apply, no envoy-infra fanout
    sign, and no deploy or restart of a listener. Fan-out and the read service may run.
  After an interruption, run it again: it goes on with the store that is left.
  Exit codes: 0 done, nothing left to do, or printed without --write; 1 a refusal or a failure; 2 usage.
`

const logWarning = `every agent hears that messages are gone, also one on today's path. An agent there that is stopped at the
moment of the change loses its place: when it comes back, it can get up to 72 hours of mail again, or miss what
came on its topics while it was away`

type recoverOptions struct {
	logURLs, nativeURLs, tokenFile, topologyTokenFile string
	write                                             bool
}

func readRecoverOptions(args []string, getenv func(string) string) (o recoverOptions, err error) {
	flags := flag.NewFlagSet(recoverProgram, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&o.tokenFile, "token-file", "", "the operator's token file")
	flags.StringVar(&o.topologyTokenFile, "topology-token-file", "", "the topology login's token file")
	flags.BoolVar(&o.write, "write", false, "write what the command prints")
	switch err := flags.Parse(args); {
	case errors.Is(err, flag.ErrHelp):
		return o, err
	case err != nil:
		return o, errors.New("a flag that it does not take, or a value that it cannot parse")
	case flags.NArg() != 0:
		return o, errors.New("it takes flags alone")
	case o.tokenFile == "" || o.topologyTokenFile == "":
		return o, errors.New("--token-file and --topology-token-file are required")
	}
	if o.logURLs, err = readURLs(logURLsSetting, getenv(logURLsSetting)); err != nil {
		return o, err
	}
	if o.nativeURLs, err = readURLs(nativeURLsSetting, getenv(nativeURLsSetting)); err != nil {
		return o, err
	}
	if o.logURLs == "" {
		return o, errors.New(logURLsSetting + " is required")
	}
	return o, nil
}

func recoverStores(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	o, err := readRecoverOptions(args, getenv)
	switch {
	case errors.Is(err, flag.ErrHelp):
		fmt.Fprint(stderr, recoverUsage)
		return 0
	case err != nil:
		fmt.Fprintf(stderr, "%s: %v\n%s", recoverProgram, err, recoverUsage)
		return 2
	}
	if err := recoverWith(ctx, o, stdout); err != nil {
		fmt.Fprintf(stderr, "%s: %s\n", recoverProgram, strings.ReplaceAll(err.Error(), "\n", "\n"+recoverProgram+": "))
		return 1
	}
	return 0
}

func recoverWith(ctx context.Context, o recoverOptions, stdout io.Writer) error {
	opened := hub{}
	defer opened.close()
	log, err := openLogins(opened, o, o.logURLs, topology.LogServers, topology.NativeServers)
	if err != nil {
		return err
	}
	defer log.settings.Close()
	mailboxes := log
	if o.nativeURLs != "" {
		if mailboxes, err = openLogins(opened, o, o.nativeURLs, topology.NativeServers); err != nil {
			return err
		}
		defer mailboxes.settings.Close()
	}
	plan, err := newidentity.Read(ctx, newidentity.Hub{Log: log, Mailboxes: mailboxes, Notes: opened.standingNotes})
	if err != nil {
		return fmt.Errorf("nothing is changed: %w", err)
	}
	printPlan(stdout, plan)
	switch {
	case len(plan.Renewals) == 0:
		fmt.Fprintln(stdout, "nothing is left to do: each noted store has a new identity since its note, so the notes count for nothing")
		return nil
	case !o.write:
		fmt.Fprintln(stdout, "nothing is changed: run the command again with --write to write this")
		return nil
	}
	if err := plan.Write(ctx, func(r newidentity.Renewal) {
		fmt.Fprintf(stdout, "%s: written, and its leader shows the identity %s\n", r.Store.Stream, r.Next)
	}); err != nil {
		return err
	}
	fmt.Fprintln(stdout, "done: now "+restart)
	return nil
}

type twoLogins struct{ messages, settings *nats.Conn }

func openLogins(into hub, o recoverOptions, urls string, holds ...topology.ServerSet) (twoLogins, error) {
	messages, err := connectByToken(urls, natscred.ServiceUser, o.tokenFile, "--token-file", natsgrant.OperatorInbox)
	if err != nil {
		return twoLogins{}, fmt.Errorf("connect as the operator: %w", err)
	}
	opened := &side{conn: messages, sets: holds}
	for _, set := range holds {
		into[set] = opened
	}
	if opened.js, err = messages.JetStream(); err != nil {
		return twoLogins{}, err
	}
	settings, err := connectByToken(urls, natscred.ServiceUser, o.topologyTokenFile, "--topology-token-file", natsgrant.TopologyInbox)
	if err != nil {
		return twoLogins{}, fmt.Errorf("connect as the topology login: %w", err)
	}
	return twoLogins{messages: messages, settings: settings}, nil
}

func (l twoLogins) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	conn := l.messages
	if call, _ := strings.CutPrefix(subject, jetstream.DefaultAPIPrefix); strings.HasPrefix(call, "STREAM.INFO.") || strings.HasPrefix(call, "STREAM.UPDATE.") {
		conn = l.settings
	}
	reply, err := conn.RequestWithContext(ctx, subject, data)
	if err != nil {
		return nil, refusal(conn, err)
	}
	return reply, nil
}

func (h hub) standingNotes(ctx context.Context) ([]newidentity.Note, error) {
	read, err := h.notes(ctx)
	if err != nil {
		return nil, err
	}
	var notes []newidentity.Note
	for _, n := range read {
		notes = append(notes, newidentity.Note{Key: n.key, Revision: n.revision, NotedAt: n.notedAt, Sign: n.sign})
	}
	return notes, nil
}

func printPlan(stdout io.Writer, plan *newidentity.Plan) {
	for _, n := range plan.Notes {
		fmt.Fprintln(stdout, note{key: n.Key, sign: n.Sign})
	}
	isLogLost := false
	for _, r := range plan.Renewals {
		stream := r.Store.Stream
		isLogLost = isLogLost || stream != native.MailboxStream
		why := "its last number, since no note says that it lost messages"
		if !r.Since.IsZero() {
			why = fmt.Sprintf("the last number before %s, which is %s before the earliest noted message", r.Since.UTC().Format(time.RFC3339Nano), newidentity.Margin)
		}
		if r.Recovery.At.IsZero() {
			why = "no message from before the loss stands"
		}
		fmt.Fprintf(stdout, "%s: envoy_stream_id: a new random identity\n", stream)
		fmt.Fprintf(stdout, "%s: %sbefore: %s, its identity until now\n", stream, topology.RecoveryMetadataPrefix, r.Recovery.Before)
		fmt.Fprintf(stdout, "%s: %sthrough: %d, %s\n", stream, topology.RecoveryMetadataPrefix, r.Recovery.Through, why)
		fmt.Fprintf(stdout, "%s: %sat: %s, when it took that message\n", stream, topology.RecoveryMetadataPrefix, r.Recovery.At.UTC().Format(time.RFC3339Nano))
	}
	if isLogLost {
		fmt.Fprintln(stdout, logWarning)
	}
}
