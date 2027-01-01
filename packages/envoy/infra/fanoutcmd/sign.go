package fanoutcmd

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/infra/internal/kubeclient"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/signkey"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsconn"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natsurl"
	"github.com/sjawhar/envoy/topology"
)

const (
	program = "envoy-infra fanout sign"

	logURLsSetting    = "NATS_URLS"
	nativeURLsSetting = "NATIVE_NATS_URLS"

	// turnLimit is how long one server's turn may take, with the read of each note's stretch.
	turnLimit = 3 * time.Minute
	// wrongPause lets a server that has just taken the lead apply what it stored before it counts as one
	// that lacks a message.
	wrongPause = time.Second
)

const signUsage = `usage: ` + logURLsSetting + `=<urls> [` + nativeURLsSetting + `=<urls>] envoy-infra fanout sign (--token-file <path> | --seed-file <path>) [--inbox-prefix <prefix>] --kubeconfig <path> --namespace <ns> --statefulset <name> [--native-statefulset <name>] [--freeze-ends <time>]
  checks each note of a lost message (sign.<slice> in the bucket ` + native.FanoutBucket + `). While one stands, every slice
    of fan-out stops. The command lets each server lead the note's stream in turn and compares what it
    shows with the note. It removes a note when all three show the right messages, or all three show
    that they ended by age. Any other note stays. Without a note no lead moves.
  ` + logURLsSetting + ` and ` + nativeURLsSetting + ` are the NATS addresses of fan-out itself, comma-separated:
    the servers of the log, and the servers of the mailboxes where those are others.
  --token-file holds an operator's token for the auth service, and --seed-file the nkey seed of a
    static user. Exactly one is required.
  --inbox-prefix is the prefix of the command's reply inboxes, where the user may take no other. With
    --token-file it is an operator's, ` + natsgrant.OperatorInbox + `, unless it is given.
  --kubeconfig is a file whose current context is the hub's cluster. In --namespace it needs get on the
    StatefulSets, and get and update on the ConfigMap ` + topology.LackingServers + `. No server that this
    ConfigMap names gets the lead, and while it names one each note stays. Before the first turn the
    command writes its own entry there, ` + ownEntry + `, and takes it out once a server that
    lacks nothing leads again. After an interruption the entry stays: run the command again.
  --statefulset is the StatefulSet of the servers of ` + logURLsSetting + `, and --native-statefulset that of the
    servers of ` + nativeURLsSetting + `. Each has three servers.
  --freeze-ends is the end of the freeze that keeps the hub's machines from restarting, in RFC 3339.
    Without one, turns start only between 08:00Z and 01:30Z.
  Exit codes: 0 no note counts any more; 1 a note stays, or a failure; 2 usage.
`

type options struct {
	logURLs, nativeURLs            string
	tokenFile, seedFile, inbox     string
	kubeconfig, namespace          string
	statefulSet, nativeStatefulSet string
	freezeEnds                     time.Time
}

func readOptions(args []string, getenv func(string) string) (o options, err error) {
	flags := flag.NewFlagSet(program, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&o.tokenFile, "token-file", "", "the operator's token file")
	flags.StringVar(&o.seedFile, "seed-file", "", "the static user's nkey seed file")
	flags.StringVar(&o.inbox, "inbox-prefix", "", "the prefix of the reply inboxes")
	flags.StringVar(&o.kubeconfig, "kubeconfig", "", "the kubeconfig file whose current context is the hub's cluster")
	flags.StringVar(&o.namespace, "namespace", "", "the hub's namespace")
	flags.StringVar(&o.statefulSet, "statefulset", "", "the StatefulSet of the log's servers")
	flags.StringVar(&o.nativeStatefulSet, "native-statefulset", "", "the StatefulSet of the mailboxes' servers")
	flags.Func("freeze-ends", "the end of the freeze, in RFC 3339", func(value string) (err error) {
		o.freezeEnds, err = time.Parse(time.RFC3339, value)
		return err
	})
	switch err := flags.Parse(args); {
	case errors.Is(err, flag.ErrHelp):
		return o, err
	case err != nil:
		return o, errors.New("a flag that it does not take, or a value that it cannot parse")
	case flags.NArg() != 0:
		return o, errors.New("it takes flags alone")
	case (o.tokenFile == "") == (o.seedFile == ""):
		return o, errors.New("exactly one of --token-file and --seed-file is required")
	case o.kubeconfig == "" || o.namespace == "" || o.statefulSet == "":
		return o, errors.New("--kubeconfig, --namespace and --statefulset are required")
	}
	if o.logURLs, err = readURLs(logURLsSetting, getenv(logURLsSetting)); err != nil {
		return o, err
	}
	if o.nativeURLs, err = readURLs(nativeURLsSetting, getenv(nativeURLsSetting)); err != nil {
		return o, err
	}
	switch {
	case o.logURLs == "":
		return o, errors.New(logURLsSetting + " is required")
	case (o.nativeURLs == "") != (o.nativeStatefulSet == ""):
		return o, errors.New(nativeURLsSetting + " and --native-statefulset go together")
	case o.nativeStatefulSet == o.statefulSet:
		return o, errors.New("--statefulset and --native-statefulset name one StatefulSet")
	}
	return o, nil
}

func readURLs(setting, value string) (string, error) {
	entries := strings.Split(value, ",")
	urls, position, reason := natsurl.Check(entries)
	if reason != "" {
		return "", fmt.Errorf("%s entry %d: %s", setting, position, reason)
	}
	for i, entry := range entries {
		if strings.Contains(entry, "@") {
			return "", fmt.Errorf("%s entry %d: it holds a credential, which belongs in a file", setting, i+1)
		}
	}
	return strings.Join(urls, ","), nil
}

func sign(ctx context.Context, args []string, getenv func(string) string, now func() time.Time, stdout, stderr io.Writer) int {
	o, err := readOptions(args, getenv)
	switch {
	case errors.Is(err, flag.ErrHelp):
		fmt.Fprint(stderr, signUsage)
		return 0
	case err != nil:
		fmt.Fprintf(stderr, "%s: %v\n%s", program, err, signUsage)
		return 2
	}
	run := check{hub: hub{}, now: now, freezeEnds: o.freezeEnds, stdout: stdout}
	defer run.hub.close()
	if err = run.open(ctx, o); err == nil {
		err = run.run(ctx)
	}
	if err != nil {
		fmt.Fprintf(stderr, "%s: %s\n", program, strings.ReplaceAll(err.Error(), "\n", "\n"+program+": "))
		return 1
	}
	return 0
}

// check is one run of the command.
type check struct {
	hub        hub
	record     record
	clock      hubClock
	now        func() time.Time
	freezeEnds time.Time
	stdout     io.Writer
}

func (c *check) open(ctx context.Context, o options) error {
	kubeconfig, err := os.ReadFile(o.kubeconfig)
	if err != nil {
		return fmt.Errorf("--kubeconfig names a file that could not be read: %w", redact.File(err))
	}
	client, err := kubeclient.Open(string(kubeconfig))
	if err != nil {
		return err
	}
	c.record = record{client: client, namespace: o.namespace}
	type set struct {
		urls, statefulSet string
		holds             []topology.ServerSet
	}
	sets := []set{{o.logURLs, o.statefulSet, []topology.ServerSet{topology.LogServers, topology.NativeServers}}}
	if o.nativeURLs != "" {
		sets = []set{
			{o.logURLs, o.statefulSet, []topology.ServerSet{topology.LogServers}},
			{o.nativeURLs, o.nativeStatefulSet, []topology.ServerSet{topology.NativeServers}},
		}
	}
	for _, set := range sets {
		servers, err := declaredServers(ctx, client, o.namespace, set.statefulSet)
		if err != nil {
			return err
		}
		conn, err := connect(set.urls, o)
		if err != nil {
			return fmt.Errorf("connect to the servers of %s: %w", set.statefulSet, err)
		}
		opened := &side{conn: conn, servers: servers, sets: set.holds}
		for _, held := range set.holds {
			c.hub[held] = opened
		}
		if opened.js, err = conn.JetStream(); err != nil {
			return err
		}
		c.record.servers = append(c.record.servers, servers...)
	}
	return nil
}

func connect(urls string, o options) (*nats.Conn, error) {
	options := []nats.Option{nats.Name("envoy-infra-fanout-sign"), nats.Timeout(10 * time.Second), nats.ReconnectBufSize(-1), nats.ErrorHandler(func(*nats.Conn, *nats.Subscription, error) {})}
	inbox := o.inbox
	if inbox == "" && o.tokenFile != "" {
		inbox = natsgrant.OperatorInbox
	}
	if inbox != "" {
		options = append(options, nats.CustomInboxPrefix(inbox))
	}
	if o.seedFile != "" {
		credential, err := nats.NkeyOptionFromSeed(o.seedFile)
		if err != nil {
			return nil, fmt.Errorf("--seed-file names a seed file that could not be read: %w", redact.File(err))
		}
		return natsconn.Connect(urls, append(options, credential)...)
	}
	token, err := natscred.ServiceFile(o.tokenFile, "--token-file").Read()
	if err != nil {
		return nil, err
	}
	return natsconn.Connect(urls, append(options, nats.UserInfo(natscred.ServiceUser, token))...)
}

func (c *check) printf(format string, values ...any) {
	fmt.Fprintf(c.stdout, format+"\n", values...)
}

// run returns an error for each note that stays, and for whatever keeps it from knowing.
func (c *check) run(ctx context.Context) error {
	counted, unknown := c.counted(ctx)
	if len(counted) == 0 {
		if unknown != nil {
			return unknown
		}
		return c.withoutNote(ctx)
	}
	for _, n := range counted {
		s, _, err := c.streamOf(n)
		if err != nil {
			return err
		}
		if len(s.servers) != hubServers {
			return errors.Join(unknown, fmt.Errorf("every note stays: %s", n.stays(s.servers, nil)))
		}
	}
	if now := c.now(); !turnsFit(now, c.freezeEnds) {
		return errors.Join(unknown, errors.New("every note stays: turns of the lead start only between 08:00Z and 01:30Z, or earlier than 30 minutes before the end of a freeze that --freeze-ends names"))
	}
	if !c.freezeEnds.IsZero() {
		c.printf("the operator names a freeze that ends at %s", c.freezeEnds.UTC().Format(time.RFC3339))
	}
	return errors.Join(unknown, c.settle(ctx, counted))
}

// counted prints each note and gives those under a present identity.
func (c *check) counted(ctx context.Context) (counted []note, unknown error) {
	notes, unknown := c.hub.notes(ctx)
	if len(notes) == 0 {
		return nil, unknown
	}
	present, told, err := c.hub.identities(ctx)
	if err != nil {
		return nil, errors.Join(unknown, fmt.Errorf("every note stays: %w", err))
	}
	c.clock = told
	for _, n := range notes {
		c.printf("%s", n)
		switch n.store = present.StoreOf(n.sign, n.notedAt); n.store {
		case signkey.Earlier:
			c.printf("%s: counts for nothing, since its store has another identity now", n.key)
		case signkey.Unsettled:
			unknown = errors.Join(unknown, fmt.Errorf("%s stays: nothing shows whether its store is a present one", n.key))
		default:
			counted = append(counted, n)
		}
	}
	return counted, unknown
}

// withoutNote leaves the entry of an interrupted run, since without a note nothing shows which server lacks
// nothing.
func (c *check) withoutNote(ctx context.Context) error {
	c.printf("no note counts, so no lead moves")
	found, err := c.record.read(ctx)
	if err != nil {
		return err
	}
	if _, stands := found.stand[ownEntry]; stands {
		return fmt.Errorf("%s has the entry %s of an interrupted run, and without a note nothing shows which server lacks messages: compare the servers, then take the entry out by hand", topology.LackingServers, ownEntry)
	}
	return nil
}

func (c *check) streamOf(n note) (*side, string, error) {
	stream := bus.Stream
	if n.store == signkey.Mailboxes {
		stream = native.MailboxStream
	}
	s, err := c.hub.of(stream)
	return s, stream, err
}

// settle lets the servers of each noted store lead in turn, and ends the notes that they prove. The
// command's entry goes before the notes do, so that an interruption between the two leaves a note, for
// which the next run asks the servers again.
func (c *check) settle(ctx context.Context, notes []note) error {
	turns, cancel := context.WithTimeout(ctx, turnsLimit)
	defer cancel()
	if err := c.record.begin(turns, ownEntryAt(c.now(), c.freezeEnds)); err != nil {
		return fmt.Errorf("every note stays, and no lead moved: %w", err)
	}
	var unsettled error
	for _, store := range []signkey.Store{signkey.Log, signkey.Mailboxes} {
		of := slices.DeleteFunc(slices.Clone(notes), func(n note) bool { return n.store != store })
		if len(of) == 0 {
			continue
		}
		if err := c.turns(turns, of); err != nil {
			unsettled = errors.Join(unsettled, err)
		}
		if turns.Err() != nil {
			return fmt.Errorf("the run ended before its last turn: every note and the entry %s stay, so run the command again: %w", ownEntry, unsettled)
		}
	}
	if unsettled != nil {
		return errors.Join(c.ended(ctx, notes, entries{}, false), fmt.Errorf("the entry %s stays in %s: %w", ownEntry, topology.LackingServers, unsettled))
	}
	last, err := c.record.end(ctx)
	if err != nil {
		return fmt.Errorf("every note stays, and the entry %s can stand, so run the command again: %w", ownEntry, err)
	}
	return c.ended(ctx, notes, last, true)
}

// ended ends each proven note where it may, and returns an error for each that stays.
func (c *check) ended(ctx context.Context, notes []note, last entries, may bool) error {
	var stay error
	for _, n := range notes {
		s, _, err := c.streamOf(n)
		if err != nil {
			return err
		}
		lacking, _ := last.against(s)
		reason := n.stays(s.servers, lacking)
		switch {
		case reason == "" && !may:
			reason = "the lead is not back at a server that lacks nothing, so run the command again"
		case reason == "":
			if err := c.hub.end(ctx, n); err != nil {
				reason = fmt.Sprintf("run the command again: %v", err)
			}
		}
		if reason != "" {
			stay = errors.Join(stay, fmt.Errorf("%s stays: %s", n.key, reason))
			continue
		}
		c.printf("%s: removed, since all %d servers show %s", n.key, len(s.servers), n.answers[s.servers[0]])
	}
	return stay
}

// turns lets each server lead the stream of notes and judges what it shows, and ends with the lead at a
// server that lacks nothing of them. Without such a server it returns an error.
func (c *check) turns(ctx context.Context, notes []note) error {
	s, stream, err := c.streamOf(notes[0])
	if err != nil {
		return err
	}
	var complete []string
	for _, server := range s.servers {
		if err := c.turn(ctx, s, stream, server, notes); err != nil {
			c.printf("%s: nothing is known of %s: %v", stream, server, err)
		} else if !slices.ContainsFunc(notes, func(n note) bool { return !n.isShownBy(server) }) {
			complete = append(complete, server)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	refused := fmt.Errorf("no server showed all that %s has to hold", stream)
	for _, server := range slices.Backward(complete) {
		if refused = c.give(ctx, s, stream, server); refused == nil {
			c.printf("%s: %s leads", stream, server)
			return nil
		}
	}
	return refused
}

func (c *check) turn(ctx context.Context, s *side, stream, server string, notes []note) error {
	ctx, cancel := context.WithTimeout(ctx, turnLimit)
	defer cancel()
	if err := c.give(ctx, s, stream, server); err != nil {
		return err
	}
	for _, n := range notes {
		answer, err := c.ask(ctx, s, stream, server, n)
		if err == nil && answer == signkey.Wrong {
			if err = clock.Real().Sleep(ctx, wrongPause); err == nil {
				answer, err = c.ask(ctx, s, stream, server, n)
			}
		}
		if err != nil {
			return err
		}
		n.answers[server] = answer
		c.printf("%s: %s shows %s", n.key, server, answer)
	}
	return nil
}

func (c *check) ask(ctx context.Context, s *side, stream, server string, n note) (signkey.Answer, error) {
	shown, err := s.show(ctx, stream, server, n.sign)
	if err != nil {
		return signkey.Unknown, err
	}
	shown.At = c.clock.now()
	return signkey.Judge(n.store, n.sign, shown), nil
}

// give gives server the lead of stream, and no lead to a server that the record names at this moment.
func (c *check) give(ctx context.Context, s *side, stream, server string) error {
	ctx, cancel := context.WithTimeout(ctx, turnLimit)
	defer cancel()
	found, err := c.record.read(ctx)
	if err != nil {
		return err
	}
	if _, named := found.against(s); slices.Contains(named, server) {
		return fmt.Errorf("%s names it, so it gets no lead", topology.LackingServers)
	}
	_, err = s.lead(ctx, stream, server)
	return err
}
