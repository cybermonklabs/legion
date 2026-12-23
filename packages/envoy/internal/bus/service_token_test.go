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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

const serviceTokenAccount = "system:serviceaccount:example-ns:example-listener"

// unsignedToken is a platform token naming serviceTokenAccount and lapsing at expiry, which the
// test's ServiceToken reads unverified.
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
// succeeded, before its handshake (v1.55.0 nats.go:3578), and moves the connection's status to
// RECONNECTING again. Nor does it read nats.go's status-change channel, which holds ten moves and
// drops the rest. It counts the connection's cuts and returns by the connection's own callbacks,
// which nats.go runs once for each cut and once for each return, however many attempts the return
// took, and never drops: the row wraps the disconnect, reconnect and close callbacks the bus gave
// the connection and records each call in order. nats.go runs a connection's callbacks one at a
// time, in the order it queued them, so once the close's callback has run, every callback queued
// before it has run too. The row reads the cuts after the close. It also reads the order of the
// presentations and of the hub's record of the CONNECTs, while the connection is still open.
//
// The keeper reads and waits on a fake clock the row moves (bus.WithKeeperClock): past its renewal
// of the first token and each wait between its tries, until it arms the renewal of the later one.
// It waits there on a clock nothing moves again, so it makes no other cut while the row runs.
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
	// The auth service's lines, printed with the connection's when the row fails: they count the
	// CONNECTs it refused and say why.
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
			// The account as the listener's entry was listed, kind and all.
			account := identity.Account{Kind: services[0].Account.Kind, Address: claims.Sub}
			return identity.Caller{Account: account, IssuedAt: time.Unix(claims.Iat, 0), Expiry: time.Unix(claims.Exp, 0)}, nil
		},
		Log: slog.New(slog.NewTextHandler(serviceLog, nil)),
	})
	require.NoError(t, err)
	t.Cleanup(service.Close)
	// No span of its own: the service can report ready late on a loaded machine with nothing wrong.
	ready := testwait.Context(t)
	require.NoError(t, service.Ready(ready))
	// presentations is each token the auth service was presented, in the order its decisions read
	// them: "first", "later" or "another" for a token that is neither. Each decision runs on a
	// goroutine of its own, so one that a loaded machine holds up can read its token after a later
	// CONNECT's. The row's order check below fails on that only when a refused Dial attempt's
	// decision reads its token after the keeper's probe does, which comes after Dial's next try (a
	// second after the refusal) was admitted and the row wrote the later token.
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

	// The fake stands on a whole second, so each token's expiry, which the token carries to the
	// second, falls exactly on the deadline the keeper arms for it.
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
	// events is each callback nats.go has run on the connection, in its order: "cut" for a
	// disconnect, "return" for a reconnect and "close" for the close. Only this connection's
	// callbacks are wrapped: the probe has none.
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

	later = unsignedToken(start.Add(50 * time.Minute))
	require.NoError(t, os.WriteFile(tokenFile, []byte(later), 0o600))
	renewal := start.Add(50*time.Minute - natscred.ServiceRenewBefore)
	for {
		armed := keeperClock.AwaitArmedWhere(t, "the keeper to arm the later token's renewal, or a wait before it", func(armed []time.Time) bool {
			return len(armed) > 0
		})
		if slices.ContainsFunc(armed, renewal.Equal) {
			break
		}
		keeperClock.Set(armed[0])
	}
	testwait.Until(t, "the connection to come back from the keeper's cut", func() (string, bool) {
		got := recorded()
		return fmt.Sprintf("callbacks %v, %s, presented %v", got, nc.Status(), presentations()), slices.Contains(got, "return") && nc.IsConnected()
	})
	// The hub's record of the connection's CONNECTs and its probes', in the order it took them. A
	// loaded machine leaves CONNECTs in it that were made again, refused or given up on by the
	// client after the hub admitted them, so the row reads its order alone: the connection's
	// reconnect is the last CONNECT of the two and still open, after a probe.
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
	testwait.Receive(t, "the connection's close callback, which nats.go runs after every callback it queued before it", closedRan)
	got := recorded()
	// The close reports a disconnect of its own, right before it, of the connection it found up.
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

// natscredDump is what one dump of every goroutine says of natscred's goroutines
// (natscredGoroutines).
type natscredDump struct {
	// all is how many goroutines run natscred's code, a keeper or the watcher of its connection's
	// close, and keepers how many of those are a service's keeper (serviceCredential.Keep).
	all, keepers int
	// dispatchers is how many goroutines run a nats.go connection's callback dispatcher
	// (asyncCBDispatcher), which runs a connection's ClosedCB.
	dispatchers int
	// stuck is whether some natscred goroutine runs and nothing the dump shows is on its way to end
	// any of them: every natscred goroutine is parked, and every dispatcher is idle, parked waiting
	// for a callback (sync.Cond.Wait).
	stuck bool
}

// natscredGoroutines reads one dump of every goroutine (natscredDump).
//
// Why a correct tree is never stuck once its connection's Close has returned: a keeper ends only
// when its context ends, and only its watcher (natscred's untilClosed, woken by the connection's
// CLOSED event) or a callback (a ClosedCB, on the dispatcher) can end that context. nats.go hands
// the CLOSED event to the watcher, and queues a callback for the dispatcher, before Close returns,
// and readies the goroutine it hands one to in that step; the runtime readies every goroutine
// waiting on a context's Done channel when the context ends, and every goroutine waiting on a
// channel when it is closed. So until the keeper has gone, one of the keeper, its watcher and the
// dispatchers is runnable, running or waiting on a lock. A keeper that ends only at a timer of its
// own (its token's renewal), however it waits for that timer, is stuck as soon as its connection's
// close has been handed out.
func natscredGoroutines() natscredDump {
	dump := natscredDump{stuck: true}
	for _, trace := range goroutinetest.Traces() {
		state := traceState(trace)
		// The runtime prints the package path's last element with its dots escaped,
		// github.com/nats-io/nats%2ego, so the match is on the method alone.
		dispatcher := strings.Contains(trace, ".(*asyncCallbacksHandler).asyncCBDispatcher(")
		if dispatcher {
			dump.dispatchers++
		}
		if strings.Contains(trace, "github.com/sjawhar/envoy/natscred.") {
			// A goroutine running natscred's code is judged by that rule alone, even on a
			// dispatcher: a keeper started there without its go waits in its own select, and the
			// dispatcher's rule would keep it from ever being stuck.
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

// parked reports whether a goroutine in state waits on an event no running code is about to
// bring: a select, a channel's receive or send, a sleep, a condition or a wait group, whatever
// timer it waits with. A goroutine waiting on a lock (sync.Mutex, sync.RWMutex, semacquire) is not
// parked, since the lock's holder lets it go: a correct keeper takes its connection's lock on its
// way out (RemoveStatusListener), which nats.go's own goroutines also take. Neither is one running,
// runnable, preempted, in a system call or in IO wait, which the kernel ends.
func parked(state string) bool {
	switch state {
	case "select", "select (no cases)", "chan receive", "chan send", "chan receive (nil chan)", "chan send (nil chan)",
		"sleep", "sync.Cond.Wait", "sync.WaitGroup.Wait":
		return true
	}
	return false
}

// traceState is the state a goroutine trace's header line names, "goroutine <id> [<state>]:",
// without how long the goroutine has waited in it (", 2 minutes").
func traceState(trace string) string {
	header, _, _ := strings.Cut(trace, "\n")
	_, state, _ := strings.Cut(header, "[")
	state, _, _ = strings.Cut(state, "]")
	state, _, _ = strings.Cut(state, ",")
	return state
}

// requireNoNatscredGoroutine waits for no natscred goroutine to run, and fails, naming how many
// still do and how many of those are service keepers, when, as soon as the ones left are stuck
// (natscredGoroutines). It ends on one of those two facts, never on a span: a keeper left beside
// its closed connection ends by itself at its token's renewal, about 40 minutes on with this
// file's 50-minute tokens (natscred.ServiceRenewBefore is 10), so a wait that ended only on the
// count would pass that keeper under any deadline past that, and a span short of it would be a
// guess at how slow a keeper's exit may be. The test binary's deadline (testwait.Until) is
// only a hang guard, for a natscred goroutine that never parks and never ends: one that runs for
// ever, or waits on a lock its holder never lets go.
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
	// The control of the stuck rule: with the connection live, its keeper and the keeper's watcher
	// wait for the token's renewal and the connection's close, and its callback dispatcher waits for a
	// callback, which is the stuck state the row fails on once the connection has closed. So the dump
	// must show the keeper, a dispatcher and stuck, or the rule cannot fire with this nats.go and this
	// runtime (a dispatcher name or a wait state it does not know), and every row it judges would pass.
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
