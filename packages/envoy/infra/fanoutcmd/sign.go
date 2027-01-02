package fanoutcmd

import (
	"cmp"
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
	"k8s.io/client-go/kubernetes"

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

const signUsage = `usage: ` + logURLsSetting + `=<urls> [` + nativeURLsSetting + `=<urls>] envoy-infra fanout sign (--token-file <path> | --seed-file <path>) [--inbox-prefix <prefix>] (--servers <name>[,<name>,<name>] | --kubeconfig <path> --namespace <ns> --statefulset <name> [--native-namespace <ns> --native-statefulset <name> [--native-stepdown-token-file <path>]] [--freeze-ends <time>])
  checks each note of a lost message (sign.<slice> in the bucket ` + native.FanoutBucket + `). While one stands, every slice
    of fan-out stops. The command lets each server lead the note's stream in turn and compares what it
    shows with the note. It removes a note when all servers show the right messages, or all servers show
    that they ended by age. Any other note stays. Without a note no lead moves, and none moves on a
    server that stands alone.
  Before you repair a server that the command names, run the command once more: fan-out can have written
    another note since. Repair the server only if that run prints "<store>: <server> leads" for each store
    that has a note, and could read each note and tell its store.
  ` + logURLsSetting + ` and ` + nativeURLsSetting + ` are the NATS addresses of fan-out itself, comma-separated:
    the servers of the log, and the servers of the mailboxes where those are others.
  --token-file holds an operator's token for the auth service, and --seed-file the nkey seed of a
    static user. Exactly one is required.
  --inbox-prefix is the prefix of the command's reply inboxes, where the user may take no other. With
    --token-file it is an operator's, ` + natsgrant.OperatorInbox + `, unless it is given.
  --servers names the NATS servers of a hub outside Kubernetes, each by its server_name: one server that
    stands alone, or the three of a cluster. It goes with none of the flags below and not with
    ` + nativeURLsSetting + `. Turns start at any hour there. The command keeps no record there: where it
    knows which server to repair, a line says "repair its store" of that server. Repair it once two
    runs in a row say so. Repair no other server.
  --native-stepdown-token-file holds a token for the login ` + natscred.StepDownUser + `, which then moves the lead on the servers
    of ` + nativeURLsSetting + `. It is needed where those have the account layout native: no operator may move a lead there.
  --namespace and --statefulset name the StatefulSet of the servers of ` + logURLsSetting + `, and
    --native-namespace and --native-statefulset that of the servers of ` + nativeURLsSetting + `. Each has three
    servers, and each set stands in a namespace of its own.
  --kubeconfig is a file whose current context is the hub's cluster. In each namespace it needs get on the
    StatefulSet, and get and update on the ConfigMap ` + topology.LackingServers + `, the record of that set.
    No server that the record names gets the lead, and while it names one each note of that set stays.
    Before the first turn on a set the command writes its own entry into the record, ` + ownEntry + `,
    and takes it out once a server that lacks nothing leads again. After an interruption the entry stays:
    run the command again. Without a note, a run takes it out once it is older than 30 minutes.
    A server that shows a wrong message where another shows the right one gets the entry
    ` + wrongEntry + `<server>. Only a person takes that one out, once the server is repaired.
    None gets one while it can hold the last copy of another note's message. Repair no other server.
  --freeze-ends is the end of the freeze that keeps the hub's machines from restarting, in RFC 3339.
    Without one, turns start only between 08:00Z and 01:30Z.
  Exit codes: 0 no note counts any more; 1 a note stays, or a failure; 2 usage.
`

type options struct {
	logURLs, nativeURLs            string
	tokenFile, seedFile, inbox     string
	nativeStepDownFile             string
	servers                        []string
	kubeconfig, namespace          string
	statefulSet, nativeStatefulSet string
	nativeNamespace                string
	freezeEnds                     time.Time
}

func readOptions(args []string, getenv func(string) string) (o options, err error) {
	flags := flag.NewFlagSet(program, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&o.tokenFile, "token-file", "", "the operator's token file")
	flags.StringVar(&o.seedFile, "seed-file", "", "the static user's nkey seed file")
	flags.StringVar(&o.inbox, "inbox-prefix", "", "the prefix of the reply inboxes")
	flags.Func("servers", "the names of the servers of a hub outside Kubernetes", func(value string) error {
		o.servers = strings.Split(value, ",")
		for i, name := range o.servers {
			o.servers[i] = strings.TrimSpace(name)
		}
		return nil
	})
	flags.StringVar(&o.nativeStepDownFile, "native-stepdown-token-file", "", "the token file of the login that moves the lead on the mailboxes' servers")
	flags.StringVar(&o.kubeconfig, "kubeconfig", "", "the kubeconfig file whose current context is the hub's cluster")
	flags.StringVar(&o.namespace, "namespace", "", "the namespace of the log's servers")
	flags.StringVar(&o.nativeNamespace, "native-namespace", "", "the namespace of the mailboxes' servers")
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
	case o.servers == nil && (o.kubeconfig == "" || o.namespace == "" || o.statefulSet == ""):
		return o, errors.New("--kubeconfig, --namespace and --statefulset are required, or --servers in their place")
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
	case o.servers != nil:
		return o, o.checkServers(flags)
	case (o.nativeURLs == "") != (o.nativeStatefulSet == ""), (o.nativeURLs == "") != (o.nativeNamespace == ""):
		return o, errors.New(nativeURLsSetting + ", --native-namespace and --native-statefulset go together")
	case o.nativeStepDownFile != "" && o.nativeURLs == "":
		return o, errors.New("--native-stepdown-token-file is for the servers of " + nativeURLsSetting)
	case o.nativeNamespace == o.namespace:
		return o, errors.New("--namespace and --native-namespace name one namespace, and each set of servers has one of its own")
	}
	return o, nil
}

// checkServers refuses names of --servers that are not one whole hub, and every setting of flags that is for a
// hub in Kubernetes or for a second set of servers.
func (o options) checkServers(flags *flag.FlagSet) error {
	var others []string
	flags.Visit(func(given *flag.Flag) {
		if !slices.Contains([]string{"servers", "token-file", "seed-file", "inbox-prefix"}, given.Name) {
			others = append(others, "--"+given.Name)
		}
	})
	if o.nativeURLs != "" {
		others = append(others, nativeURLsSetting)
	}
	different := slices.Compact(slices.Sorted(slices.Values(o.servers)))
	switch {
	case len(others) != 0:
		return errors.New("--servers does not go with " + strings.Join(others, ", "))
	case slices.Contains(different, "") || len(different) != len(o.servers) || len(different) != 1 && len(different) != hubServers:
		return errors.New("--servers takes one name or three different names")
	}
	return nil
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
	told       told
	now        func() time.Time
	freezeEnds time.Time
	stdout     io.Writer
}

func (c *check) open(ctx context.Context, o options) error {
	var client kubernetes.Interface
	if o.servers == nil {
		kubeconfig, err := os.ReadFile(o.kubeconfig)
		if err != nil {
			return fmt.Errorf("--kubeconfig names a file that could not be read: %w", redact.File(err))
		}
		if client, err = kubeclient.Open(string(kubeconfig)); err != nil {
			return err
		}
	}
	type set struct {
		urls, namespace, statefulSet string
		holds                        []topology.ServerSet
		stepDownFile                 string
	}
	sets := []set{{o.logURLs, o.namespace, o.statefulSet, []topology.ServerSet{topology.LogServers, topology.NativeServers}, ""}}
	if o.nativeURLs != "" {
		sets = []set{
			{o.logURLs, o.namespace, o.statefulSet, []topology.ServerSet{topology.LogServers}, ""},
			{o.nativeURLs, o.nativeNamespace, o.nativeStatefulSet, []topology.ServerSet{topology.NativeServers}, o.nativeStepDownFile},
		}
	}
	for _, set := range sets {
		opened := &side{servers: o.servers, alone: len(o.servers) == 1, sets: set.holds}
		if client != nil {
			servers, err := declaredServers(ctx, client, set.namespace, set.statefulSet)
			if err != nil {
				return err
			}
			opened.servers = servers
			opened.record = record{client: client, namespace: set.namespace, servers: servers}
		}
		conn, err := connect(set.urls, o)
		if err != nil {
			return fmt.Errorf("connect to the servers of %s: %w", cmp.Or(set.statefulSet, logURLsSetting), err)
		}
		opened.conn, opened.mover = conn, conn
		for _, held := range set.holds {
			c.hub[held] = opened
		}
		if set.stepDownFile != "" {
			if opened.mover, err = connectByToken(set.urls, natscred.StepDownUser, set.stepDownFile, "--native-stepdown-token-file", natsgrant.StepDownInbox); err != nil {
				return fmt.Errorf("connect to the servers of %s to move a lead: %w", set.statefulSet, err)
			}
		}
		if opened.js, err = conn.JetStream(); err != nil {
			return err
		}
	}
	return nil
}

func connect(urls string, o options) (*nats.Conn, error) {
	if o.seedFile == "" {
		return connectByToken(urls, natscred.ServiceUser, o.tokenFile, "--token-file", cmp.Or(o.inbox, natsgrant.OperatorInbox))
	}
	credential, err := nats.NkeyOptionFromSeed(o.seedFile)
	if err != nil {
		return nil, fmt.Errorf("--seed-file names a seed file that could not be read: %w", redact.File(err))
	}
	return natsconn.Connect(urls, connectOptions(o.inbox, credential)...)
}

func connectByToken(urls, user, file, named, inbox string) (*nats.Conn, error) {
	token, err := natscred.ServiceFile(file, named).Read()
	if err != nil {
		return nil, err
	}
	return natsconn.Connect(urls, connectOptions(inbox, nats.UserInfo(user, token))...)
}

func connectOptions(inbox string, credential nats.Option) []nats.Option {
	options := []nats.Option{credential, nats.Name("envoy-infra-fanout-sign"), nats.Timeout(10 * time.Second), nats.ReconnectBufSize(-1), nats.ErrorHandler(func(*nats.Conn, *nats.Subscription, error) {})}
	if inbox != "" {
		options = append(options, nats.CustomInboxPrefix(inbox))
	}
	return options
}

func (c *check) printf(format string, values ...any) {
	fmt.Fprintf(c.stdout, format+"\n", values...)
}

// run returns an error for each note that stays, and for whatever keeps it from knowing. Each set of servers
// has its turns, its entries and the end of its notes for itself.
func (c *check) run(ctx context.Context) error {
	counted, failed := c.counted(ctx)
	isKnown := failed == nil
	switch {
	case len(counted) != 0:
		if err := c.mayStart(counted); err != nil {
			return errors.Join(failed, err)
		}
	case isKnown:
		c.printf("no note counts, so no lead moves")
	}
	turns, cancel := context.WithTimeout(ctx, turnsLimit)
	defer cancel()
	for _, s := range c.hub.sides() {
		of := slices.DeleteFunc(slices.Clone(counted), func(n note) bool { return !s.mayHold(n.stream()) })
		switch {
		case len(of) != 0:
			failed = errors.Join(failed, c.settle(ctx, turns, s, of, isKnown))
		case isKnown:
			failed = errors.Join(failed, c.withoutNote(ctx, s))
		}
	}
	return failed
}

// mayStart refuses turns for notes on a set that has not the servers for a check, on a cluster of which one
// server alone is named, on a server that stands alone under three names, where the operator named the servers
// and the log stands on another one, and outside the permitted hours. Those hours are for Kubernetes: no plan
// restarts the machines of another hub at night.
func (c *check) mayStart(notes []note) error {
	for _, n := range notes {
		s, err := c.hub.of(n.stream())
		if err != nil {
			return err
		}
		if len(s.servers) != s.needs() {
			return fmt.Errorf("every note stays: %s", n.stays(s.needs(), s.servers, nil))
		}
		switch connected, isClustered := s.conn.ConnectedServerName(), s.conn.ConnectedClusterName() != ""; {
		case s.alone && isClustered:
			return errors.New("every note stays: --servers names one server, and that is one of a cluster, so name each server of the cluster")
		case !s.alone && connected != "" && !isClustered && s.record.client != nil:
			setting := nativeURLsSetting
			if s == c.hub[topology.LogServers] {
				setting = logURLsSetting
			}
			return fmt.Errorf("every note stays: the server %s stands alone, and in Kubernetes the check needs a cluster of three servers, so correct the addresses in %s", connected, setting)
		case !s.alone && connected != "" && !isClustered:
			return fmt.Errorf("every note stays: the server %s stands alone, so give --servers this name and no other", connected)
		}
	}
	log, err := c.hub.of(bus.Stream)
	if err != nil {
		return err
	}
	missing := slices.DeleteFunc(slices.Clone(c.told.logHolders), func(holder string) bool { return slices.Contains(log.servers, holder) })
	if log.record.client == nil && len(missing) != 0 {
		return fmt.Errorf("every note stays: the log also stands on %s, and the command was told of %s alone, so correct the names in --servers, or bring back the server that is away", strings.Join(missing, ", "), strings.Join(log.servers, ", "))
	}
	if log.record.client != nil && !turnsFit(c.now(), c.freezeEnds) {
		return errors.New("every note stays: turns of the lead start only between 08:00Z and 01:30Z, or earlier than 30 minutes before the end of a freeze that --freeze-ends names")
	}
	if !c.freezeEnds.IsZero() {
		c.printf("the operator names a freeze that ends at %s", c.freezeEnds.UTC().Format(time.RFC3339))
	}
	return nil
}

// counted prints each note and gives those under a present identity.
func (c *check) counted(ctx context.Context) (counted []note, unknown error) {
	notes, unknown := c.hub.notes(ctx)
	if len(notes) == 0 {
		return nil, unknown
	}
	told, err := c.hub.identities(ctx)
	if err != nil {
		return nil, errors.Join(unknown, fmt.Errorf("every note stays: %w", err))
	}
	c.told = told
	for _, n := range notes {
		c.printf("%s", n)
		switch n.store = told.present.StoreOf(n.sign, n.notedAt); n.store {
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

// withoutNote takes the entry of a run that was killed out of the record of s, for which no note counts. A
// younger entry can be that of a run that still goes on.
func (c *check) withoutNote(ctx context.Context, s *side) error {
	isOver := false
	last, err := s.record.end(ctx, func(own topology.LackingEntry) bool {
		isOver = c.now().Sub(own.Since) > turnsLimit
		return isOver
	}, nil)
	if err != nil {
		return err
	}
	if own, stands := last.stand[ownEntry]; stands {
		return fmt.Errorf("%s has the entry %s since %s, so another run can still be going: run the command again once the entry is older than 30 minutes", s.record, ownEntry, own.Since.UTC().Format(time.RFC3339))
	}
	if isOver {
		c.printf("%s: the entry %s of an interrupted run is out", s.record, ownEntry)
	}
	return nil
}

// settle lets the servers of s lead each noted store in turn, and ends the notes that they prove. The
// command's entry goes before the notes do, so that an interruption between the two leaves a note, for
// which the next run asks the servers again. The servers found wrong are named only after the last turn on
// s, since an entry keeps its server from the lead of every store there. isKnown says whether the command
// knows every note of the hub.
func (c *check) settle(ctx, turns context.Context, s *side, notes []note, isKnown bool) error {
	if err := s.record.begin(turns, ownEntryAt(c.now(), c.freezeEnds)); err != nil {
		return fmt.Errorf("every note of these servers stays, and no lead moved: %w", err)
	}
	var unsettled error
	for _, stream := range []string{bus.Stream, native.MailboxStream} {
		of := slices.DeleteFunc(slices.Clone(notes), func(n note) bool { return n.stream() != stream })
		if len(of) == 0 {
			continue
		}
		if err := c.turns(turns, s, stream, of); err != nil {
			unsettled = errors.Join(unsettled, err)
		}
		if ended := turns.Err(); ended != nil {
			if !errors.Is(unsettled, ended) {
				unsettled = errors.Join(unsettled, ended)
			}
			return fmt.Errorf("the run ended before its last turn: every note of these servers stays, so run the command again: %w", s.record.left(unsettled))
		}
	}
	wrong, unnamed := wrongServers(notes, isKnown, s.servers, c.now())
	if unsettled == nil && len(unnamed) != 0 {
		unsettled = fmt.Errorf("a wrong message showed at %s, and no server is known to be better, or it alone can have another noted message, or the command could not read or place every note", strings.Join(unnamed, ", "))
	}
	last, err := s.record.end(ctx, func(topology.LackingEntry) bool { return unsettled == nil }, wrong)
	if err != nil {
		return errors.Join(unsettled, fmt.Errorf("every note of these servers stays, and the entry %s can stand, so run the command again: %w", ownEntry, err))
	}
	for _, entry := range wrong {
		c.printf("%s", s.record.found(entry.Server))
	}
	return errors.Join(c.ended(ctx, s, notes, last, unsettled == nil), s.record.left(unsettled))
}

// ended ends each proven note where it may, and returns an error for each that stays.
func (c *check) ended(ctx context.Context, s *side, notes []note, last entries, may bool) error {
	var stay error
	shown := fmt.Sprintf("all %d servers show", len(s.servers))
	if s.alone {
		shown = s.servers[0] + " shows"
	}
	lacking, _ := last.against(s)
	for _, n := range notes {
		reason := n.stays(s.needs(), s.servers, lacking)
		switch {
		case reason == "" && !may:
			reason = "another line says what kept the run from its end, so run the command again"
		case reason == "":
			if err := c.hub.end(ctx, n); err != nil {
				reason = fmt.Sprintf("run the command again: %v", err)
			}
		}
		if reason != "" {
			stay = errors.Join(stay, fmt.Errorf("%s stays: %s", n.key, reason))
			continue
		}
		c.printf("%s: removed, since %s %s", n.key, shown, n.answers[s.servers[0]])
	}
	return stay
}

// turns lets each server lead the stream of notes and judges what it shows, and ends with the lead at a
// server that lacks nothing of them. Without such a server it returns an error.
func (c *check) turns(ctx context.Context, s *side, stream string, notes []note) error {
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
	shown.At = c.told.clock.now()
	return signkey.Judge(n.store, n.sign, shown), nil
}

// give gives server the lead of stream, and no lead to a server that the record names at this moment.
func (c *check) give(ctx context.Context, s *side, stream, server string) error {
	ctx, cancel := context.WithTimeout(ctx, turnLimit)
	defer cancel()
	found, err := s.record.read(ctx)
	if err != nil {
		return err
	}
	if _, named := found.against(s); slices.Contains(named, server) {
		return fmt.Errorf("%s names it, so it gets no lead", s.record)
	}
	_, err = s.lead(ctx, stream, server)
	return err
}
