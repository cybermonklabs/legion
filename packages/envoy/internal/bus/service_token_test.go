package bus_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

const serviceTokenAccount = "system:serviceaccount:example-ns:example-listener"

func unsignedToken(expiry time.Time) string {
	encode := func(v any) string {
		raw, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	return encode(map[string]string{"alg": "none"}) + "." +
		encode(map[string]any{"sub": serviceTokenAccount, "iat": time.Now().Unix(), "exp": expiry.Unix()}) + ".unsigned"
}

// If this test fails because it is brittle, delete it.
func TestAServiceTokenClientReconnectsBeforeItsTokenLapses(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	server, url := testnats.StartWithCalloutServer(t, keys)
	dir := t.TempDir()
	write := func(name, text string) string {
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
		return path
	}
	var mu sync.Mutex
	var presented []string
	serviceLog := &logtest.Buffer{}
	services, err := config.ParseNATSServices("listener/example-hub/*="+serviceTokenAccount, boot.Settings{})
	require.NoError(t, err)
	service, err := natscallout.Start(t.Context(), natscallout.Settings{
		URLs: []string{url}, SeedFile: write("service.seed", keys.ServiceSeed),
		IssuerSeedFile: write("issuer.seed", keys.IssuerSeed), XKeySeedFile: write("xkey.seed", keys.XKeySeed), Services: services,
	}, natscallout.Deps{
		ServiceToken: func(_ context.Context, raw string) (identity.Caller, error) {
			mu.Lock()
			presented = append(presented, raw)
			mu.Unlock()
			parts := strings.Split(raw, ".")
			payload, err := base64.RawURLEncoding.DecodeString(parts[1])
			if err != nil {
				return identity.Caller{}, err
			}
			var claims struct {
				Sub      string
				Iat, Exp int64
			}
			if err := json.Unmarshal(payload, &claims); err != nil {
				return identity.Caller{}, err
			}
			account := identity.Account{Kind: services[0].Account.Kind, Address: claims.Sub}
			return identity.Caller{Account: account, IssuedAt: time.Unix(claims.Iat, 0), Expiry: time.Unix(claims.Exp, 0)}, nil
		},
		Log: slog.New(slog.NewTextHandler(serviceLog, nil)),
	})
	require.NoError(t, err)
	t.Cleanup(service.Close)
	ready := testwait.Context(t)
	require.NoError(t, service.Ready(ready))
	var first, later string
	presentations := func() []string {
		mu.Lock()
		defer mu.Unlock()
		labels := make([]string, 0, len(presented))
		for _, each := range presented {
			switch each {
			case first:
				labels = append(labels, "first")
			case later:
				labels = append(labels, "later")
			default:
				labels = append(labels, "another")
			}
		}
		return labels
	}

	start := time.Unix(time.Now().Unix(), 0)
	keeperClock := clocktest.New(start)
	first = unsignedToken(start.Add(natscred.ServiceRenewBefore + 2*time.Second))
	tokenFile := write("token", first)
	environment := map[string]string{bus.ServiceTokenFileEnvVar: tokenFile, bus.AllowRemoteEnvVar: "1"}
	logs := captureBusLogs()
	nc, err := bus.Dial("service-token-test", []string{url}, func(name string) (string, bool) {
		value, set := environment[name]
		return value, set
	}, bus.WithLogger(logs.logger), bus.WithKeeperClock(keeperClock))
	require.NoError(t, err)
	defer nc.Close()
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the connection's lines:\n%s\nthe auth service's lines:\n%s", logs.String(), serviceLog.String())
		}
	})
	require.True(t, nc.IsConnected())
	var events []string
	note := func(event string) {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, event)
	}
	recorded := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(events)
	}
	disconnected, reconnected, closed := nc.DisconnectErrHandler(), nc.ReconnectHandler(), nc.ClosedHandler()
	nc.SetDisconnectErrHandler(func(c *nats.Conn, err error) {
		note("cut")
		if disconnected != nil {
			disconnected(c, err)
		}
	})
	nc.SetReconnectHandler(func(c *nats.Conn) {
		note("return")
		if reconnected != nil {
			reconnected(c)
		}
	})
	closedRan := make(chan struct{})
	nc.SetClosedHandler(func(c *nats.Conn) {
		if closed != nil {
			closed(c)
		}
		note("close")
		close(closedRan)
	})
	name := nc.Opts.Name
	reconnecting := nc.StatusChanged(nats.RECONNECTING)
	defer nc.RemoveStatusListener(reconnecting)
	wait := testwait.Context(t)
	if _, bounded := wait.Deadline(); !bounded {
		var cancel context.CancelFunc
		wait, cancel = context.WithTimeout(wait, testwait.PastTheRun)
		defer cancel()
	}
	giveUp, _ := wait.Deadline()

	later = unsignedToken(start.Add(50 * time.Minute))
	require.NoError(t, os.WriteFile(tokenFile, []byte(later), 0o600))
	renewal := start.Add(50*time.Minute - natscred.ServiceRenewBefore)
	if !testwait.Holds(time.Until(giveUp), testwait.Poll, func() bool {
		armed := keeperClock.Armed()
		select {
		case <-reconnecting:
			return true
		default:
		}
		if len(armed) > 0 {
			keeperClock.Set(armed[0])
		}
		return false
	}) {
		t.Fatalf("the keeper started no reconnect before the give-up; callbacks %v, %s, presented %v", recorded(), nc.Status(), presentations())
	}
	testwait.Until(t, "the connection to come back from the keeper's cut", func() (string, bool) {
		got := recorded()
		return fmt.Sprintf("callbacks %v, %s, presented %v", got, nc.Status(), presentations()), slices.Contains(got, "return") && nc.IsConnected()
	})
	var armed []time.Time
	pollDrained := false
	if !testwait.Holds(time.Until(giveUp), testwait.Poll, func() bool {
		armed = keeperClock.Armed()
		if slices.ContainsFunc(armed, renewal.Equal) {
			return true
		}
		if len(armed) > 0 && !pollDrained {
			keeperClock.Set(armed[0])
			pollDrained = true
		}
		return false
	}) {
		t.Fatalf("the keeper armed %v at %v; want the later token's renewal at %v after its reconnect poll", armed, keeperClock.Now(), renewal)
	}
	var record []string
	for _, connection := range server.Connections(t) {
		if connection.Name != name && connection.Name != name+" probe" {
			continue
		}
		state := "open"
		if connection.Stop != nil {
			state = connection.Reason
		}
		record = append(record, connection.Name+" ("+state+")")
	}
	t.Logf("the hub took the connection's and its probes' CONNECTs as %q", record)
	labels := presentations()

	nc.Close()
	select {
	case <-closedRan:
	case <-wait.Done():
		select {
		case <-closedRan:
		default:
			t.Fatal("the connection's close callback did not run; nats.go runs it after every callback it queued before it")
		}
	}
	got := recorded()
	before := got[:len(got)-1]
	if n := len(before); n >= 2 && before[n-1] == "cut" && before[n-2] == "return" {
		before = before[:n-1]
	}
	cuts := 0
	for _, event := range before {
		if event == "cut" {
			cuts++
		}
	}
	require.Equal(t, []string{"cut", "return"}, before, "the connection was cut %d times by the time the keeper armed the later token's renewal (its callbacks up to its close: %v), want once, and back once", cuts, got)
	probed := slices.IndexFunc(record, func(each string) bool { return strings.HasPrefix(each, name+" probe (") })
	require.True(t, probed >= 0 && record[len(record)-1] == name+" (open)",
		"the hub took the connection's and its probes' CONNECTs as %q; want the connection's reconnect last and open, after a probe", record)
	moved := slices.Index(labels, "later")
	require.True(t, moved >= 1 && len(labels)-moved >= 2 && !slices.Contains(labels[moved:], "first") && !slices.Contains(labels, "another"),
		"the auth service was presented %v; want the first token, then the later one at least twice (the admitted probe and the reconnect), and nothing else", labels)
}

type natscredDump struct {
	all, keepers int
	dispatchers  int
	stuck        bool
}

func natscredGoroutines() natscredDump {
	dump := natscredDump{stuck: true}
	for _, trace := range goroutinetest.Traces() {
		state := traceState(trace)
		dispatcher := strings.Contains(trace, ".(*asyncCallbacksHandler).asyncCBDispatcher(")
		if dispatcher {
			dump.dispatchers++
		}
		if strings.Contains(trace, "github.com/sjawhar/envoy/natscred.") {
			dump.all++
			dump.stuck = dump.stuck && parked(state)
			if strings.Contains(trace, "github.com/sjawhar/envoy/natscred.(*serviceCredential).Keep(") {
				dump.keepers++
			}
			continue
		}
		if dispatcher {
			dump.stuck = dump.stuck && state == "sync.Cond.Wait"
		}
	}
	dump.stuck = dump.stuck && dump.all > 0
	return dump
}

func parked(state string) bool {
	switch state {
	case "select", "select (no cases)", "chan receive", "chan send", "chan receive (nil chan)", "chan send (nil chan)",
		"sleep", "sync.Cond.Wait", "sync.WaitGroup.Wait":
		return true
	}
	return false
}

func traceState(trace string) string {
	header, _, _ := strings.Cut(trace, "\n")
	_, state, _ := strings.Cut(header, "[")
	state, _, _ = strings.Cut(state, "]")
	state, _, _ = strings.Cut(state, ",")
	return state
}

func requireNoNatscredGoroutine(t *testing.T, when string) {
	t.Helper()
	var last natscredDump
	testwait.Until(t, "no natscred goroutine to run "+when, func() (string, bool) {
		last = natscredGoroutines()
		return fmt.Sprintf("%+v", last), last.all == 0 || last.stuck
	})
	if last.all != 0 {
		t.Fatalf("%d natscred goroutines, %d of them service keepers, still run %s, each parked where no running code can wake it, want none", last.all, last.keepers, when)
	}
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it changes something the whole process shares: it calls t.Setenv (the two seed variables, in unsetNkeyEnvironment).
func TestADiscardedReplacementConnectionLeavesNoKeeperRunning(t *testing.T) {
	unsetNkeyEnvironment(t)
	requireNoNatscredGoroutine(t, "before the test, left by an earlier one")
	tokenFile := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(tokenFile, []byte(unsignedToken(time.Now().Add(50*time.Minute))), 0o600))
	environment := map[string]string{bus.ServiceTokenFileEnvVar: tokenFile, bus.AllowRemoteEnvVar: "1"}
	lookup := func(name string) (string, bool) {
		value, ok := environment[name]
		return value, ok
	}

	_, url := testnats.Start(t)
	nc, err := bus.Dial("keeper-count", []string{url}, lookup)
	require.NoError(t, err)
	testwait.UntilPolling(t, 50*time.Millisecond, "the live connection's keeper, its callback dispatcher and the stuck state", func() (string, bool) {
		dump := natscredGoroutines()
		return fmt.Sprintf("%+v", dump), dump.keepers == 1 && dump.dispatchers >= 1 && dump.stuck
	})
	nc.Close()
	requireNoNatscredGoroutine(t, "after that connection closed")

	closedConnectionIsReplacedOnce(t, func(string) []bus.ConnectOption {
		return []bus.ConnectOption{bus.WithEnvironment(lookup)}
	})
	requireNoNatscredGoroutine(t, "after the discard and the client's Close")
}
