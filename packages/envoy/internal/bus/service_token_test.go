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

	"github.com/stretchr/testify/require"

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

// A bus connection presenting a service's token file moves to the later token the file holds,
// natscred.ServiceRenewBefore ahead of the one it connected with, by one reconnect, and stays up.
// The keeper first dials a throwaway connection with the later token and cuts the connection only
// once that probe is admitted. So the connection is cut once and comes back once, the hub takes a
// probe's CONNECT before the reconnect's and none after it, and the auth service is presented the
// first token, then the later one, by the probe and by the reconnect, and nothing once the
// connection is back.
//
// The row reads no exact count of presentations or CONNECTs and not nats.go's Stats().Reconnects,
// which a loaded machine moves with nothing wrong. The auth service refuses a decision that runs
// past its budget, the hub a CONNECT it hears no answer to within its authorization timeout, and a
// client gives up on a CONNECT the hub admits after the client's handshake deadline. Each CONNECT
// that fails so is made again, presenting its token again: Dial's at its next try, the keeper's
// probe at its next servicePoll, and the reconnect at nats.go's next attempt, which
// Stats().Reconnects counts as a reconnect of its own, since nats.go counts each attempt whose dial
// succeeded, before its handshake (v1.55.0 nats.go:3578). So it counts the connection's cuts and
// returns by the connection's own events, the bus's `envoy nats disconnected` and `envoy nats
// reconnected` lines (nats.go reports one disconnect for each cut and one reconnect for each
// return, however many attempts the return took), and reads the order of the presentations and of
// the hub's record of the CONNECTs.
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

	first = unsignedToken(time.Now().Add(natscred.ServiceRenewBefore + 2*time.Second))
	tokenFile := write("token", first)
	environment := map[string]string{bus.ServiceTokenFileEnvVar: tokenFile, bus.AllowRemoteEnvVar: "1"}
	logs := captureBusLogs()
	nc, err := bus.Dial("service-token-test", []string{url}, func(name string) (string, bool) {
		value, set := environment[name]
		return value, set
	}, bus.WithLogger(logs.logger))
	require.NoError(t, err)
	defer nc.Close()
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the connection's lines:\n%s\nthe auth service's lines:\n%s", logs.String(), serviceLog.String())
		}
	})
	require.True(t, nc.IsConnected())
	name := nc.Opts.Name
	events := func() (cuts, returns int) {
		return logs.count(name, "envoy nats disconnected"), logs.count(name, "envoy nats reconnected")
	}

	later = unsignedToken(time.Now().Add(50 * time.Minute))
	require.NoError(t, os.WriteFile(tokenFile, []byte(later), 0o600))
	testwait.Until(t, "the connection to come back from the keeper's cut", func() (string, bool) {
		cuts, returns := events()
		return fmt.Sprintf("%d cut(s), %d return(s), %s, presented %v", cuts, returns, nc.Status(), presentations()), returns >= 1 && nc.IsConnected()
	})
	require.Never(t, func() bool {
		cuts, returns := events()
		return cuts > 1 || returns > 1
	}, 3*time.Second, 100*time.Millisecond, "the connection was cut again once it was back")
	cuts, returns := events()
	require.Equal(t, [2]int{1, 1}, [2]int{cuts, returns}, "the connection's cuts and returns")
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
	probed := slices.IndexFunc(record, func(each string) bool { return strings.HasPrefix(each, name+" probe (") })
	require.True(t, probed >= 0 && record[len(record)-1] == name+" (open)",
		"the hub took the connection's and its probes' CONNECTs as %q; want the connection's reconnect last and open, after a probe", record)
	labels := presentations()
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

// A replacement connection the client discards leaves no keeper running. The discard closes the
// connection with its ClosedCB cleared, so that its close starts no recovery
// (ensureConnWithContext), and a keeper that only that callback stopped ran on beside the closed
// connection until its token's renewal, most of an hour later. The test first dials one
// connection presenting a service token and sees its keeper, so the count can see one, then runs
// the client of TestAClosedConnectionIsReplacedOnceAndCloseLeavesNoneOpen on that token until a
// replacement is discarded and the client closed, and requires every natscred goroutine gone. The
// control is the keeper stopped by ClosedCB alone, as at ac2334299e: one keeper is left, parked
// until its token's renewal, and the row fails on it as soon as the client's Close has returned
// (requireNoNatscredGoroutine), not when a span runs out.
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
