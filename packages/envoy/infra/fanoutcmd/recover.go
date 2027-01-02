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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/newidentity"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

const recoverProgram = "envoy-infra fanout recover"

const goOn = "wait until fan-out is ready, and where the log has a new identity restart the listener: a running listener does not see it"

const recoverUsage = `usage: ` + logURLsSetting + `=<urls> [` + nativeURLsSetting + `=<urls>] ` + recoverProgram + ` --token-file <path> --topology-token-file <path> [--write]
       [` + logURLsSetting + `=<urls>] [` + nativeURLsSetting + `=<urls>] ` + recoverProgram + ` --closed ` + secretFileFlag + ` <path> [--token-file <path> --topology-token-file <path>] [--write]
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
  --closed is for a set of servers of which two lost their disks, while it runs the recovery file. The last
    messages can be gone then without a note. Every store there that carries an identity gets a new one. The
    address setting of that set names each of its servers by an address of its own, at the port of the
    recovery file, and ` + secretFileFlag + ` holds the recovery's secret. The command refuses
    a server that does not take the administrator. Where the log's servers are closed and the mailboxes stand
    on others, ` + nativeURLsSetting + ` and the two tokens reach those, and the mailboxes come before the log.
  After an interruption, run it again: it goes on with the store that is left.
  Exit codes: 0 done, nothing left to do, or printed without --write; 1 a refusal or a failure; 2 usage.
`

const logWarning = `every agent hears that messages are gone, also one on today's path. An agent there that is stopped at the
moment of the change loses its place: when it comes back, it can get up to 72 hours of mail again, or miss what
came on its topics while it was away`

type recoverOptions struct {
	logURLs, nativeURLs, tokenFile, topologyTokenFile, secretFile string
	closed, write                                                 bool
}

func readRecoverOptions(args []string, getenv func(string) string) (o recoverOptions, err error) {
	flags := flag.NewFlagSet(recoverProgram, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&o.tokenFile, "token-file", "", "the operator's token file")
	flags.StringVar(&o.topologyTokenFile, "topology-token-file", "", "the topology login's token file")
	flags.StringVar(&o.secretFile, strings.TrimPrefix(secretFileFlag, "--"), "", "the file of the recovery's secret")
	flags.BoolVar(&o.closed, "closed", false, "two servers of the set lost their disks, and it runs the recovery file")
	flags.BoolVar(&o.write, "write", false, "write what the command prints")
	switch err := flags.Parse(args); {
	case errors.Is(err, flag.ErrHelp):
		return o, err
	case err != nil:
		return o, errors.New("a flag that it does not take, or a value that it cannot parse")
	case flags.NArg() != 0:
		return o, errors.New("it takes flags alone")
	case o.closed != (o.secretFile != ""):
		return o, errors.New("--closed and " + secretFileFlag + " go together")
	case !o.closed && (o.tokenFile == "" || o.topologyTokenFile == ""):
		return o, errors.New("--token-file and --topology-token-file are required")
	}
	if o.logURLs, err = readURLs(logURLsSetting, getenv(logURLsSetting)); err != nil {
		return o, err
	}
	if o.nativeURLs, err = readURLs(nativeURLsSetting, getenv(nativeURLsSetting)); err != nil {
		return o, err
	}
	isBoth := o.logURLs != "" && o.nativeURLs != ""
	switch {
	case !o.closed && o.logURLs == "":
		return o, errors.New(logURLsSetting + " is required")
	case o.closed && o.logURLs == "" && o.nativeURLs == "":
		return o, errors.New(logURLsSetting + " or " + nativeURLsSetting + " is required")
	case o.closed && (isBoth != (o.tokenFile != "") || isBoth != (o.topologyTokenFile != "")):
		return o, errors.New("with --closed, the two token files are for the servers of " + nativeURLsSetting + " beside closed ones of " + logURLsSetting)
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
	if o.closed {
		return recoverClosed(ctx, o, stdout)
	}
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
	return carryOut(ctx, plan, o.write, "nothing is left to do: each noted store has a new identity since its note, so the notes count for nothing",
		"done: now "+goOn, stdout)
}

func carryOut(ctx context.Context, plan *newidentity.Plan, isWrite bool, nothingLeft, done string, stdout io.Writer) error {
	printPlan(stdout, plan)
	switch {
	case len(plan.Renewals) == 0:
		fmt.Fprintln(stdout, nothingLeft)
		return nil
	case !isWrite:
		fmt.Fprintln(stdout, "nothing is changed: run the command again with --write to write this")
		return nil
	}
	if err := plan.Write(ctx, func(r newidentity.Renewal) {
		fmt.Fprintf(stdout, "%s: written, and its leader shows the identity %s\n", r.Store.Stream, r.Next)
	}); err != nil {
		return err
	}
	fmt.Fprintln(stdout, done)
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
	for _, stream := range plan.Absent {
		fmt.Fprintf(stdout, "%s: absent from the closed servers: where it stood there before, copy it back first\n", stream)
	}
	for _, stream := range plan.Stopped {
		fmt.Fprintf(stdout, "%s: stays as it is, since a note counts for it: run the command without --closed once the servers are open\n", stream)
	}
	isLogLost := false
	for _, r := range plan.Renewals {
		stream := r.Store.Stream
		isLogLost = isLogLost || stream == bus.Stream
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
