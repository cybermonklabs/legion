// packages/envoy/internal/cipher/proxy/loss_open_calls_test.go
//
// What a loss of access does to the calls that are open when Dispatch tells the broker of it: the real
// request machine behind the proxy, over a store of its own, with one client that asks a stand-in
// Dispatch over the whole test and keeps its answers in memory. Each row has a caller who lost nothing
// beside the one who did.
package proxy

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// streamPrefix is the path prefix under which the stand-in services stream an answer (lineStreams).
const streamPrefix = "/v1/stream/"

// streamLine is each line of such an answer.
const streamLine = "a line of the stream\n"

// lineStreams is a service whose answer to a path under streamPrefix is a stream: one line at once,
// and one more each time the test asks for it (more), until the request ends.
type lineStreams struct {
	mu    sync.Mutex
	paths map[string]chan struct{}
}

func (s *lineStreams) of(path string) chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.paths == nil {
		s.paths = map[string]chan struct{}{}
	}
	if s.paths[path] == nil {
		s.paths[path] = make(chan struct{})
	}
	return s.paths[path]
}

// serve answers request with its stream, and reports whether its path is one.
func (s *lineStreams) serve(w http.ResponseWriter, request *http.Request) bool {
	if !strings.HasPrefix(request.URL.Path, streamPrefix) {
		return false
	}
	more := s.of(request.URL.Path)
	flusher := http.NewResponseController(w)
	for {
		if _, err := io.WriteString(w, streamLine); err != nil || flusher.Flush() != nil {
			return true
		}
		select {
		case <-request.Context().Done():
			return true
		case <-more:
		}
	}
}

// openCall is one call that stays open: say carries something over it both ways or along its answer,
// and rest reads it to its end, whose error is what the command sees.
type openCall struct {
	what string
	say  func(t *testing.T, when string)
	rest func() error
}

// carries fails t unless each of calls still carries.
func carries(t *testing.T, when string, calls []openCall) {
	t.Helper()
	for _, call := range calls {
		call.say(t, when)
	}
}

// allEnd waits for each of calls to end at the command.
func allEnd(t *testing.T, when string, calls []openCall) {
	t.Helper()
	for _, call := range calls {
		ended := make(chan error, 1)
		go func() { ended <- call.rest() }()
		testwait.Receive(t, call.what+" to end "+when, ended)
	}
}

// openStream opens a streamed answer of target through client, and reads its first line.
func openStream(t *testing.T, client *http.Client, streams *lineStreams, what, target string, headers ...string) openCall {
	t.Helper()
	request, err := newRequest(testwait.Context(t), http.MethodGet, target, "", headers...)
	if err != nil {
		t.Fatal(err)
	}
	answer, err := client.Do(request)
	if err != nil {
		t.Fatalf("open %s: %v", what, err)
	}
	return streamOf(t, streams, what, answer)
}

// streamOf is the call whose streamed answer has begun as answer, once its first line has come.
func streamOf(t *testing.T, streams *lineStreams, what string, answer *http.Response) openCall {
	t.Helper()
	t.Cleanup(func() { answer.Body.Close() })
	reader := bufio.NewReader(answer.Body)
	line := func(t *testing.T, when string) {
		t.Helper()
		if got, err := reader.ReadString('\n'); err != nil || got != streamLine {
			t.Fatalf("%s %s read %q (%v, answered %d); want the next line of its stream", what, when, got, err, answer.StatusCode)
		}
	}
	line(t, "as it opened")
	more := streams.of(answer.Request.URL.Path)
	return openCall{what: what, say: func(t *testing.T, when string) {
		t.Helper()
		select {
		case more <- struct{}{}:
		case <-testwait.Context(t).Done():
			t.Fatalf("%s %s is gone at its service; want it carried on", what, when)
		}
		line(t, when)
	}, rest: func() error {
		_, err := io.Copy(io.Discard, reader)
		return err
	}}
}

// plainHost is the host of the rows' plain HTTP service, which no grant binds.
const plainHost = "plain.example.net"

// openFour opens the four kinds of call that one session of who keeps open with holder, its grant's
// placeholder: a streamed answer and a WebSocket of a bound host, and a tunnel and a plain forward
// to hosts no grant binds. They end together with the session's grant alone.
func openFour(t *testing.T, r *rig, streams *lineStreams, who, holder string) []openCall {
	t.Helper()
	client := r.client(holder)
	stream := openStream(t, client, streams, who+"'s stream", "https://"+boundHost+streamPrefix+who, "Authorization", "Bearer "+holder)

	socket, _ := dialSocket(t, r, holder)
	webSocket := openCall{what: who + "'s WebSocket", say: func(t *testing.T, when string) {
		t.Helper()
		exchange(t, socket, websocket.TextMessage, who+" "+when)
	}, rest: func() error {
		_, _, err := socket.ReadMessage()
		return err
	}}

	answer, conn, reader := r.connectRaw(net.JoinHostPort(echoHost, "443"), basic(holder))
	if answer.StatusCode != http.StatusOK {
		t.Fatalf("%s's CONNECT to %s = %d; want a tunnel", who, echoHost, answer.StatusCode)
	}
	tunnel := openCall{what: who + "'s tunnel", say: func(t *testing.T, when string) {
		t.Helper()
		if err := conn.SetReadDeadline(readDeadline(t)); err != nil {
			t.Fatal(err)
		}
		said := who + " " + when + "\n"
		if _, err := io.WriteString(conn, said); err != nil {
			t.Fatalf("write on %s's tunnel %s: %v", who, when, err)
		}
		if got, err := reader.ReadString('\n'); err != nil || got != said {
			t.Fatalf("%s's tunnel %s read %q (%v); want its own line back", who, when, got, err)
		}
	}, rest: func() error {
		_, err := io.Copy(io.Discard, reader)
		return err
	}}

	forward := openStream(t, client, streams, who+"'s plain forward", "http://"+plainHost+streamPrefix+"plain-"+who)
	return []openCall{stream, webSocket, tunnel, forward}
}

// newLossRig is the proxy over m, whose client of Dispatch hears of losses from then on, with the
// services of openFour behind it.
func newLossRig(t *testing.T, grants GrantSource, m *slackMachine, options Options) (*rig, *lineStreams, *metrics.Registry) {
	t.Helper()
	m.Projects.(*projectaccess.Client).Keep(m.Store, slog.New(slog.DiscardHandler), nil)
	registry := metrics.New()
	options.Grants = grants
	options.CarriedCalls = NewCarriedCalls(registry)
	options.CarriedGrants = NewCarriedGrants(registry)
	r := newServedRig(t, []string{slackAPIHost, slackFileHost}, proxyrules.Rules{}, options)
	streams, sockets := &lineStreams{}, &socketStand{ended: make(chan error, 4)}
	r.answerWith(func(w http.ResponseWriter, request *http.Request, seen proxyrulestest.Request) bool {
		return streams.serve(w, request) || sockets.Answer(w, request, seen)
	})
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) { streams.serve(w, request) }))
	t.Cleanup(plain.Close)
	r.addresses[plainHost] = []netip.Addr{netip.MustParseAddr("93.184.216.37")}
	r.dialTo[net.JoinHostPort(plainHost, "80")] = plain.Listener.Addr().String()
	return r, streams, registry
}

// TestANotedHoldEndsOpenAirlockCallsWithinTenSeconds applies a hold note while the person's
// carried stream, WebSocket, tunnel and plain forward are open. The same four calls of another
// person stay open. The store still serves the held person's original grant to the proxy's hold
// gate. The control skips saving the held standing, so all four of that person's calls stay open.
func TestANotedHoldEndsOpenAirlockCallsWithinTenSeconds(t *testing.T) {
	const bound = 10 * time.Second
	m := newSlackMachine(t, slackName, nil, nil)
	m.dispatch.SetMemberKind(slackPerson, projectaccess.MemberFull)
	m.dispatch.SetMemberKind(slackInsider, projectaccess.MemberFull)
	access := m.Projects.(*projectaccess.Client)
	access.UseClock(time.Now)
	gate := hold.New(hold.Config{Access: access, Log: slog.New(slog.DiscardHandler), Now: time.Now})
	r, streams, registry := newLossRig(t, m, m, Options{Hold: gate})
	holder, other := m.session(t, slackPerson, slackName), m.session(t, slackInsider, slackName)
	grant, err := m.AirlockConnection(t.Context(), holder)
	if err != nil {
		t.Fatalf("read the grant before the note: %v", err)
	}
	lost := openFour(t, r, streams, "held person", holder)
	kept := openFour(t, r, streams, "other person", other)
	awaitCalls(t, registry, len(lost)+len(kept))
	carries(t, "before the hold note", lost)
	carries(t, "before the hold note", kept)
	if err := access.AwaitKept(testwait.Context(t)); err != nil {
		t.Fatalf("save the answers from before the note: %v", err)
	}
	m.dispatch.SetDown(true)

	told := time.Now()
	m.lose(t, wire.AccessLoss{Person: slackPerson, Held: true})

	type closedCall struct {
		what string
		at   time.Time
	}
	closed := make(chan closedCall, len(lost))
	stillOpen := make(map[string]bool, len(lost))
	for _, call := range lost {
		stillOpen[call.what] = true
		go func() {
			_ = call.rest()
			closed <- closedCall{what: call.what, at: time.Now()}
		}()
	}
	deadline := time.NewTimer(time.Until(told.Add(bound)))
	defer deadline.Stop()
	for range lost {
		select {
		case end := <-closed:
			delete(stillOpen, end.what)
			if elapsed := end.at.Sub(told); elapsed > bound {
				t.Errorf("%s closed %s after the note, want at most %s", end.what, elapsed, bound)
			} else {
				t.Logf("%s closed %s after the note", end.what, elapsed)
			}
		case <-deadline.C:
			t.Fatalf("calls still open %s after the hold note: %v", bound, stillOpen)
		}
	}
	awaitCalls(t, registry, len(kept))
	for _, message := range []string{cutMessage, joinMessage, tunnelCutMessage, plainCutMessage} {
		lines := r.logs.lines(message)
		if len(lines) != 1 {
			t.Errorf("%q was logged %d times, want one cut for the held person", message, len(lines))
			continue
		}
		reason, _ := lines[0].fields["reason"].(string)
		if lines[0].fields["status"] != int64(http.StatusForbidden) || !strings.Contains(reason, "credentials are held") {
			t.Errorf("%q logged status %v and reason %q, want a hold refusal", message, lines[0].fields["status"], reason)
		}
	}
	carries(t, "after the other person's hold note", kept)
	if current, err := m.AirlockConnection(t.Context(), holder); err != nil || current.GrantID != grant.GrantID {
		t.Errorf("read the original grant after the note: grant %q, err %v, want %q", current.GrantID, err, grant.GrantID)
	}
}

// countedMachine is the real machine with a count of the proxy's reads of a grant's values, and of its
// checks of a grant with no value read.
type countedMachine struct {
	*requests.Machine
	values, checks atomic.Int64
}

func (m *countedMachine) AirlockValues(ctx context.Context, grantID string) (map[string]requests.AirlockSecret, string, error) {
	m.values.Add(1)
	return m.Machine.AirlockValues(ctx, grantID)
}

func (m *countedMachine) AirlockCheck(ctx context.Context, grantID string) (string, error) {
	m.checks.Add(1)
	return m.Machine.AirlockCheck(ctx, grantID)
}

// sharedGate holds each read that comes to it until open closes; arrived receives one for each.
type sharedGate struct{ arrived, open chan struct{} }

func newSharedGate() *sharedGate {
	return &sharedGate{arrived: make(chan struct{}, 4), open: make(chan struct{})}
}

func (g *sharedGate) wait(ctx context.Context) error {
	if g == nil {
		return nil
	}
	g.arrived <- struct{}{}
	select {
	case <-g.open:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// await waits until n reads have come to g; what names them.
func (g *sharedGate) await(t *testing.T, what string, n int) {
	t.Helper()
	for range n {
		testwait.Receive(t, what, g.arrived)
	}
}

// gatedMachine is the real machine with a gate, where one is set, behind each read of a grant's values,
// whose answer then comes late, and before each connection read.
type gatedMachine struct {
	*requests.Machine
	values, connections atomic.Pointer[sharedGate]
}

func (m *gatedMachine) AirlockValues(ctx context.Context, grantID string) (map[string]requests.AirlockSecret, string, error) {
	secrets, version, err := m.Machine.AirlockValues(ctx, grantID)
	if late := m.values.Load().wait(ctx); late != nil {
		return nil, "", late
	}
	return secrets, version, err
}

func (m *gatedMachine) AirlockConnection(ctx context.Context, presented string) (requests.AirlockConnection, error) {
	if err := m.connections.Load().wait(ctx); err != nil {
		return requests.AirlockConnection{}, err
	}
	return m.Machine.AirlockConnection(ctx, presented)
}

// standingCall puts a call of connection's grant, whose check began at checked, under the watch until t
// ends. end hears why the watch ends it, and the call stays in its entry all the same, as one does
// whose handler has not returned yet.
func standingCall(t *testing.T, r *rig, holder string, connection requests.AirlockConnection, checked time.Time, end func(*cutCall)) {
	t.Helper()
	info := connInfo{host: echoHost, password: holder, grant: connection, unbound: true}
	admitted := admission{presented: checked, handled: checked, hold: checked}
	call := r.proxy.watchCarried(connection, admitted, info, httptest.NewRequest(http.MethodConnect, "https://"+echoHost, nil), pair{}, "standing", tunnelCutMessage, end)
	t.Cleanup(func() { r.proxy.leaveCarried(call) })
}

// TestOpenCallsAfterALossEndWithinTenSeconds: a person's session keeps a streamed answer, a WebSocket,
// a tunnel and a plain forward open with the placeholder of a secret that belongs to PRIV. Dispatch
// tells the broker, just after a reading of the watch, that the person lost PRIV, or became a limited
// member. All four calls end at the next reading, with the proxy's clock moved no further than that
// one: four seconds, which leaves six of the ten for the reading and the close. The same four calls of
// another person who sees PRIV, who lost nothing, still carry after that reading and after one more.
// The same holds where the loss comes after the values that the calls carry were spent, the watch
// checked each grant with no value read, and a new request of each session renewed them.
//
// It holds too for a request that is checked just before the loss and then waits for its value almost
// as long as a check stands, so that it leaves with no look: the next reading starts one interval
// after that check, not after the request left and not after the grant's last reading, and the call
// ends with that reading even where it answers late. A reading that started during the wait says
// nothing of the call, whether it is under way as the call joins or has refused the grant before.
//
// The controls: service-end-watch-thirteen-seconds, the old interval, whose next reading comes too
// late; service-end-tunnel-unwatched, a tunnel that hears nothing of the watch, which stays open; and
// service-end-next-reading-by-the-join, with which each request that waited has its next reading too
// late.
func TestOpenCallsAfterALossEndWithinTenSeconds(t *testing.T) {
	const who = slackPerson
	for _, row := range []struct {
		name   string
		before projectaccesstest.Row
		loss   wire.AccessLoss
		answer func(dispatch *projectaccesstest.Server)
		// renewed is whether the values of the calls are spent and renewed before the loss.
		renewed bool
	}{
		{"a lost project", privateRow(nil, who, slackInsider), wire.AccessLoss{Person: who, Project: privKey}, func(dispatch *projectaccesstest.Server) {
			dispatch.SetRow(privKey, privateRow(nil, slackInsider))
		}, false},
		{"a lost project, once the values were renewed", privateRow(nil, who, slackInsider), wire.AccessLoss{Person: who, Project: privKey}, func(dispatch *projectaccesstest.Server) {
			dispatch.SetRow(privKey, privateRow(nil, slackInsider))
		}, true},
		{"a person who became a limited member, in a public project", projectaccesstest.Row{Visibility: "public", Owner: slackOwner}, wire.AccessLoss{Person: who, Limited: true}, func(dispatch *projectaccesstest.Server) {
			dispatch.SetMemberKind(who, projectaccess.MemberRestricted)
		}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			m := newSlackMachine(t, slackName, nil, map[string]projectaccesstest.Row{privKey: row.before})
			counted := &countedMachine{Machine: m.Machine}
			r, streams, registry := newLossRig(t, counted, m, Options{Clock: m.clock})
			loser, insider := m.session(t, who, privToken, privKey), m.session(t, slackInsider, privToken, privKey)
			lost, kept := openFour(t, r, streams, "loser", loser), openFour(t, r, streams, "insider", insider)
			awaitCalls(t, registry, len(lost)+len(kept))
			r.watchTick(t)
			if row.renewed {
				awaitWatchesArmed(t, r, m.clock.Now().Add(watchInterval))
				m.clock.Advance(mintAgainBefore)
				awaitWatchesArmed(t, r, m.clock.Now().Add(watchInterval))
				read, checked := counted.values.Load(), counted.checks.Load()
				if checked != 2 {
					t.Fatalf("the watch checked the two grants %d times with no value read once their values were spent; want once each", checked)
				}
				for _, holder := range []string{loser, insider} {
					if answer, body := r.get(r.client(holder), "https://"+boundHost+"/v1/next", "Authorization", "Bearer "+holder); answer.StatusCode != http.StatusOK {
						t.Fatalf("the request that renews the values answered %d %q; want 200", answer.StatusCode, body)
					}
				}
				if renewed := counted.values.Load() - read; renewed != 2 {
					t.Fatalf("the two new requests read the values %d times; want once for each grant", renewed)
				}
				r.watchTick(t)
			}
			next := m.clock.Now().Add(watchInterval)
			awaitWatchesArmed(t, r, next)
			carries(t, "before the loss", append(lost, kept...))

			m.clock.Advance(revokedAfterRead)
			told := m.clock.Now()
			row.answer(m.dispatch)
			m.lose(t, row.loss)
			m.clock.Set(next)
			allEnd(t, "at the watch's reading after the loss", lost)
			if took := m.clock.Now().Sub(told); took > carriedCloseBound-carriedReadBudget {
				t.Fatalf("the calls ended %s after the loss on the proxy's clock, at the watch's next reading; want %s at most, so that %s of the %s are left for that reading and the close",
					took, carriedCloseBound-carriedReadBudget, carriedReadBudget, carriedCloseBound)
			}
			awaitCalls(t, registry, len(kept))
			for _, message := range []string{cutMessage, joinMessage, tunnelCutMessage, plainCutMessage} {
				lines := r.logs.lines(message)
				if len(lines) != 1 || lines[0].fields["status"] != int64(http.StatusProxyAuthRequired) {
					t.Errorf("the proxy logged %v under %q; want one end, 407", lines, message)
					continue
				}
				bound := message == cutMessage || message == joinMessage
				if path, named := lines[0].fields["path"]; named != bound {
					t.Errorf("the line %q names the path %v: %t; want a path only for a host that the grant binds", message, path, named)
				}
			}
			awaitWatchesArmed(t, r, next.Add(watchInterval))
			carries(t, "after the other person's loss", kept)
			r.watchTick(t)
			awaitWatchesArmed(t, r, next.Add(2*watchInterval))
			carries(t, "one reading later", kept)
		})
	}

	for _, row := range []struct {
		name string
		// beside is whether another call of each grant is open, so that a reading starts between the
		// request's check and its join, and refused whether that reading has ended by then.
		beside, refused bool
	}{
		{"a request that waited, alone on its grant", false, false},
		{"a request that waited, and joins while a reading is under way", true, false},
		{"a request that waited, and joins after a reading has refused its grant", true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			const (
				justLess = 100 * time.Millisecond
				// older is how long before the request's check the other call joined: the reading of its
				// grid that falls in the wait starts that much less than one interval after the check.
				older = 500 * time.Millisecond
			)
			m := newSlackMachine(t, slackName, nil, map[string]projectaccesstest.Row{privKey: privateRow(nil, who, slackInsider)})
			grants := &gatedMachine{Machine: m.Machine}
			r, streams, registry := newLossRig(t, grants, m, Options{Clock: m.clock})
			holders := []string{m.session(t, who, privToken, privKey), m.session(t, slackInsider, privToken, privKey)}
			ended, standing := make(chan *cutCall, 1), 0
			if row.beside {
				for _, holder := range holders {
					connection, err := m.AirlockConnection(t.Context(), holder)
					if err != nil {
						t.Fatal(err)
					}
					standingCall(t, r, holder, connection, m.clock.Now(), func(why *cutCall) { ended <- why })
					standing++
				}
				m.clock.Advance(older)
			}

			checked, minted := m.clock.Now(), newSharedGate()
			next := checked.Add(watchInterval)
			grants.values.Store(minted)
			type begun struct {
				answer *http.Response
				err    error
			}
			var waiting []chan begun
			for i, holder := range holders {
				request, err := newRequest(testwait.Context(t), http.MethodGet, fmt.Sprintf("https://%s%swaited-%d", boundHost, streamPrefix, i), "", "Authorization", "Bearer "+holder)
				if err != nil {
					t.Fatal(err)
				}
				answers, client := make(chan begun, 1), r.client(holder)
				waiting = append(waiting, answers)
				go func() {
					answer, err := client.Do(request)
					answers <- begun{answer, err}
				}()
			}
			minted.await(t, "each request to wait for its value", len(holders))
			m.clock.Advance(revokedAfterRead)
			told := m.clock.Now()
			m.dispatch.SetRow(privKey, privateRow(nil, slackInsider))
			m.lose(t, wire.AccessLoss{Person: who, Project: privKey})

			refusal := func() {
				t.Helper()
				if why := testwait.Receive(t, "the reading to refuse the grant", ended); why.status != http.StatusProxyAuthRequired {
					t.Fatalf("the reading during the wait ended the other call with %+v; want 407", why)
				}
			}
			underWay := newSharedGate()
			if row.beside {
				grants.connections.Store(underWay)
				m.clock.Set(next.Add(-older))
				underWay.await(t, "the reading of each grant during the wait", len(holders))
				if row.refused {
					close(underWay.open)
					refusal()
				}
			}
			m.clock.Set(checked.Add(lastLookAfter - justLess))
			close(minted.open)
			var calls []openCall
			for i, answers := range waiting {
				what := fmt.Sprintf("the stream of %s", []string{"the loser", "the insider"}[i])
				got := testwait.Receive(t, what+" to begin", answers)
				if got.err != nil {
					t.Fatalf("%s: %v", what, got.err)
				}
				calls = append(calls, streamOf(t, streams, what, got.answer))
			}
			for grant, due := range nextReadings(r.proxy) {
				if due.After(next) {
					t.Errorf("the next reading of %s is due %s after the check of the request that left; want %s at most", grant, due.Sub(checked), watchInterval)
				}
			}
			if t.Failed() {
				return
			}
			late := newSharedGate()
			grants.connections.Store(late)
			if row.beside && !row.refused {
				close(underWay.open)
				refusal()
			}
			m.clock.Set(next)
			late.await(t, "the next reading of each grant", len(holders))
			m.clock.Advance(watchReadBound - justLess)
			close(late.open)
			allEnd(t, "with the reading that follows its check", calls[:1])
			if took := m.clock.Now().Sub(told) + closeBound; took > carriedCloseBound-reachesTheBroker {
				t.Fatalf("the call ends %s after the broker heard of the loss; want %s at most", took, carriedCloseBound-reachesTheBroker)
			}
			awaitCalls(t, registry, 1+standing)
			awaitWatchesArmed(t, r, next.Add(watchInterval))
			carries(t, "after the other person's loss", calls[1:])
		})
	}
}

// nextReadings is when the next reading of each watched grant is due.
func nextReadings(s *Server) map[string]time.Time {
	s.carried.mu.Lock()
	defer s.carried.mu.Unlock()
	due := map[string]time.Time{}
	for grant, g := range s.carried.watches {
		due[grant] = g.due
	}
	return due
}

// heldMachine is the real machine with the proxy's reads of values held, once hold is set, until
// release closes: arrived receives the grant of each.
type heldMachine struct {
	*requests.Machine
	hold    atomic.Bool
	arrived chan string
	release chan struct{}
}

func (m *heldMachine) AirlockValues(ctx context.Context, grantID string) (map[string]requests.AirlockSecret, string, error) {
	if m.hold.Load() {
		m.arrived <- grantID
		<-m.release
	}
	return m.Machine.AirlockValues(ctx, grantID)
}

// TestSlackPostsFollowALossWithinTenSeconds: which Slack channels a session's token may post to
// follows a loss that Dispatch tells the broker of, though the proxy still holds the token's value and
// no clock moves by minutes: a new post at once, a post that waits for its body or for its values at
// the last look before it leaves, and a limited post that waits for its connection to Slack, or an
// answer that still streams, at the watch's next reading. A session beside it, which lost nothing,
// goes on posting. No message is posted twice: a call that may have left is ended in words that do not
// ask for it again.
//
// The controls: service-end-channels-beside-the-value, the limit kept as long as the values are, which
// every row fails; service-end-no-last-look, a request that leaves without the last look, which the rows
// of a waiting post fail; and service-end-limit-gained-says-again, which ends the stream in the words of
// a request that has not left.
func TestSlackPostsFollowALossWithinTenSeconds(t *testing.T) {
	onPRIV := func() map[string]projectaccesstest.Row {
		return map[string]projectaccesstest.Row{privKey: privateRow([]string{channelA}, slackPerson, slackInsider)}
	}
	public := projectaccesstest.Row{Visibility: "public", Owner: slackOwner, SlackChannels: []string{channelA}}
	toA, toUnlisted := jsonPost(postTo(channelA)), jsonPost(postTo(unlisted))
	losesPRIV := func(t *testing.T, m *slackMachine) {
		t.Helper()
		m.dispatch.SetRow(privKey, privateRow([]string{channelA}, slackInsider))
		m.lose(t, wire.AccessLoss{Person: slackPerson, Project: privKey})
	}
	turnsPrivate := func(t *testing.T, m *slackMachine) {
		t.Helper()
		m.dispatch.SetRow(privKey, privateRow([]string{channelA}, slackPerson, slackInsider))
		m.lose(t, wire.AccessLoss{Project: privKey})
	}
	post := func(t *testing.T, r *rig, holder string, p slackPost) slackAnswer {
		t.Helper()
		return sendSlack(t, r, r.client(holder), holder, p)
	}
	posting := func(t *testing.T, r *rig, holder string, p slackPost) <-chan called {
		t.Helper()
		return r.callInBackground(r.client(holder), p.method, "https://"+slackAPIHost+p.path, p.body,
			"Authorization", "Bearer "+holder, "Content-Type", slackJSON)
	}
	answered := func(t *testing.T, what string, done <-chan called, status int, code, words string) {
		t.Helper()
		got := testwait.Receive(t, what+" to be answered", done)
		if got.err != nil || got.answer.StatusCode != status || got.answer.Header.Get(codeHeader) != code || !strings.Contains(got.body, words) {
			t.Fatalf("%s was answered %+v %q (%v); want %d %s naming %q", what, got.answer, got.body, got.err, status, code, words)
		}
	}

	t.Run("the session's person loses the project", func(t *testing.T) {
		m := newSlackMachine(t, slackName, nil, onPRIV())
		r, _, _ := newLossRig(t, m, m, Options{Clock: m.clock})
		lost, kept := m.session(t, slackPerson, slackName, privKey), m.session(t, slackInsider, slackName, privKey)
		for _, holder := range []string{lost, kept} {
			post(t, r, holder, toA).served(t, "a post to "+channelA+" before the loss", toA, slackValue)
		}
		losesPRIV(t, m)
		post(t, r, lost, toUnlisted).refused(t, "a post to "+unlisted+", which no owner listed, after the person lost PRIV", toUnlisted)
		post(t, r, lost, toA).refused(t, "a post to "+channelA+" after the person lost PRIV", toA)
		post(t, r, kept, toA).served(t, "a post to "+channelA+" by a person who lost nothing", toA, slackValue)
	})

	t.Run("the project turns private", func(t *testing.T) {
		m := newSlackMachine(t, slackName, nil, map[string]projectaccesstest.Row{privKey: public, teamKey: public})
		r, _, _ := newLossRig(t, m, m, Options{Clock: m.clock})
		turned, kept := m.session(t, slackPerson, slackName, privKey), m.session(t, slackInsider, slackName, teamKey)
		for _, holder := range []string{turned, kept} {
			post(t, r, holder, toUnlisted).served(t, "a post to "+unlisted+" while both projects are public", toUnlisted, slackValue)
		}
		turnsPrivate(t, m)
		post(t, r, turned, toUnlisted).refused(t, "a post to "+unlisted+" after PRIV turned private", toUnlisted)
		post(t, r, turned, toA).served(t, "a post to "+channelA+", which PRIV's owner named", toA, slackValue)
		post(t, r, kept, toUnlisted).served(t, "a post to "+unlisted+" by a session of a project that is still public", toUnlisted, slackValue)
	})

	t.Run("a post whose body is held when the loss comes", func(t *testing.T) {
		m := newSlackMachine(t, slackName, nil, onPRIV())
		r, _, registry := newLossRig(t, m, m, Options{Clock: m.clock})
		held := func(holder string) (func(), <-chan heldBodyAnswer) {
			request := heldRequest(t, http.MethodPost, "https://"+slackAPIHost+slackPostPath, "Authorization", "Bearer "+holder, "Content-Type", slackJSON)
			half := len(toA.body) / 2
			return sendHeldOpen(t, r.client(holder), request, toA.body[:half], toA.body[half:])
		}
		finishLost, lost := held(m.session(t, slackPerson, slackName, privKey))
		finishKept, kept := held(m.session(t, slackInsider, slackName, privKey))
		awaitCalls(t, registry, 2)
		losesPRIV(t, m)
		r.watchTick(t)
		awaitWatchesArmed(t, r, m.clock.Now().Add(watchInterval))
		finishLost()
		finishKept()
		if got := testwait.Receive(t, "the post of the person who lost PRIV to be answered", lost); got.status != http.StatusForbidden || got.code != codeChannelNotAllowed {
			t.Fatalf("the post of the person who lost PRIV was answered %d %s %q (%v); want 403 %s", got.status, got.code, got.body, got.err, codeChannelNotAllowed)
		}
		if got := testwait.Receive(t, "the other post to be answered", kept); got.status != http.StatusOK {
			t.Fatalf("the post of the person who lost nothing was answered %d %s %q (%v); want the service's 200", got.status, got.code, got.body, got.err)
		}
		if seen := r.requests(); len(seen) != 1 {
			t.Fatalf("Slack got %d posts; want the one of the person who lost nothing", len(seen))
		}
	})

	t.Run("a limited post that waits for its connection to Slack when the loss comes", func(t *testing.T) {
		m := newSlackMachine(t, slackName, nil, onPRIV())
		r, _, registry := newLossRig(t, m, m, Options{Clock: m.clock})
		dialing, open := make(chan struct{}, 4), make(chan struct{})
		r.holdDial = func(ctx context.Context) context.Context {
			dialing <- struct{}{}
			select {
			case <-open:
			case <-ctx.Done():
			}
			return ctx
		}
		lost := posting(t, r, m.session(t, slackPerson, slackName, privKey), toA)
		kept := posting(t, r, m.session(t, slackInsider, slackName, privKey), toA)
		for range 2 {
			testwait.Receive(t, "each post to wait for its connection to Slack", dialing)
		}
		awaitCalls(t, registry, 2)
		losesPRIV(t, m)
		r.watchTick(t)
		answered(t, "the post of the person who lost PRIV", lost, http.StatusForbidden, codeChannelNotAllowed, channelNotAllowed)
		close(open)
		answered(t, "the post of the person who lost nothing", kept, http.StatusOK, "", "")
		if seen := r.requests(); len(seen) != 1 {
			t.Fatalf("Slack got %d posts; want the one of the person who lost nothing", len(seen))
		}
	})

	t.Run("a request that waits for its values while the project turns private", func(t *testing.T) {
		m := newSlackMachine(t, slackName, nil, map[string]projectaccesstest.Row{privKey: public, teamKey: public})
		grants := &heldMachine{Machine: m.Machine, arrived: make(chan string, 2), release: make(chan struct{})}
		r, _, _ := newLossRig(t, grants, m, Options{Clock: m.clock})
		turnedHolder := m.session(t, slackPerson, slackName, privKey)
		grants.hold.Store(true)
		turned := posting(t, r, turnedHolder, toUnlisted)
		kept := posting(t, r, m.session(t, slackInsider, slackName, teamKey), toUnlisted)
		for range 2 {
			testwait.Receive(t, "each post to wait for its values", grants.arrived)
		}
		turnsPrivate(t, m)
		m.clock.Advance(lastLookAfter + time.Second)
		close(grants.release)
		answered(t, "the post whose project turned private", turned, http.StatusServiceUnavailable, codeGrantUnreadable, credentialChanged)
		answered(t, "the post whose project is still public", kept, http.StatusOK, "", "")
		if seen := r.requests(); len(seen) != 1 {
			t.Fatalf("Slack got %d posts; want the one whose project is still public", len(seen))
		}
		post(t, r, turnedHolder, toUnlisted).refused(t, "that post made again", toUnlisted)
	})

	t.Run("a stream that began without a limit, when its name gets one", func(t *testing.T) {
		m := newSlackMachine(t, slackName, nil, map[string]projectaccesstest.Row{privKey: public, teamKey: public})
		r, streams, registry := newLossRig(t, m, m, Options{Clock: m.clock})
		open := func(who, person, project string) openCall {
			holder := m.session(t, person, slackName, project)
			return openStream(t, r.client(holder), streams, who, "https://"+boundHost+streamPrefix+project, "Authorization", "Bearer "+holder)
		}
		turned, kept := open("the stream of a project that turns private", slackPerson, privKey), open("the stream of a public project", slackInsider, teamKey)
		awaitCalls(t, registry, 2)
		turnsPrivate(t, m)
		r.watchTick(t)
		allEnd(t, "at the watch's reading after PRIV turned private", []openCall{turned})
		awaitCalls(t, registry, 1)
		cuts := r.logs.cuts()
		if len(cuts) != 1 || cuts[0].fields["reason"] != limitGained || cuts[0].fields["status"] != int64(http.StatusForbidden) {
			t.Fatalf("the watch logged the ends %v; want one, 403 naming the limit", cuts)
		}
		awaitWatchesArmed(t, r, m.clock.Now().Add(watchInterval))
		carries(t, "after the other project turned private", []openCall{kept})
	})

	for _, words := range []string{limitGained, contactLost} {
		if strings.Contains(strings.ToLower(words), "again") {
			t.Errorf("a call that may have left is ended with %q, which asks for it again", words)
		}
	}
}

// privToken is the name of a secret that belongs to PRIV (newSlackMachine).
const privToken = "PRIV_TOKEN"

// privValue is its value.
const privValue = "the-real-value-of-priv"

// unreadCall fails t unless got is the answer of a call whose grants nobody could read.
func unreadCall(t *testing.T, what string, got called) {
	t.Helper()
	if got.err != nil || got.answer.StatusCode != http.StatusServiceUnavailable || got.answer.Header.Get(codeHeader) != codeGrantUnreadable || !strings.Contains(got.body, contactLost) {
		t.Fatalf("%s ended with %+v %q (%v); want 503 %s, %q", what, got.answer, got.body, got.err, codeGrantUnreadable, contactLost)
	}
}

// TestAnOpenCallWithoutContactEndsAfterTenMinutes: a call goes on while its grant cannot be read, and
// ends lostContact after the start of the last reading that answered: where the reads fail, and where
// the first of them is stuck and holds up nothing. A call whose grant is read, and one whose grant is
// paused, which is an answer too, go on beside them; so does a call whose grant answers again after
// nine minutes, until its own ten are over.
//
// The controls: service-end-lost-contact-without-end, which ends none of them;
// service-end-lost-contact-from-the-join, which ends also the ones whose grants are read; and
// service-end-pause-is-no-contact, which ends the one whose grant is paused.
func TestAnOpenCallWithoutContactEndsAfterTenMinutes(t *testing.T) {
	const (
		stuckGrant  = "grant-stuck-00003"
		pausedGrant = "grant-paused-00004"
		againGrant  = "grant-again-00005"
	)
	holders := map[string]string{}
	watched, options, registry := carriedOptions()
	options.Watch = time.Minute
	watched.setRules(testRules())
	r := newServedRig(t, nil, testRules(), options)
	r.grants = watched.fakeGrants
	holdCalls(r)
	for i, grant := range []string{sharedGrantID, stuckGrant, pausedGrant, againGrant} {
		holders[grant] = strings.Replace(sharedPlaceholder, "shared", fmt.Sprintf("call%02d", i), 1)
		r.addGrant(holders[grant], grant, "enrollment-"+grant, workerName, sharedValue)
	}
	holders[testGrantID] = workerPlaceholder
	calls := map[string][]*heldCall{}
	for grant, holder := range holders {
		calls[grant] = []*heldCall{startHeld(r, r.client(holder), heldPath(len(calls)), "Authorization", "Bearer "+holder)}
	}
	awaitCalls(t, registry, len(holders))
	testwait.Until(t, "the service to hold every call", func() (int, bool) {
		sent := len(r.requests())
		return sent, sent == len(holders)
	})

	fake := r.fake(t)
	opened := fake.Now()
	read := func(minute int) {
		t.Helper()
		due := opened.Add(time.Duration(minute) * time.Minute)
		fake.AwaitArmedCountAt(t, "every watch to be armed for its next reading", due, len(watchedGrantIDs(r.proxy)))
		fake.Set(due)
		testwait.Until(t, "the readings to end", func() (struct{}, bool) {
			armed := armedAt(fake, due.Add(time.Minute))
			return struct{}{}, armed == len(watchedGrantIDs(r.proxy)) && readingsEnded(r.proxy, fake, due)
		})
	}
	stuck := watched.shut(t, "connection "+holders[stuckGrant])
	watched.pauseGrant(holders[pausedGrant], &requests.RequesterGroupUnread{Name: workerName, Groups: "readers@example.com"})
	for _, grant := range []string{testGrantID, againGrant} {
		watched.refuseConnection(holders[grant], databaseDown)
	}
	fake.AwaitArmedCountAt(t, "every watch to be armed for its first reading", opened.Add(time.Minute), len(holders))
	fake.Set(opened.Add(time.Minute))
	testwait.Receive(t, "the stuck read to begin", stuck.arrived)
	watched.refuseConnection(holders[stuckGrant], databaseDown)
	fake.Advance(watchReadBound)
	for minute := 2; minute <= 8; minute++ {
		read(minute)
	}
	watched.liveAgain(holders[againGrant])
	read(9)
	watched.refuseConnection(holders[againGrant], databaseDown)
	fake.Set(opened.Add(lostContact - time.Millisecond))
	for grant := range calls {
		stillOpen(t, "just before its ten minutes are over, "+grant, calls[grant])
	}

	fake.Set(opened.Add(lostContact))
	for _, grant := range []string{testGrantID, stuckGrant} {
		unreadCall(t, "the call of "+grant, testwait.Receive(t, "the call of "+grant+" to end", calls[grant][0].done))
	}
	awaitCalls(t, registry, len(holders)-2)
	for minute := 10; minute <= 18; minute++ {
		read(minute)
	}
	stillOpen(t, "nine minutes after its last good reading, "+againGrant, calls[againGrant])
	fake.Set(opened.Add(9*time.Minute + lostContact))
	unreadCall(t, "the call of "+againGrant, testwait.Receive(t, "the call of "+againGrant+" to end", calls[againGrant][0].done))
	for _, grant := range []string{sharedGrantID, pausedGrant} {
		stillOpen(t, "after nineteen minutes, "+grant, calls[grant])
	}
}

// reachesTheBroker is what the ten seconds leave a loss of access to come from Dispatch to the broker.
const reachesTheBroker = 2 * time.Second

// TestTheTimesOfAnOpenCallAddUp: each group of times that one end runs through has room in the ten
// seconds, or the ten minutes, that its caller has, with reachesTheBroker of the ten left for the loss
// to reach the broker. What a request waits after its check adds nothing to an open call's time while a
// check that stands for its leaving is no older than one interval.
func TestTheTimesOfAnOpenCallAddUp(t *testing.T) {
	for _, group := range []struct {
		what         string
		took, within time.Duration
	}{
		{"an open call, by the watch", reachesTheBroker + watchInterval + watchReadBound + closeBound, 10 * time.Second},
		{"a reading, before the next one starts", watchReadBound, watchInterval},
		{"a request that leaves with no last look, before the first reading that counts for it", lastLookAfter, watchInterval},
		{"a release on a check before the loss", reachesTheBroker + requests.CheckLife, 10 * time.Second},
		{"a call whose grant nobody can read", lostContact + closeBound, 10 * time.Minute},
	} {
		if group.took > group.within {
			t.Errorf("%s takes %s; want %s at most", group.what, group.took, group.within)
		}
	}
}

// openConnections is how many hijacked connections the proxy holds: its tunnels and the connections it
// has decrypted.
func openConnections(s *Server) int {
	s.openMu.Lock()
	defer s.openMu.Unlock()
	return len(s.open)
}

// TestASharedConnectionOutlivesTheGrantItDoesNotBelongTo: one HTTP/2 connection carries calls of the
// grant its password proves and of another grant of the session. The end of the other grant ends that
// grant's calls alone: the connection is still open once a cut connection would have been closed, and
// carries a further call. The end of the password's grant ends every call on it, the other grant's
// too, and the connection is closed closeBound later, whatever its command does.
//
// The controls: service-end-cut-closes-the-shared-connection, which closes it with the other grant's
// call; service-end-cut-leaves-the-connection, which leaves it open at the end.
func TestASharedConnectionOutlivesTheGrantItDoesNotBelongTo(t *testing.T) {
	r, watched, registry := newCarriedRig(t, enrollmentRules())
	r.protocol = protocolH2
	r.addGrant(peerPlaceholder, peerGrantID, testEnrollID, peerName, peerValue)
	holdCalls(r)
	fake, client := r.fake(t), r.client(workerPlaceholder)
	served(t, r, client, workerPlaceholder, "/v1/opens-the-connection")
	own := startHeld(r, client, heldPath(0), "Authorization", "Bearer "+workerPlaceholder)
	defer own.cancel()
	handled := startHeld(r, client, heldPath(1), "X-Second", "Token "+peerPlaceholder)
	awaitCalls(t, registry, 2)
	if n := openConnections(r.proxy); n != 1 {
		t.Fatalf("the two calls run on %d connections; want one", n)
	}

	watched.endGrant(peerPlaceholder, peerGrantID)
	r.watchTick(t)
	endedWith(t, "the other grant's call once that grant ended", []*heldCall{handled}, http.StatusProxyAuthRequired, codeGrantNotLive, "")
	awaitCalls(t, registry, 1)
	fake.AwaitArmedAt(t, "the look at the connection of the ended call", fake.Now().Add(closeBound))
	fake.Advance(closeBound)
	stillOpen(t, "once the other grant's call was closed", []*heldCall{own})
	if answer, body, reused := onConnection(t, client, "/v1/goes-on", workerPlaceholder); answer.StatusCode != http.StatusOK || !reused {
		t.Fatalf("a further call of the connection's own grant = %d %q, on the same connection %v; want 200 on it", answer.StatusCode, body, reused)
	}

	watched.liveAgain(peerPlaceholder)
	handled = startHeld(r, client, heldPath(2), "X-Second", "Token "+peerPlaceholder)
	awaitCalls(t, registry, 2)
	watched.endGrant(workerPlaceholder, testGrantID)
	fake.AwaitArmedAt(t, "the watch of the connection's own grant", fake.Now().Add(watchInterval-closeBound))
	fake.Advance(watchInterval - closeBound)
	endedWith(t, "both calls once the connection's own grant ended", []*heldCall{own, handled}, http.StatusProxyAuthRequired, codeGrantNotLive, "")
	awaitCalls(t, registry, 0)
	fake.AwaitArmedAt(t, "the look at the connection of the ended calls", fake.Now().Add(closeBound))
	fake.Advance(closeBound)
	testwait.Until(t, "the connection to be closed", func() (int, bool) {
		n := openConnections(r.proxy)
		return n, n == 0
	})
}

// TestACommandThatReadsNothingHoldsNoCutConnectionOpen: the closing message of a joined connection
// waits for a command that reads nothing, and the connection is closed under it closeBound after the
// cut. Another command's WebSocket, of a grant that goes on, is carried through it all.
//
// The control: service-end-cut-leaves-the-connection.
func TestACommandThatReadsNothingHoldsNoCutConnectionOpen(t *testing.T) {
	wrap, accepted := firstHeld()
	watched, options, registry := carriedOptions()
	watched.setRules(testRules())
	r := newServedRig(t, nil, testRules(), options, wrap)
	r.grants = watched.fakeGrants
	r.addGrant(sharedPlaceholder, sharedGrantID, sharedEnrollment, workerName, sharedValue)
	stand := &socketStand{ended: make(chan error, 2)}
	r.answerWith(stand.Answer)
	slow, _ := dialSocket(t, r, workerPlaceholder)
	socket := testwait.Receive(t, "the proxy's side of the slow command's connection", accepted)
	exchange(t, slow, websocket.TextMessage, "a message of the slow command")
	other, _ := dialSocket(t, r, sharedPlaceholder)
	exchange(t, other, websocket.TextMessage, "a message of the other command")
	awaitCalls(t, registry, 2)

	socket.holdWrite()
	watched.endGrant(workerPlaceholder, testGrantID)
	fake := r.fake(t)
	r.watchTick(t)
	fake.AwaitArmedAt(t, "the close of the cut connection", fake.Now().Add(closeBound))
	exchange(t, other, websocket.TextMessage, "a message while the slow command reads nothing")
	fake.Advance(closeBound)
	socket.waitClosing(t)
	awaitCalls(t, registry, 1)
	exchange(t, other, websocket.TextMessage, "a message after the slow connection was closed")
}

// TestACutCallThatIsReturningHoldsNoConnectionOpen: closeBound can run out while a cut call is between
// leaving the watch and returning. Its connection is closed then too, since nothing looks again.
func TestACutCallThatIsReturningHoldsNoConnectionOpen(t *testing.T) {
	r, watched, _ := newCarriedRig(t, testRules())
	s, grant, now := r.proxy, watchedConnection(t, watched, workerPlaceholder), r.fake(t).Now()
	near, far := net.Pipe()
	t.Cleanup(func() { near.Close() })
	if err := far.SetReadDeadline(readDeadline(t)); err != nil {
		t.Fatal(err)
	}
	conn := &cutConn{Conn: near}
	conn.requests.Add(1)
	info := connInfo{password: workerPlaceholder, grant: grant, cut: conn}
	request := httptest.NewRequest(http.MethodGet, "https://"+boundHost+"/", nil)
	call := s.watchCarried(grant, admission{now, now, now}, info, request, pair{name: workerName, slot: requests.SlotValue}, "", joinMessage, func(*cutCall) {})
	watched.endGrant(workerPlaceholder, testGrantID)
	r.watchTick(t)
	testwait.Until(t, "the call to be cut", func() (*cutCall, bool) {
		why := whyEnded(s, call)
		return why, why != nil
	})

	s.leaveCarried(call)
	r.fake(t).Advance(closeBound)
	if _, err := far.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("the cut call's connection was read with %v once closeBound had run out; want it closed", err)
	}
	s.returned(conn, call)
	if n := conn.requests.Load(); n != 0 || conn.ended != 0 {
		t.Fatalf("the connection counts %d requests and %d cut ones after its one call returned; want none", n, conn.ended)
	}
}

// TestATunnelAndAForwardThatAreNotAnsweredYetAreRefusedOnceTheirGrantEnds: a tunnel joins the watch
// before its dial, and a plain forward before it leaves, so the end of their grant reaches them while
// the service has not answered: each is answered 407 GRANT_NOT_LIVE, as a new one is. The tunnel's dial
// is given up. net/http completes the dial of a forward that no longer needs it, and nothing is sent on
// it. The same two of a grant that goes on are carried once their services answer.
func TestATunnelAndAForwardThatAreNotAnsweredYetAreRefusedOnceTheirGrantEnds(t *testing.T) {
	r, watched, registry := newCarriedRig(t, testRules())
	r.addGrant(sharedPlaceholder, sharedGrantID, sharedEnrollment, workerName, sharedValue)
	var forwarded atomic.Int32
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		forwarded.Add(1)
		_, _ = io.WriteString(w, "the plain service answered")
	}))
	t.Cleanup(plain.Close)
	r.addresses[plainHost] = []netip.Addr{netip.MustParseAddr("93.184.216.37")}
	r.dialTo[net.JoinHostPort(plainHost, "80")] = plain.Listener.Addr().String()
	dialing, givenUp, open := make(chan struct{}, 4), make(chan struct{}, 4), make(chan struct{})
	r.holdDial = func(ctx context.Context) context.Context {
		dialing <- struct{}{}
		select {
		case <-open:
		case <-ctx.Done():
			givenUp <- struct{}{}
		}
		return ctx
	}
	type outcome struct {
		answer *http.Response
		err    error
	}
	start := func(holder, request string) <-chan outcome {
		done := make(chan outcome, 1)
		go func() {
			conn, err := net.Dial("tcp", r.addr)
			if err != nil {
				done <- outcome{err: err}
				return
			}
			t.Cleanup(func() { conn.Close() })
			if _, err := io.WriteString(conn, request+basic(holder)+"\r\n"); err != nil {
				done <- outcome{err: err}
				return
			}
			answer, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: strings.Fields(request)[0]})
			done <- outcome{answer, err}
		}()
		return done
	}
	target := net.JoinHostPort(echoHost, "443")
	asks := map[string]string{
		"tunnel":        "CONNECT " + target + " HTTP/1.1\r\nHost: " + target + "\r\n",
		"plain forward": "GET http://" + plainHost + "/ HTTP/1.1\r\nHost: " + plainHost + "\r\n",
	}
	ended, kept := map[string]<-chan outcome{}, map[string]<-chan outcome{}
	for what, request := range asks {
		ended[what], kept[what] = start(workerPlaceholder, request), start(sharedPlaceholder, request)
	}
	for range 2 * len(asks) {
		testwait.Receive(t, "each dial to begin", dialing)
	}
	awaitCalls(t, registry, 2*len(asks))
	wantGrants(t, r, registry, testGrantID, sharedGrantID)

	watched.endGrant(workerPlaceholder, testGrantID)
	r.watchTick(t)
	for what, done := range ended {
		got := testwait.Receive(t, "the "+what+" of the ended grant to be answered", done)
		if got.err != nil || got.answer.StatusCode != http.StatusProxyAuthRequired || got.answer.Header.Get(codeHeader) != codeGrantNotLive || got.answer.Header.Get("Proxy-Authenticate") == "" {
			t.Fatalf("the %s of the ended grant was answered %+v (%v); want 407 %s, asking for a credential", what, got.answer, got.err, codeGrantNotLive)
		}
	}
	testwait.Receive(t, "the dial of the tunnel to be given up", givenUp)
	awaitCalls(t, registry, len(asks))
	wantGrants(t, r, registry, sharedGrantID)
	close(open)
	for what, done := range kept {
		if got := testwait.Receive(t, "the "+what+" of the grant that goes on to be answered", done); got.err != nil || got.answer.StatusCode != http.StatusOK {
			t.Fatalf("the %s of the grant that goes on was answered %+v (%v); want 200", what, got.answer, got.err)
		}
	}
	if n := forwarded.Load(); n != 1 {
		t.Fatalf("the plain service got %d requests; want the one of the grant that goes on", n)
	}
}

// TestARequestIsCheckedAgainBeforeItLeaves: a request that has waited for its body is held to its grant
// once more directly before it leaves where it waited more than lastLookAfter, and to its person's hold
// where it waited more than requests.CheckLife, a Slack post and a token request that the proxy answers
// itself alike: refused as a new request where the grant has ended, the person is held, or the grant
// cannot be read, and sent where nothing changed. A request that waited less asks nothing again. The
// watch reads nothing in these rows.
//
// The controls: service-end-no-last-look, with which each refused row's request leaves;
// service-end-last-look-after-five-seconds, with which those leave whose grant has changed; and
// service-end-last-look-asks-the-kept-hold, with which the held person's does.
func TestARequestIsCheckedAgainBeforeItLeaves(t *testing.T) {
	type waiting struct {
		r                 *rig
		fake              *clocktest.Fake
		dispatch          *projectaccesstest.Server
		password, grantID string
		finish            func()
		done              <-chan heldBodyAnswer
	}
	open := func(t *testing.T, azure bool) waiting {
		t.Helper()
		fake := fakeClock()
		dispatch := projectaccesstest.NewServer(t, nil, map[string]string{holdPerson: projectaccess.MemberFull})
		// A held person is refused as held only once that answer is kept.
		gate := servedGate(t, fake, dispatch, http.DefaultTransport, func(client *projectaccess.Client) {
			client.Keep(&stalledKeeper{stalled: make(chan struct{})}, slog.New(slog.DiscardHandler), nil)
		})
		options := Options{Clock: fake, Watch: time.Hour, Hold: gate}
		w := waiting{fake: fake, dispatch: dispatch, grantID: testGrantID}
		var body, target, contentType string
		if azure {
			w.r, _ = newAzureRig(t, options)
			w.password, body, target, contentType = azureFederatedPlaceholder, tokenForm(azureFederatedPlaceholder).Encode(), "https://"+boundHost+azureTokenPath, slackForm
		} else {
			w.r = newServedRig(t, []string{slackAPIHost, slackFileHost}, slackRules(), options)
			grantSlack(w.r, limitedPlaceholder, w.grantID, limitedTo(channelA), requests.AirlockSecret{Slots: map[string]string{requests.SlotValue: slackValue}})
			w.password, body, target, contentType = limitedPlaceholder, postTo(channelA), "https://"+boundHost+slackPostPath, slackJSON
		}
		connection := w.r.grants.connections[w.password]
		connection.Operator = holdPerson
		w.r.grants.setConnection(w.password, connection)
		request := heldRequest(t, http.MethodPost, target, "Authorization", "Bearer "+w.password, "Content-Type", contentType)
		if azure {
			request.Header.Del("Authorization")
		}
		w.finish, w.done = sendHeldOpen(t, w.r.client(w.password), request, body[:len(body)/2], body[len(body)/2:])
		awaitValueReads(t, w.r, w.grantID, 1)
		testwait.Until(t, "the call to join the watch", func() (int, bool) {
			n := watchMembers(w.r.proxy, w.grantID)
			return n, n == 1
		})
		return w
	}
	for _, kind := range []struct {
		name  string
		azure bool
	}{{"a Slack post", false}, {"a token request", true}} {
		for _, row := range []struct {
			name    string
			waited  time.Duration
			change  func(w waiting)
			status  int
			code    string
			further int
		}{
			{"its grant ended", lastLookAfter + time.Second, func(w waiting) { w.r.grants.endGrant(w.password, w.grantID) }, http.StatusProxyAuthRequired, codeGrantNotLive, 1},
			{"its person is held", requests.CheckLife + time.Second, func(w waiting) { w.dispatch.SetHeld(holdPerson, true) }, http.StatusForbidden, hold.CodeHeld, 1},
			{"its grant cannot be read", lastLookAfter + time.Second, func(w waiting) { w.r.grants.refuseConnection(w.password, databaseDown) }, http.StatusServiceUnavailable, codeGrantUnreadable, 1},
			{"nothing changed", requests.CheckLife + time.Second, func(waiting) {}, http.StatusOK, "", 1},
			{"it waited no longer than a check stands", lastLookAfter, func(waiting) {}, http.StatusOK, "", 0},
		} {
			t.Run(kind.name+" that waited, "+row.name, func(t *testing.T) {
				w := open(t, kind.azure)
				reads := w.r.grants.connectionReads()
				row.change(w)
				w.fake.Advance(row.waited)
				w.finish()
				got := testwait.Receive(t, "the request to be answered", w.done)
				if got.err != nil || got.status != row.status || got.code != row.code {
					t.Fatalf("the request was answered %d %s %q (%v); want %d %s", got.status, got.code, got.body, got.err, row.status, row.code)
				}
				if sent := len(w.r.requests()); (sent == 1) != (row.status == http.StatusOK) {
					t.Fatalf("the service got %d requests; want one where the request was served, and else none", sent)
				}
				if further := w.r.grants.connectionReads() - reads; further != row.further {
					t.Fatalf("the grant was read %d times after the request had joined the watch; want %d", further, row.further)
				}
			})
		}
	}
}
