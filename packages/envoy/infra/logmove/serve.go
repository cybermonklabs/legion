package logmove

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

const (
	serviceName = "envoy-infra-log-stores"
	healthAt    = ":8080"
)

const serveUsageText = `usage: envoy-infra log-stores serve --old-servers <urls> --new-servers <urls> --token-file <path> [--max-bytes <store>=<bytes>]...

  Makes each change of the stores that envoy-infra log-move asks for, until it is told to stop. It looks at the store
  on both sides before each change, and refuses one that would lose a message. It reads no message. Run one of it, and
  only while the log moves.

  It changes nothing for 5 seconds after its start, since a change of the one before it can still be on its way. Where
  it ends in the middle of a switch, start it again: the command waits for it, and until then the stores take nothing.

  --token-file is the token of the service's own account for the auth service. It is read again for each connection.
  --max-bytes gives a store another byte limit on the new servers. It can be given for more than one.

  GET /healthz on port 8080 answers 200 while it is signed in on both sides, and 503 otherwise.
`

// ServiceCommand runs the envoy-infra log-stores command that args start with until ctx ends, and returns its exit code.
func ServiceCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	word := ""
	if len(args) > 0 {
		word = args[0]
	}
	if slices.Contains([]string{"-h", "-help", "--help"}, word) {
		_, _ = fmt.Fprint(stderr, serveUsageText)
		return 0
	}
	o, err := parseService(word, args)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "envoy-infra log-stores: %v\n%s", err, serveUsageText)
		return 1
	}
	health, err := new(net.ListenConfig).Listen(ctx, "tcp", healthAt)
	if err == nil {
		err = o.serve(ctx, health, sayTo(stdout))
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "envoy-infra log-stores serve: %v\n", err)
		return 1
	}
	return 0
}

func sayTo(stdout io.Writer) func(format string, args ...any) {
	var mu sync.Mutex
	return func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		_, _ = fmt.Fprintf(stdout, "%s %s\n", time.Now().UTC().Format("15:04:05.000"), fmt.Sprintf(format, args...))
	}
}

type serviceOptions struct {
	options
	maxBytes map[string]int64
}

func parseService(word string, args []string) (o serviceOptions, err error) {
	if word != "serve" {
		return o, errors.New("the command is serve")
	}
	o.maxBytes = map[string]int64{}
	flags := o.servers(word)
	flags.Func("max-bytes", "", func(value string) error {
		store, limit, _ := strings.Cut(value, "=")
		if accountOf(store) == "" {
			return fmt.Errorf("%q is no store of the move", store)
		}
		bytes, err := strconv.ParseInt(limit, 10, 64)
		if err != nil || bytes <= 0 {
			return errors.New("want <store>=<bytes>")
		}
		o.maxBytes[store] = bytes
		return nil
	})
	return o, o.take(flags, args[1:], map[string]*string{})
}

func (o serviceOptions) serve(ctx context.Context, health net.Listener, say func(string, ...any)) error {
	defer func() { _ = health.Close() }()
	var signedIn []*nats.Conn
	defer func() {
		for _, conn := range signedIn {
			conn.Close()
		}
	}()
	connect := func(side, urls, user string) (*nats.Conn, error) {
		where := fmt.Sprintf("the %s servers as %s", side, user)
		conn, err := o.connect(urls, user, natsgrant.LogStoresInbox, serviceName, nats.RetryOnFailedConnect(true), nats.IgnoreAuthErrorAbort(),
			nats.ConnectHandler(func(*nats.Conn) { say("signed in on %s", where) }),
			nats.ReconnectHandler(func(*nats.Conn) { say("signed in again on %s", where) }),
			nats.DisconnectErrHandler(func(_ *nats.Conn, err error) { say("no connection to %s: %v", where, err) }),
			nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) { say("%s: %v", where, err) }),
		)
		if err != nil {
			return nil, fmt.Errorf("connect to %s: %w", where, err)
		}
		signedIn = append(signedIn, conn)
		return conn, nil
	}
	old, err := connect("old", o.oldServers, natscred.ServiceUser)
	if err != nil {
		return err
	}
	s := &Service{Old: Conn{old}, API: natslayout.OldHubAPI, Deliver: natslayout.MirrorDelivery, SlowWrite: o.slowWrite, SlowRequest: o.slowRequest, Say: say}
	hears := map[string]*nats.Conn{}
	for _, account := range slices.Sorted(maps.Keys(accounts)) {
		to, err := connect("new", o.newServers, natslayout.OperatorUser(account))
		if err != nil {
			return err
		}
		for _, stream := range accounts[account] {
			hears[stream] = to
			s.Stores = append(s.Stores, Store{Stream: stream, To: Conn{to}, MaxBytes: o.maxBytes[stream], Log: stream == bus.Stream})
		}
	}
	for _, store := range s.Stores {
		if _, err := s.hear(ctx, hears[store.Stream], store); err != nil {
			return err
		}
	}
	page := &http.Server{ReadHeaderTimeout: askWait, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path != "/healthz":
			http.NotFound(w, r)
		case slices.ContainsFunc(signedIn, func(conn *nats.Conn) bool { return !conn.IsConnected() }):
			http.Error(w, "not signed in on both sides", http.StatusServiceUnavailable)
		}
	})}
	failed := make(chan error, 1)
	go func() { failed <- page.Serve(health) }()
	defer func() { _ = page.Close() }()
	select {
	case <-ctx.Done():
		return nil
	case err := <-failed:
		return err
	}
}

func (s *Service) hear(ctx context.Context, on *nats.Conn, store Store) (*nats.Subscription, error) {
	k, prefix := s.keeper(store), requestsAbout(store.Stream)
	return on.QueueSubscribe(prefix+">", natsgrant.LogStoresQueue, func(message *nats.Msg) {
		raw, err := json.Marshal(k.answer(ctx, strings.TrimPrefix(message.Subject, prefix), message.Data))
		if err == nil {
			err = message.Respond(raw)
		}
		if err != nil {
			s.Say("%s: the answer did not go out: %v", message.Subject, err)
		}
	})
}
