package logmove

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"k8s.io/client-go/kubernetes"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsconn"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/topology"
)

const (
	oldAPI        = "$JS.OLD.API"
	mirrorPrefix  = "MIRROR."
	longestWait   = time.Minute
	slowWrite     = 11 * time.Second
	slowRequest   = 5 * time.Second
	dialWait      = 10 * time.Second
	reconnectWait = 250 * time.Millisecond
	leaveFor      = time.Minute
	leaveEvery    = 5 * time.Second
)

const usageText = `usage: envoy-infra log-move copy    <servers> [--again <store>]
       envoy-infra log-move compare <servers>
       envoy-infra log-move switch  <servers> <deployment> [--limit <duration>]
       envoy-infra log-move back    <servers> <deployment>
  <servers> is --old-servers <urls> --new-servers <urls> --token-file <path> [--stores <names>] [--max-bytes <store>=<bytes>]...
  <deployment> is --namespace <name> --log-service <name> --old-name <dns name> --new-name <dns name> --listener <name> --new-health <urls>

  Moves Envoy's message log, and the stores beside it, from the old NATS servers to the new ones, over
  the link that the deployment makes between the two.

  copy makes a mirror of each store on the new servers and ends once each has every message. No program
    notices it. It can run again at any time before the switch. --again deletes one mirror first and
    makes it anew, for one that does not go on. It also deletes a store that back has kept.
  compare reads each store on the old servers and on each of the new ones, and compares every message's
    number, subject, headers, body and time. It changes nothing and can take long.
  switch is the move. It stops the webhook listener, waits until ClickHouse has read the CI events to
    their end, since these do not go over, and lets the old stores take nothing new. Once the
    mirrors have everything it makes them the stores, sets each reader to its place, opens the new
    stores, turns the log's name, starts the listener and ends the connections to the old servers for a
    minute. A sender is refused meanwhile, and sends again. Where a step fails before the new stores
    open, or the wait passes --limit (1 minute unless given), the old stores open again and the command
    fails. It names each message that the old servers stored only after its last look. Their senders had
    given up waiting by then, and nearly all of them send again.
  back opens the old stores again. Once a new store has taken a message, that one would be lost, so back
    ends the switch instead, and fails. Where one takes a message only while the old stores open, back does
    the rest, keeps that store, names the message and fails. After it, the next switch needs copy first.

  A command that died is started again, with switch to go on or with back. It reads in the stores how
  far the last one came, and in the listener's Deployment how many pods that had. Two commands must not
  run at once, and no deploy that changes the listener's Deployment may run during a switch.

  After a switch, restart the new servers one by one: until then they do not know the message ids from
  before it, so a message that is sent again is stored twice.

  --token-file is the token of the command's own service account for the auth service. It is read again for
    each connection.
  --stores names the stores that go over, comma-separated. Without it all of them do. switch and back turn
    the log's name for every program, so for them it leaves out no store that the old servers have.
  --max-bytes gives a store another byte limit on the new servers. It can be given for more than one.
  --new-health is the health page of each of the new servers, comma-separated.

  Exit codes: 0 done; 1 refused or gone back, or back has kept a store or ended the switch, and for copy
    and compare each failure; 3 switch or back did not end, or cannot tell. After any code but 0 and 1, a crash's 2 among
    them, start the same command again.
`

type options struct {
	oldServers, newServers, tokenFile, stores string
	again                                     string
	limit                                     time.Duration
	maxBytes                                  map[string]int64
	namespace, service, oldName, newName      string
	listener, health                          string
	leaveFor, slowWrite, slowRequest          time.Duration
}

// Command runs the envoy-infra log-move command that args start with, and returns its exit code. kube opens
// the cluster that the command runs in.
func Command(ctx context.Context, args []string, stdout, stderr io.Writer, kube func() (kubernetes.Interface, error)) int {
	word := ""
	if len(args) > 0 {
		word = args[0]
	}
	if slices.Contains([]string{"-h", "-help", "--help"}, word) {
		_, _ = fmt.Fprint(stderr, usageText)
		return 0
	}
	o, err := parse(word, args)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "envoy-infra log-move: %v\n%s", err, usageText)
		return 1
	}
	var mu sync.Mutex
	say := func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		_, _ = fmt.Fprintf(stdout, "%s %s\n", time.Now().UTC().Format("15:04:05.000"), fmt.Sprintf(format, args...))
	}
	if err := o.run(ctx, word, kube, say); err != nil {
		_, _ = fmt.Fprintf(stderr, "envoy-infra log-move %s: %v\n", word, err)
		return exitCode(word, err)
	}
	return 0
}

func exitCode(word string, err error) int {
	if (word == "switch" || word == "back") && !errors.As(err, new(settled)) {
		return 3
	}
	return 1
}

func parse(word string, args []string) (o options, err error) {
	o.maxBytes, o.leaveFor, o.slowWrite, o.slowRequest = map[string]int64{}, leaveFor, slowWrite, slowRequest
	flags := flag.NewFlagSet(word, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&o.oldServers, "old-servers", "", "")
	flags.StringVar(&o.newServers, "new-servers", "", "")
	flags.StringVar(&o.tokenFile, "token-file", "", "")
	flags.StringVar(&o.stores, "stores", "", "")
	flags.Func("max-bytes", "", func(value string) error {
		store, limit, _ := strings.Cut(value, "=")
		bytes, err := strconv.ParseInt(limit, 10, 64)
		if err != nil || bytes <= 0 {
			return errors.New("want <store>=<bytes>")
		}
		o.maxBytes[store] = bytes
		return nil
	})
	needed := map[string]*string{"old-servers": &o.oldServers, "new-servers": &o.newServers, "token-file": &o.tokenFile}
	switch word {
	case "copy":
		flags.StringVar(&o.again, "again", "", "")
	case "compare":
	case "switch", "back":
		for name, value := range map[string]*string{
			"namespace": &o.namespace, "log-service": &o.service, "old-name": &o.oldName, "new-name": &o.newName, "listener": &o.listener, "new-health": &o.health,
		} {
			flags.StringVar(value, name, "", "")
			needed[name] = value
		}
		if word == "switch" {
			flags.DurationVar(&o.limit, "limit", longestWait, "")
		}
	default:
		return o, errors.New("the command is copy, compare, switch or back")
	}
	if err := flags.Parse(args[1:]); err != nil {
		return o, err
	}
	if flags.NArg() > 0 {
		return o, errors.New("it takes no words after its flags")
	}
	for name, value := range needed {
		if *value == "" {
			return o, fmt.Errorf("--%s is required", name)
		}
	}
	if word == "switch" && o.limit <= 0 {
		return o, errors.New("--limit must be above 0")
	}
	known, err := o.chosen()
	if err != nil {
		return o, err
	}
	for store := range o.maxBytes {
		if !slices.Contains(known, store) {
			return o, fmt.Errorf("--max-bytes names %s, which does not go over", store)
		}
	}
	if o.again != "" && !slices.Contains(known, o.again) {
		return o, fmt.Errorf("--again names %s, which does not go over", o.again)
	}
	return o, nil
}

func (o options) chosen() ([]string, error) {
	if o.stores == "" {
		return slices.Sorted(slices.Values(slices.Concat(slices.Collect(maps.Values(accounts))...))), nil
	}
	named := strings.Split(o.stores, ",")
	for _, stream := range named {
		if accountOf(stream) == "" {
			return nil, fmt.Errorf("--stores names %q, which is no store of the move", stream)
		}
	}
	slices.Sort(named)
	return slices.Compact(named), nil
}

func (o options) run(ctx context.Context, word string, kube func() (kubernetes.Interface, error), say func(string, ...any)) error {
	var opened []*nats.Conn
	defer func() {
		for _, conn := range opened {
			conn.Close()
		}
	}()
	connect := func(side, urls, user, inbox string) (Conn, error) {
		conn, err := o.connect(urls, user, inbox)
		if err != nil {
			return Conn{}, fmt.Errorf("connect to the %s servers as %s: %w", side, user, err)
		}
		opened = append(opened, conn)
		return Conn{conn}, nil
	}
	old, err := connect("old", o.oldServers, natscred.ServiceUser, natsgrant.OperatorInbox)
	if err != nil {
		return err
	}
	m := &Move{Old: old, API: oldAPI, Deliver: func(stream string) string { return mirrorPrefix + stream }, Limit: o.limit, SlowWrite: o.slowWrite, SlowRequest: o.slowRequest, Say: say}
	streams, err := o.chosen()
	if err != nil {
		return err
	}
	sides := map[string]Conn{}
	for _, stream := range streams {
		account := accountOf(stream)
		to, held := sides[account]
		if !held {
			if to, err = connect("new", o.newServers, natslayout.OperatorUser(account), natsgrant.OperatorInbox); err != nil {
				return err
			}
			sides[account] = to
		}
		m.Stores = append(m.Stores, Store{Stream: stream, To: to, MaxBytes: o.maxBytes[stream], Log: stream == bus.Stream})
	}
	switch word {
	case "copy":
		return m.Copy(ctx, o.again)
	case "compare":
		return m.Compare(ctx)
	}
	all, err := options{}.chosen()
	if err != nil {
		return err
	}
	for _, stream := range all {
		if slices.Contains(streams, stream) {
			continue
		}
		left, err := readStream(ctx, old, stream)
		if err != nil {
			return err
		}
		if left != nil {
			return settled{fmt.Errorf("--stores leaves out %s, which the old servers have, and %s turns the log's name for every program", stream, word)}
		}
	}
	system, err := connect("old", o.oldServers, natscred.ConnectionCutUser, natsgrant.ConnectionCutInbox)
	if err != nil {
		return err
	}
	cluster, err := kube()
	if err != nil {
		return err
	}
	m.World = &Cluster{
		Kube: cluster, Namespace: o.namespace, Service: o.service, OldName: o.oldName, NewName: o.newName, Webhooks: o.listener,
		System: system.Conn, Old: old.Conn, Health: strings.Split(o.health, ","), LeaveFor: o.leaveFor, LeaveEvery: leaveEvery, Say: say,
	}
	if word == "back" {
		return m.Back(ctx)
	}
	m.ReadOut = Reading{Stream: topology.CIEventsStream, Reader: topology.ClickHouseCIDurable}
	return m.Switch(ctx)
}

func (o options) connect(urls, user, inbox string) (*nats.Conn, error) {
	file := natscred.ServiceFile(o.tokenFile, "--token-file")
	if _, err := file.Read(); err != nil {
		return nil, err
	}
	return natsconn.Connect(urls,
		nats.UserInfoHandler(func() (string, string) {
			token, err := file.Read()
			if err != nil {
				return user, ""
			}
			return user, token
		}),
		nats.CustomInboxPrefix(inbox), nats.Name("envoy-infra-log-move"), nats.Timeout(dialWait), nats.ReconnectBufSize(-1),
		nats.MaxReconnects(-1), nats.ReconnectWait(reconnectWait), nats.ErrorHandler(func(*nats.Conn, *nats.Subscription, error) {}))
}
