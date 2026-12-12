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

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

const serviceTokenAccount = "system:serviceaccount:example-ns:example-listener"

// unsignedToken is a platform token naming serviceTokenAccount, issued at issued and lapsing at
// expiry, which the test's ServiceToken reads unverified.
func unsignedToken(issued, expiry time.Time) string {
	encode := func(v any) string {
		raw, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	return encode(map[string]string{"alg": "none"}) + "." +
		encode(map[string]any{"sub": serviceTokenAccount, "iat": issued.Unix(), "exp": expiry.Unix()}) + ".unsigned"
}

// A bus connection presenting a service's token file moves to the later token the file holds,
// natscred.ServiceRenewBefore ahead of the one it connected with, by one reconnect, and stays up.
// The keeper first dials a throwaway connection (a probe) with the later token and reconnects only
// once that is admitted. The test moves the keeper's clock through the first renewal and any polls
// for the reconnect. Once the keeper arms the later token's renewal, it has finished the first and
// waits for the next; the test then reads what the server admitted and what the auth service was
// presented, and checks that the connection is up.
//
// The row counts what the server admitted, not presentations or reconnects. Two bounds on the
// real clock can refuse a presentation of the later token on correct code, and the row can take
// neither off: the server refuses a client whose callout the auth service has not answered within
// its 2 s authorization timeout (testnats.CalloutAuthTimeout), and the auth service refuses a
// decision past its own budget. A probe so refused is tried again, and so is a reconnect, which
// nats.go counts at its dial (nats.go v1.55.0 doReconnect), so on correct code the auth service
// can be presented the later token more than twice and nats.go can count more than one reconnect.
// Neither bound can admit a client, so neither can add to a count of admissions. The server closes
// each client it refuses at authorization with the reason AuthenticationViolation, whichever bound
// refused it, so the row reads each connection whose CONNECT named the client or its probe, and
// that the server's record lists open or closed with any other reason, as admitted
// (serviceTokenAdmissionsOf). From that record it requires exactly one probe admitted; after
// Dial, exactly one connection of the client's own admitted, the one whose server-assigned client
// ID the client is on at the end; and that probe taken before every connection the client made
// after Dial (the server numbers its connections in the order it takes them). The IDs prove server
// acceptance order, not authorization completion order. It also requires that no call after Dial presented
// the first token to the auth service: the file only ever holds the two tokens, so each client the
// server admitted after Dial presented the later one. The first token is counted from after Dial,
// since Dial tries its connect again after a failed try (connectTrying), which presents it once
// more.
//
// Dial uses the test's give-up (bus.WithConnectTimeout) for its TCP/SOCKS5 dials and handshakes,
// not the client's 5 s connect timeout. The probe inherits that bound, so no client gives up on a
// handshake the server has yet to answer.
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
	services, err := config.ParseNATSServices("listener/example-hub/*="+serviceTokenAccount, boot.Settings{})
	require.NoError(t, err)
	settings := natscallout.Settings{
		URLs: []string{url}, SeedFile: write("service.seed", keys.ServiceSeed),
		IssuerSeedFile: write("issuer.seed", keys.IssuerSeed), XKeySeedFile: write("xkey.seed", keys.XKeySeed), Services: services,
	}
	deps := natscallout.Deps{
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
		Log: slog.New(slog.DiscardHandler),
	}
	service, err := natscallout.Start(t.Context(), settings, deps)
	require.NoError(t, err)
	t.Cleanup(service.Close)
	// No span of its own: the service can report ready late on a loaded machine with nothing wrong.
	ready := testwait.Context(t)
	require.NoError(t, service.Ready(ready))
	count := func(token string) int {
		mu.Lock()
		defer mu.Unlock()
		n := 0
		for _, each := range presented {
			if each == token {
				n++
			}
		}
		return n
	}

	// Keep both expiries far in the wall-clock future but inside the auth service's
	// one-hour limit from issue. The token stores both times in whole seconds.
	fake := clocktest.New(time.Now().Truncate(time.Second))
	issued := fake.Now()
	firstExpiry, laterExpiry := issued.Add(40*time.Minute), issued.Add(55*time.Minute)
	first := unsignedToken(issued, firstExpiry)
	tokenFile := write("token", first)
	environment := map[string]string{bus.ServiceTokenFileEnvVar: tokenFile, bus.AllowRemoteEnvVar: "1"}
	nc, err := bus.Dial("service-token-test", []string{url}, func(name string) (string, bool) {
		value, set := environment[name]
		return value, set
	}, bus.WithClock(fake), bus.WithConnectTimeout(bus.UntilGiveUp(t)))
	require.NoError(t, err)
	defer nc.Close()
	require.True(t, nc.IsConnected())
	dialled, err := nc.GetClientID()
	require.NoError(t, err)
	// Finish every decision from Dial before counting the first token. Close ends delivery and
	// waits for every started decision, including verifications delayed past their client's
	// failed handshake. It leaves the admitted client connected to the same server.
	service.Close()
	service, err = natscallout.Start(t.Context(), settings, deps)
	require.NoError(t, err)
	t.Cleanup(service.Close)
	require.NoError(t, service.Ready(ready))
	presentedByDial := count(first)

	firstRenewal := firstExpiry.Add(-natscred.ServiceRenewBefore)
	fake.AwaitArmedAt(t, "the keeper's renewal of the first token", firstRenewal)
	later := unsignedToken(issued, laterExpiry)
	require.NoError(t, os.WriteFile(tokenFile, []byte(later), 0o600))
	fake.Set(firstRenewal)

	laterRenewal := laterExpiry.Add(-natscred.ServiceRenewBefore)
	testwait.Until(t, fmt.Sprintf("the keeper's renewal of the later token armed for %s", laterRenewal), func() ([]time.Time, bool) {
		armed := fake.Armed()
		if slices.ContainsFunc(armed, laterRenewal.Equal) {
			return armed, true
		}
		// The keeper can poll at one-second intervals until the reconnect presents its token.
		// Check under the fake's lock so an armed renewal can never be mistaken for a poll.
		fake.SetWhen(func(now time.Time, pending []time.Time) (time.Time, bool) {
			if len(pending) > 0 && pending[0].Before(laterRenewal) && pending[0].Equal(now.Add(time.Second)) {
				return pending[0], true
			}
			return time.Time{}, false
		})
		return armed, false
	})
	testwait.Until(t, "the connection to be back up", func() (fmt.Stringer, bool) { return nc.Status(), nc.IsConnected() })
	require.Equal(t, presentedByDial, count(first), "no call after Dial presents the first token to the auth service")
	current, err := nc.GetClientID()
	require.NoError(t, err)
	admissions := serviceTokenAdmissionsOf(t, server, nc.Opts.Name, dialled, current)
	require.Len(t, admissions.probes, 1, "the server admits exactly one probe of the keeper: %+v", admissions)
	require.Equal(t, []uint64{current}, admissions.reconnects,
		"after Dial the server admits exactly one connection of the client, the one it is on at the end: %+v", admissions)
	// Client IDs order server acceptance, not authorization completion.
	require.Less(t, admissions.probes[0], admissions.tries[0],
		"the server takes the probe it admitted before every connection the client makes after Dial: %+v", admissions)
}

// serviceTokenAdmissions is what a callout server's record of its connections says of a service
// token client and its keeper's probes, each connection by the client ID the server gave it, in
// the order the server took them. probes holds each probe the server admitted. Of the client's own
// connections after the one its Dial ended on, tries holds each the server took, and reconnects
// each it admitted. open holds each of those, and each probe, that the record still lists open,
// the connection the client is on aside.
type serviceTokenAdmissions struct {
	probes, tries, reconnects, open []uint64
}

// serviceTokenAdmissionsOf reads server's record of every connection it took
// (testnats.Server.Connections) for the client named name, whose Dial ended on the connection
// dialled and which is now on current, and for the probes its keeper dialled, which natscred names
// after the client with " probe" added. It reads that record once it lists every such probe, and
// every connection of the client after dialled but current, as closed: a connection's reason is
// final once it is closed, and until then a refused one can still be listed open, since nats-server
// v2.15.1 lets the client read its refusal before it takes the connection off its list of open
// ones (closeConnection, client.go:6296-6335). On correct code each of them closes: the server
// closes each client it refuses at authorization itself, and the keeper closes each probe the
// server admits, and the client its connection as it reconnects. A connection counts as admitted
// when it is current, which the client is connected on, or closed with any reason but
// AuthenticationViolation, the one the server closes a refused client with. The wait goes through
// the shared wait (testwait.Until), whose one end is the give-up.
func serviceTokenAdmissionsOf(t *testing.T, server *testnats.Server, name string, dialled, current uint64) serviceTokenAdmissions {
	t.Helper()
	probe := name + " probe"
	refused := natsserver.AuthenticationViolation.String()
	what := fmt.Sprintf("the server to list each probe of %q, and each connection of it after %d but %d, as closed", name, dialled, current)
	return testwait.Until(t, what, func() (serviceTokenAdmissions, bool) {
		var read serviceTokenAdmissions
		for _, connection := range server.Connections(t) {
			own := connection.Name == name && connection.Cid > dialled
			if connection.Name != probe && !own {
				continue
			}
			if own {
				read.tries = append(read.tries, connection.Cid)
			}
			if connection.Stop == nil && connection.Cid != current {
				read.open = append(read.open, connection.Cid)
				continue
			}
			if connection.Reason == refused {
				continue
			}
			if own {
				read.reconnects = append(read.reconnects, connection.Cid)
			} else {
				read.probes = append(read.probes, connection.Cid)
			}
		}
		return read, len(read.open) == 0
	})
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
func TestADiscardedReplacementConnectionLeavesNoKeeperRunning(t *testing.T) {
	// Not parallel: it reads back every goroutine of the process (natscredGoroutines), so a
	// parallel test's keeper would count as its own, and it calls t.Setenv (the two seed variables,
	// in unsetNkeyEnvironment).
	unsetNkeyEnvironment(t)
	requireNoNatscredGoroutine(t, "before the test, left by an earlier one")
	tokenFile := filepath.Join(t.TempDir(), "token")
	issued := time.Now()
	require.NoError(t, os.WriteFile(tokenFile, []byte(unsignedToken(issued, issued.Add(50*time.Minute))), 0o600))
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
	testwait.Until(t, "the live connection's keeper, its callback dispatcher and the stuck state", func() (string, bool) {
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
