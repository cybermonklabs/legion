package proxy

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/openanswer"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	openFirstName   = "OPEN_FIRST_TOKEN"
	openSecondName  = "OPEN_SECOND_TOKEN"
	openProjectName = "OPEN_PROJECT_TOKEN"
	openProject     = "OPEN"
	openPlainHost   = "plain.example.net"
	openStreamPath  = "/v1/open-stream/"
	openSocketPath  = "/v1/open-socket/"
	openCallsEndIn  = 10 * time.Second
	openCallsLoseIn = 10 * time.Minute
)

type openGrant struct {
	id, password, holder string
}

type openRuntime struct {
	name, enrollmentID string
	key                *ecdsa.PrivateKey
	first, second      openGrant
}

type openCall struct {
	name   string
	read   atomic.Int64
	ended  chan time.Time
	served chan struct{}
}

func (c *openCall) pump(read func() (int, error)) {
	go func() {
		for {
			n, err := read()
			c.read.Add(int64(n))
			if err != nil {
				c.ended <- time.Now()
				return
			}
		}
	}()
}

type openCallsRig struct {
	*profileRig
	registry *metrics.Registry

	mu     sync.Mutex
	served map[string]chan struct{}
}

var openKinds = policytest.KindsFileOf(`[{"name": "open", "hosts": ["` + boundHost + `"], "headers": ["Authorization"], "ways": ["swap"]}]`)

func openSecret(name string) memory.Secret {
	return policytest.Proxied(policytest.Secret(name, profileOperator, policy.TierAgent, "the-real-value-of-"+name), "open")
}

func newOpenCallsRig(t *testing.T, o Options) *openCallsRig {
	t.Helper()
	registry := metrics.New()
	o.CarriedCalls, o.CarriedGrants = NewCarriedCalls(registry), NewCarriedGrants(registry)
	stored := []memory.Secret{openSecret(openFirstName), openSecret(openSecondName)}
	r := &openCallsRig{
		profileRig: newProfileRig(t, openKinds, profileWorld{stored: stored, person: profileOperator}, o),
		registry:   registry,
		served:     map[string]chan struct{}{},
	}
	r.answerWith(func(w http.ResponseWriter, request *http.Request, _ proxyrulestest.Request) bool {
		return r.answerOpen(w, request)
	})
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) { r.answerOpen(w, request) }))
	t.Cleanup(plain.Close)
	r.addresses[openPlainHost] = []netip.Addr{netip.MustParseAddr("93.184.216.70")}
	r.dialTo[net.JoinHostPort(openPlainHost, "80")] = plain.Listener.Addr().String()
	return r
}

func (r *openCallsRig) serving(name string) chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.served[name] == nil {
		r.served[name] = make(chan struct{})
	}
	return r.served[name]
}

func (r *openCallsRig) answerOpen(w http.ResponseWriter, request *http.Request) bool {
	if name, ok := strings.CutPrefix(request.URL.Path, openSocketPath); ok {
		defer close(r.serving(name))
		conn, err := (&websocket.Upgrader{}).Upgrade(w, request, nil)
		if err != nil {
			return true
		}
		defer conn.Close()
		sendOpen(request.Context(), func(line string) error { return conn.WriteMessage(websocket.TextMessage, []byte(line)) })
		return true
	}
	name, ok := strings.CutPrefix(request.URL.Path, openStreamPath)
	if !ok {
		return false
	}
	defer close(r.serving(name))
	w.WriteHeader(http.StatusOK)
	sendOpen(request.Context(), func(line string) error {
		if _, err := io.WriteString(w, line); err != nil {
			return err
		}
		return http.NewResponseController(w).Flush()
	})
	return true
}

func sendOpen(ctx context.Context, send func(line string) error) {
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for send("a line of an open call\n") == nil {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (r *openCallsRig) runtime(t *testing.T, name string) *openRuntime {
	t.Helper()
	rt := &openRuntime{name: name}
	rt.enrollmentID, rt.key = ciphertest.InsertSession(t, r.st.Pool, profileOperator)
	grant := func(secret string) openGrant {
		id, released := r.grantAs(t, rt.enrollmentID, rt.key, secret, "", nil)
		return openGrant{id: id, password: released.ProxyPassword, holder: placeholderOf(t, released, secret, requests.SlotValue)}
	}
	rt.first, rt.second = grant(openFirstName), grant(openSecondName)
	return rt
}

func (r *openCallsRig) end(t *testing.T, rt *openRuntime) {
	t.Helper()
	service, err := enroll.New(&enroll.Service{Store: r.st}, requests.PendingEnder{})
	if err != nil {
		t.Fatalf("the enrollment service: %v", err)
	}
	var pod string
	if err := r.st.Pool.QueryRow(t.Context(), `update enrollments set kind='pod' where id=$1 returning runtime_id`, rt.enrollmentID).Scan(&pod); err != nil {
		t.Fatalf("read the pod of %s: %v", rt.name, err)
	}
	tx, err := r.st.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	end := serviceends.End{Kind: serviceends.KindPod, Record: pod, Reason: "its token leaked", By: "operator@example.com"}
	if met, err := service.EndService(t.Context(), tx, end); err != nil || met.Enrollments != 1 {
		t.Fatalf("end the pod of %s: %d enrollments, %v; want 1", rt.name, met.Enrollments, err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit the end of %s: %v", rt.name, err)
	}
}

func (r *openCallsRig) call(name string) *openCall {
	return &openCall{name: name, ended: make(chan time.Time, 1), served: r.serving(name)}
}

func (r *openCallsRig) get(t *testing.T, rt *openRuntime, name, target string, headers ...string) *openCall {
	t.Helper()
	c := r.call(name)
	request, err := newRequest(testwait.Context(t), http.MethodGet, target+openStreamPath+name, "", headers...)
	if err != nil {
		t.Fatal(err)
	}
	answer, err := r.client(rt.first.password).Do(request)
	if err != nil || answer.StatusCode != http.StatusOK {
		t.Fatalf("open %s: %v, %+v; want 200", name, err, answer)
	}
	t.Cleanup(func() { answer.Body.Close() })
	buffer := make([]byte, 512)
	c.pump(func() (int, error) { return answer.Body.Read(buffer) })
	return c
}

func (r *openCallsRig) socket(t *testing.T, rt *openRuntime, name string) *openCall {
	t.Helper()
	c := r.call(name)
	dialer := websocket.Dialer{
		Proxy:           http.ProxyURL(&url.URL{Scheme: "http", User: url.UserPassword("agent", rt.first.password), Host: r.addr}),
		TLSClientConfig: &tls.Config{RootCAs: r.trust},
	}
	conn, _, err := dialer.DialContext(testwait.Context(t), "wss://"+boundHost+openSocketPath+name, http.Header{"Authorization": {"Bearer " + rt.first.holder}})
	if err != nil {
		t.Fatalf("open %s: %v", name, err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	c.pump(func() (int, error) {
		_, message, err := conn.ReadMessage()
		return len(message), err
	})
	return c
}

func (r *openCallsRig) tunnel(t *testing.T, rt *openRuntime, name string) *openCall {
	t.Helper()
	c := r.call(name)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("bind the service of %s: %v", name, err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer close(c.served)
		defer conn.Close()
		sendOpen(context.Background(), func(line string) error {
			_, err := io.WriteString(conn, line)
			return err
		})
	}()
	host := name + ".tunnel.example.net"
	r.addresses[host] = []netip.Addr{netip.AddrFrom4([4]byte{93, 184, 217, byte(len(r.addresses))})}
	r.dialTo[net.JoinHostPort(host, "443")] = listener.Addr().String()
	answer, _, reader := r.connectRaw(net.JoinHostPort(host, "443"), basic(rt.first.password))
	if answer.StatusCode != http.StatusOK {
		t.Fatalf("open %s: CONNECT = %d; want 200", name, answer.StatusCode)
	}
	buffer := make([]byte, 512)
	c.pump(func() (int, error) { return reader.Read(buffer) })
	return c
}

func (r *openCallsRig) streams(t *testing.T, rt *openRuntime, own, second string) (calls []*openCall, closed <-chan struct{}) {
	t.Helper()
	calls = []*openCall{r.call(own), r.call(second)}
	conn := h2ThroughAs(t, r.rig, rt.first.password)
	byStream := map[uint32]*openCall{}
	for i, held := range []openGrant{rt.first, rt.second} {
		id := conn.send(h2Fields(http.MethodGet, "https", boundHost, openStreamPath+calls[i].name, hpack.HeaderField{Name: "authorization", Value: "Bearer " + held.holder}))
		byStream[id] = calls[i]
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		end := func(id uint32) {
			if c := byStream[id]; c != nil {
				c.ended <- time.Now()
				delete(byStream, id)
			}
		}
		defer func() {
			for id := range byStream {
				end(id)
			}
		}()
		for {
			frame, err := conn.framer.ReadFrame()
			if err != nil {
				return
			}
			switch f := frame.(type) {
			case *http2.SettingsFrame:
				if !f.IsAck() {
					_ = conn.framer.WriteSettingsAck()
				}
			case *http2.PingFrame:
				if !f.IsAck() {
					_ = conn.framer.WritePing(true, f.Data)
				}
			case *http2.DataFrame:
				n := uint32(len(f.Data()))
				if c := byStream[f.StreamID]; c != nil {
					c.read.Add(int64(n))
				}
				if n > 0 {
					_ = conn.framer.WriteWindowUpdate(0, n)
					_ = conn.framer.WriteWindowUpdate(f.StreamID, n)
				}
				if f.StreamEnded() {
					end(f.StreamID)
				}
			case *http2.MetaHeadersFrame:
				if f.StreamEnded() {
					end(f.StreamID)
				}
			case *http2.RSTStreamFrame:
				end(f.StreamID)
			}
		}
	}()
	return calls, done
}

type runtimeCalls struct {
	own          []*openCall
	second       *openCall
	h2ConnClosed <-chan struct{}
}

func (c runtimeCalls) all() []*openCall { return append(slices.Clone(c.own), c.second) }

func (r *openCallsRig) open(t *testing.T, rt *openRuntime) runtimeCalls {
	t.Helper()
	calls := runtimeCalls{own: []*openCall{
		r.get(t, rt, rt.name+"-stream", "https://"+boundHost, "Authorization", "Bearer "+rt.first.holder),
		r.socket(t, rt, rt.name+"-socket"),
		r.tunnel(t, rt, rt.name+"-tunnel"),
		r.get(t, rt, rt.name+"-forward", "http://"+openPlainHost),
	}}
	both, closed := r.streams(t, rt, rt.name+"-h2", rt.name+"-h2-second")
	calls.own, calls.second, calls.h2ConnClosed = append(calls.own, both[0]), both[1], closed
	carry(t, "as they open", calls.all())
	return calls
}

func carry(t *testing.T, when string, calls []*openCall) {
	t.Helper()
	for _, c := range calls {
		from := c.read.Load()
		testwait.Until(t, fmt.Sprintf("%s to carry bytes %s", c.name, when), func() (string, bool) {
			select {
			case at := <-c.ended:
				t.Fatalf("%s ended at %s %s; want it carried on", c.name, at.Format(time.RFC3339Nano), when)
			default:
			}
			return fmt.Sprintf("%d bytes since", c.read.Load()-from), c.read.Load() > from
		})
	}
}

func endAtBothEnds(t *testing.T, when string, calls []*openCall) time.Time {
	t.Helper()
	var last time.Time
	for _, c := range calls {
		at := testwait.Receive(t, fmt.Sprintf("%s to end at the command %s", c.name, when), c.ended)
		if at.After(last) {
			last = at
		}
		testwait.Receive(t, fmt.Sprintf("%s to end at its service %s", c.name, when), c.served)
	}
	return last
}

func (r *openCallsRig) refusedNow(t *testing.T, rt *openRuntime, status int, code string) {
	t.Helper()
	for _, target := range []string{net.JoinHostPort(boundHost, "443"), net.JoinHostPort(echoHost, "443")} {
		answer, _ := r.requestRaw(http.MethodConnect, target, target, basic(rt.first.password))
		if answer.StatusCode != status || answer.Header.Get(codeHeader) != code {
			t.Fatalf("a new CONNECT of %s by %s = %d %s; want %d %s", target, rt.name, answer.StatusCode, answer.Header.Get(codeHeader), status, code)
		}
	}
}

// TestOpenCallsOfAnEndedRuntime: every kind of call that stands open through the airlock ends with its
// grant, at the command and at its service, and nothing else ends with it. Two runtimes each hold a
// stream, a WebSocket, a tunnel, a plain forward and two HTTP/2 streams of one connection, the second
// of another grant of the runtime, over a real store.
//
// On the real clock, one runtime ends in the store just after a watch read that found it live. Its
// next read does not answer and takes its whole bound, and its calls still end within ten seconds of
// the commit. The other runtime's reads answer late in theirs: its calls go on, but for the one of
// its second grant, which is revoked alone and ends without the connection it shares.
//
// On the proxy's clock, the store cannot be read from that same commit on. The calls of both runtimes
// go on for minutes and new requests are refused. The first read that answers ends the ended
// runtime's calls alone. Then the store fails or stalls for good, and the other runtime's calls end
// ten minutes after the start of the last read that answered, and no sooner.
//
// On the real clock again, with a short limit in place of the ten minutes, the same end comes from the
// call's own timer while each read stalls.
//
// The rows on the real clock speak HTTP/1.1 and HTTP/2 themselves, so the suite's HTTP/1.1 run has
// them and its h2 run, which would send the same bytes, does not.
//
//nolint:paralleltest // it holds the end of open calls to openCallsEndIn of wall-clock time, which the load of parallel tests could push past
func TestOpenCallsOfAnEndedRuntime(t *testing.T) {
	onRealClock := func(name string, row func(t *testing.T)) {
		if suiteProtocol == protocolHTTP1 {
			t.Run(name, row)
		}
	}
	onRealClock("while the store answers", func(t *testing.T) {
		const late = 3 * time.Second
		r := newOpenCallsRig(t, Options{})
		ending, standing := r.runtime(t, "ending"), r.runtime(t, "standing")
		ended, stands := r.open(t, ending), r.open(t, standing)

		firstRead := make(chan struct{})
		var watched, stalled sync.Once
		var over atomic.Bool
		r.grants.answerReads(func(ctx context.Context, placeholder string, read func() (requests.AirlockConnection, error)) (requests.AirlockConnection, error) {
			if placeholder != ending.first.password && placeholder != ending.second.holder {
				grant, err := read()
				answers := time.NewTimer(late)
				defer answers.Stop()
				select {
				case <-answers.C:
				case <-ctx.Done():
				}
				return grant, err
			}
			stall := false
			if over.Load() && placeholder == ending.first.password {
				stalled.Do(func() { stall = true })
			}
			if stall {
				<-ctx.Done()
				return requests.AirlockConnection{}, ctx.Err()
			}
			grant, err := read()
			if placeholder == ending.first.password {
				watched.Do(func() { close(firstRead) })
			}
			return grant, err
		})
		testwait.Receive(t, "a watch read that finds the runtime live", firstRead)
		over.Store(true)
		r.end(t, ending)
		committed := time.Now()
		if err := r.grants.machine.Load().RevokeGrant(t.Context(), standing.second.id, standing.enrollmentID, nil); err != nil {
			t.Fatalf("revoke the standing runtime's second grant: %v", err)
		}
		revoked := time.Now()

		if took := endAtBothEnds(t, "once the runtime ended", ended.all()).Sub(committed); took > openCallsEndIn {
			t.Errorf("the last call of the ended runtime ended %s after the commit; want %s at most", took.Round(time.Millisecond), openCallsEndIn)
		}
		if took := endAtBothEnds(t, "once its grant was revoked", []*openCall{stands.second}).Sub(revoked); took > openCallsEndIn {
			t.Errorf("the second grant's stream ended %s after its revocation; want %s at most", took.Round(time.Millisecond), openCallsEndIn)
		}
		testwait.Receive(t, "the HTTP/2 connection of the ended runtime to close once it carries no call", ended.h2ConnClosed)
		testwait.Span(t, watchCloseBound, "passes the moment at which the proxy would close the connection that the revoked grant's stream left, "+
			"were no other call on it: a connection it leaves open shows nothing then")
		carry(t, "once the other runtime and the second grant had ended", stands.own)
		awaitCalls(t, r.registry, len(stands.own))
		r.grants.answerReads(nil)
		r.refusedNow(t, ending, http.StatusProxyAuthRequired, codeGrantNotLive)
	})

	for _, outage := range []struct {
		name   string
		answer connectionRead
	}{
		{"while the store fails", func(context.Context, string, func() (requests.AirlockConnection, error)) (requests.AirlockConnection, error) {
			return requests.AirlockConnection{}, databaseDown
		}},
		{"while the store stalls", func(ctx context.Context, _ string, _ func() (requests.AirlockConnection, error)) (requests.AirlockConnection, error) {
			<-ctx.Done()
			return requests.AirlockConnection{}, ctx.Err()
		}},
	} {
		t.Run(outage.name, func(t *testing.T) {
			r := newOpenCallsRig(t, Options{Clock: fakeClock()})
			fake := r.fake(t)
			ending, standing := r.runtime(t, "ending"), r.runtime(t, "standing")
			ended, stands := r.open(t, ending), r.open(t, standing)
			lose := func() {
				r.grants.answerReads(outage.answer)
				r.proxy.watchBound, r.proxy.grantReadBound = shortBound, shortBound
			}
			awaitWatchesArmed(t, r.rig, fake.Now().Add(watchInterval))

			r.end(t, ending)
			lose()
			for range 3 {
				r.watchTick(t)
				awaitWatchesArmed(t, r.rig, fake.Now().Add(watchInterval))
			}
			fake.Advance(100 * watchInterval)
			awaitWatchesArmed(t, r.rig, fake.Now().Add(watchInterval))
			carry(t, "in an outage of seven minutes", append(ended.all(), stands.all()...))
			for _, rt := range []*openRuntime{ending, standing} {
				r.refusedNow(t, rt, http.StatusServiceUnavailable, codeGrantUnreadable)
			}

			r.grants.answerReads(nil)
			r.proxy.watchBound = watchReadBound
			r.watchTick(t)
			good := fake.Now()
			endAtBothEnds(t, "at the first read that answers", ended.all())
			awaitCalls(t, r.registry, len(stands.all()))
			awaitWatchesArmed(t, r.rig, good.Add(watchInterval))
			carry(t, "past the first read that answers", stands.all())
			for _, line := range append(r.logs.cuts(), r.logs.joins()...) {
				if line.fields["enrollment"] != ending.enrollmentID || line.fields["reason"] != requests.ErrGrantNotLive.Error() {
					t.Fatalf("the first read that answers ended the call %v; want the ended runtime's alone, in the grant's own words", line.fields)
				}
			}

			lose()
			limit := good.Add(openCallsLoseIn - watchCloseBound)
			fake.Set(limit.Add(-3 * time.Second))
			awaitWatchesArmed(t, r.rig, good.Add(150*watchInterval))
			fake.Set(limit.Add(-time.Millisecond))
			carry(t, "until its last read that answered began ten minutes ago, less the close", stands.all())
			fake.Set(limit)
			endAtBothEnds(t, "ten minutes after its last read that answered began", stands.all())
			awaitCalls(t, r.registry, 0)
			fake.Advance(watchCloseBound)
			testwait.Receive(t, "the HTTP/2 connection to close once it carries no call", stands.h2ConnClosed)
		})
	}

	onRealClock("while the store stalls on the real clock", func(t *testing.T) {
		const limit = 2 * time.Second
		r := newOpenCallsRig(t, Options{Watch: 300 * time.Millisecond})
		r.proxy.contactLimit = limit
		standing := r.runtime(t, "standing")
		opening := time.Now()
		calls := r.open(t, standing)
		release := make(chan struct{})
		defer close(release)
		r.grants.answerReads(func(context.Context, string, func() (requests.AirlockConnection, error)) (requests.AirlockConnection, error) {
			<-release
			return requests.AirlockConnection{}, errors.New("the row is over")
		})
		stalled := time.Now()
		last := endAtBothEnds(t, "at the limit", calls.all())
		if last.Sub(opening) < limit || last.Sub(stalled) > limit+watchCloseBound {
			t.Fatalf("the last call ended %s after the first was opened and %s after the reads stalled; want it ended %s after its last read that answered", last.Sub(opening), last.Sub(stalled), limit)
		}
	})
}

// TestTheTimesOfAnOpenCallAddUp: the watch's interval, the bound of one read and the close make ten
// seconds at most, the lost-contact limit and the close ten minutes at most, and a read ends no later
// than the next one is due. A close here has as long as that of an open answer of the API.
func TestTheTimesOfAnOpenCallAddUp(t *testing.T) {
	t.Parallel()
	s := New(Options{Grants: newFakeGrants(), Log: slog.New(slog.DiscardHandler)})
	if sum := s.watch + s.watchBound + watchCloseBound; sum > openCallsEndIn {
		t.Errorf("a read every %s, %s for the read and %s for the close make %s; want %s at most", s.watch, s.watchBound, watchCloseBound, sum, openCallsEndIn)
	}
	if sum := s.contactLimit + watchCloseBound; sum > openCallsLoseIn {
		t.Errorf("the lost-contact limit of %s and %s for the close make %s; want %s at most", s.contactLimit, watchCloseBound, sum, openCallsLoseIn)
	}
	if watchCloseBound != openanswer.CloseLimit {
		t.Errorf("a close has %s here and %s at the API; want the same", watchCloseBound, openanswer.CloseLimit)
	}
	if s.watchBound > s.watch {
		t.Errorf("one read may take %s, longer than the %s to the next; want each read over when the next is due", s.watchBound, s.watch)
	}
}

func stillWatched(s *Server, grantID string) int {
	s.carried.mu.Lock()
	defer s.carried.mu.Unlock()
	n := 0
	if g := s.carried.watches[grantID]; g != nil {
		for call := range g.members {
			if !call.cut {
				n++
			}
		}
	}
	return n
}

// TestAnOpenCallThatLostContactEndsByItsOwnLastGoodReading: while its grant cannot be read, a call ends
// at the limit from the start of the last read that answered: the one that admitted it, or a later one
// of the watch, from that read's start and not from its answer. A read that fails moves nothing, one
// that never returns holds nothing up, and a call admitted later ends later.
func TestAnOpenCallThatLostContactEndsByItsOwnLastGoodReading(t *testing.T) {
	t.Parallel()
	open := func(t *testing.T) (*rig, *watchedGrants, func() *heldCall) {
		t.Helper()
		r, watched, registry := newCarriedRig(t, testRules())
		holdCalls(r)
		client, opened := r.client(workerPlaceholder), 0
		return r, watched, func() *heldCall {
			t.Helper()
			call := startHeld(r, client, heldPath(opened), "Authorization", "Bearer "+workerPlaceholder)
			opened++
			awaitCalls(t, registry, opened)
			return call
		}
	}
	endsAt := func(t *testing.T, r *rig, call *heldCall, at time.Time, others int) {
		t.Helper()
		r.fake(t).Set(at.Add(-time.Millisecond))
		if n := stillWatched(r.proxy, testGrantID); n != others+1 {
			t.Fatalf("%d calls are open a millisecond before the limit; want %d", n, others+1)
		}
		r.fake(t).Set(at)
		if n := stillWatched(r.proxy, testGrantID); n != others {
			t.Fatalf("%d calls are open at the limit; want %d", n, others)
		}
		endedWith(t, "the call at its limit", []*heldCall{call}, http.StatusServiceUnavailable, codeGrantUnreadable, contactLost)
	}

	t.Run("each call from the read that admitted it while every read fails", func(t *testing.T) {
		r, watched, start := open(t)
		fake := r.fake(t)
		began := fake.Now()
		first := start()
		fake.Advance(2 * time.Second)
		second := start()
		watched.refuseConnection(workerPlaceholder, databaseDown)
		fake.Set(began.Add(149 * watchInterval))
		awaitWatchesArmed(t, r, began.Add(150*watchInterval))
		endsAt(t, r, first, began.Add(lostContactLimit), 1)
		awaitWatchesArmed(t, r, began.Add(150*watchInterval))
		fake.Set(began.Add(150 * watchInterval))
		awaitWatchesArmed(t, r, began.Add(151*watchInterval))
		endsAt(t, r, second, began.Add(2*time.Second+lostContactLimit), 0)
	})
	t.Run("from the start of the last read and not from its answer", func(t *testing.T) {
		r, watched, start := open(t)
		fake := r.fake(t)
		began := fake.Now()
		call := start()
		gate := watched.shut(t, "connection "+workerPlaceholder)
		r.watchTick(t)
		testwait.Receive(t, "the watch's read to begin", gate.arrived)
		fake.Advance(3 * time.Second)
		gate.open()
		awaitWatchesArmed(t, r, began.Add(2*watchInterval))
		watched.refuseConnection(workerPlaceholder, databaseDown)
		endsAt(t, r, call, began.Add(watchInterval+lostContactLimit), 0)
	})
	t.Run("the first of its two grants to lose contact", func(t *testing.T) {
		r, watched, registry := newCarriedRig(t, enrollmentRules())
		r.addGrant(peerPlaceholder, peerGrantID, testEnrollID, peerName, peerValue)
		holdCalls(r)
		began := r.fake(t).Now()
		client := r.client(workerPlaceholder)
		own := startHeld(r, client, heldPath(0), "Authorization", "Bearer "+workerPlaceholder)
		defer own.cancel()
		handled := startHeld(r, client, heldPath(1), "X-Second", "Token "+peerPlaceholder)
		awaitCalls(t, registry, 2)
		watched.refuseConnection(peerPlaceholder, databaseDown)
		r.fake(t).Set(began.Add(149 * watchInterval))
		awaitWatchesArmed(t, r, began.Add(150*watchInterval))
		endsAt(t, r, handled, began.Add(lostContactLimit), 1)
	})
	t.Run("while a read never returns", func(t *testing.T) {
		r, watched, start := open(t)
		began := r.fake(t).Now()
		call := start()
		gate := watched.shut(t, "connection "+workerPlaceholder)
		r.watchTick(t)
		testwait.Receive(t, "the watch's read to begin", gate.arrived)
		endsAt(t, r, call, began.Add(lostContactLimit), 0)
	})
}

func startHeldPerson(t *testing.T, notHeldFor time.Duration) (r *rig, watched *watchedGrants, dispatch *projectaccesstest.Server, call *heldCall) {
	t.Helper()
	watched, options, registry := carriedOptions()
	fake := watched.clock
	dispatch = projectaccesstest.NewServer(t, nil, map[string]string{holdPerson: projectaccess.MemberFull})
	if notHeldFor != 0 {
		dispatch.SetNotHeldUntil(holdPerson, fake.Now().Add(notHeldFor))
	}
	client := projectaccess.New(dispatch.URL, dispatch.Account, nil)
	client.UseClock(fake.Now)
	client.Keep(&stalledKeeper{stalled: make(chan struct{})}, slog.New(slog.DiscardHandler), nil)
	options.Hold = hold.New(hold.Config{Access: client, Log: slog.New(slog.DiscardHandler), Now: fake.Now})
	r = newRig(t, options)
	r.grants = watched.fakeGrants
	r.grants.setConnection(workerPlaceholder, heldConnection())
	holdCalls(r)
	call = startHeld(r, r.client(workerPlaceholder), heldPath(0), "Authorization", "Bearer "+workerPlaceholder)
	awaitCalls(t, registry, 1)
	return r, watched, dispatch, call
}

// TestAPersonsHoldDeadlineEndsAnOpenCallThatLostContact: a person is served until the deadline of
// Dispatch's last answer that they are not held. While neither Dispatch nor the store can be read, an
// open call of theirs ends at the watch's first read past that deadline, which comes before the
// lost-contact limit: the deadline of the answer that admitted the call, or of a later read's.
func TestAPersonsHoldDeadlineEndsAnOpenCallThatLostContact(t *testing.T) {
	t.Parallel()
	const admittedUntil, renewedUntil = 2 * time.Minute, 5 * time.Minute
	for _, row := range []struct {
		name    string
		renewed bool
		until   time.Duration
	}{
		{"by the answer that admitted it", false, admittedUntil},
		{"by the answer of a later read", true, renewedUntil},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, watched, dispatch, call := startHeldPerson(t, admittedUntil)
			fake := r.fake(t)
			start := fake.Now()
			if row.renewed {
				dispatch.SetNotHeldUntil(holdPerson, start.Add(renewedUntil))
				fake.Set(start.Add(10 * watchInterval))
				awaitWatchesArmed(t, r, start.Add(11*watchInterval))
			}
			dispatch.SetDown(true)
			watched.refuseConnection(workerPlaceholder, databaseDown)
			r.proxy.watchBound = shortBound

			fake.Set(start.Add(row.until - watchInterval))
			awaitWatchesArmed(t, r, start.Add(row.until))
			stillOpen(t, "before the deadline", []*heldCall{call})
			fake.Set(start.Add(row.until))
			endedWith(t, "the call past the deadline", []*heldCall{call}, http.StatusServiceUnavailable, hold.CodeUncheckable, "has passed its deadline")
		})
	}
}

// TestAnOpenCallWhosePersonsHoldCannotBeCheckedLosesContact: Dispatch's answer that a person is not held
// can name no deadline. While neither Dispatch nor its kept answer can be read, no reading of the grant
// is a good one, though the grant itself answers, and a call of that person ends at its lost-contact limit.
func TestAnOpenCallWhosePersonsHoldCannotBeCheckedLosesContact(t *testing.T) {
	t.Parallel()
	r, _, dispatch, call := startHeldPerson(t, 0)
	start := r.fake(t).Now()
	dispatch.SetDown(true)
	r.proxy.watchBound = shortBound
	r.fake(t).Set(start.Add(149 * watchInterval))
	awaitWatchesArmed(t, r, start.Add(150*watchInterval))
	stillOpen(t, "before the limit", []*heldCall{call})
	r.fake(t).Set(start.Add(lostContactLimit))
	if n := stillWatched(r.proxy, testGrantID); n != 0 {
		t.Fatalf("%d calls of the person are open at the limit; want none", n)
	}
	endedWith(t, "the call at its limit", []*heldCall{call}, http.StatusServiceUnavailable, codeGrantUnreadable, contactLost)
}

type standingCalls struct {
	*profileRig
	registry *metrics.Registry
}

func newStandingCalls(t *testing.T, world profileWorld, fake *clocktest.Fake) standingCalls {
	t.Helper()
	registry := metrics.New()
	r := newProfileRig(t, openKinds, world, Options{Clock: fake, CarriedCalls: NewCarriedCalls(registry), CarriedGrants: NewCarriedGrants(registry)})
	holdCalls(r.rig)
	return standingCalls{r, registry}
}

func (s standingCalls) open(t *testing.T, secret string, i int) (openGrant, *heldCall) {
	t.Helper()
	enrollmentID, key := ciphertest.InsertSession(t, s.st.Pool, profileOperator)
	id, released := s.grantAs(t, enrollmentID, key, secret, "", nil)
	grant := openGrant{id: id, password: released.ProxyPassword, holder: placeholderOf(t, released, secret, requests.SlotValue)}
	call := startHeld(s.rig, s.client(grant.password), heldPath(i), "Authorization", "Bearer "+grant.holder)
	awaitCalls(t, s.registry, i+1)
	return grant, call
}

func (s standingCalls) readTo(t *testing.T, at time.Time) {
	t.Helper()
	s.fake(t).Set(at)
	awaitWatchesArmed(t, s.rig, at.Add(watchInterval))
}

func (s standingCalls) carried(t *testing.T, when string, grant openGrant, call *heldCall) {
	t.Helper()
	if n := stillWatched(s.proxy, grant.id); n != 1 {
		t.Fatalf("%d calls of the grant are open %s; want 1", n, when)
	}
	stillOpen(t, when, []*heldCall{call})
}

func (s standingCalls) endsAt(t *testing.T, grant openGrant, call *heldCall, limit time.Time) {
	t.Helper()
	s.fake(t).Set(limit.Add(-time.Millisecond))
	s.carried(t, "a millisecond before its limit", grant, call)
	s.fake(t).Set(limit)
	if n := stillWatched(s.proxy, grant.id); n != 0 {
		t.Fatalf("%d calls of the grant are open at its limit; want none", n)
	}
	endedWith(t, "the call at its limit", []*heldCall{call}, http.StatusServiceUnavailable, codeGrantUnreadable, contactLost)
}

// TestAnOpenCallWhoseProjectDispatchCannotAnswerForLosesContact: a grant's read asks Dispatch about the
// project a secret of the grant is tagged with. While Dispatch gives no answer, that read is no good
// one, though the store answers and the grant stands: the call ends at its lost-contact limit, and a
// new request of the grant is refused. A grant with no such secret asks Dispatch only what kind of
// member its person is, and the broker keeps that answer for an hour, so its call goes on. Where
// Dispatch answers again before the limit, the call goes on with a new one.
func TestAnOpenCallWhoseProjectDispatchCannotAnswerForLosesContact(t *testing.T) {
	t.Parallel()
	start := func(t *testing.T) (standingCalls, *projectaccesstest.Server) {
		t.Helper()
		fake := clocktest.New(time.Now())
		dispatch := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{openProject: {Visibility: "public", Owner: profileOperator}},
			map[string]string{profileOperator: projectaccess.MemberFull})
		ofProject := openSecret(openProjectName)
		ofProject.Tags[policy.TagProject] = openProject
		return newStandingCalls(t, profileWorld{
			stored: []memory.Secret{ofProject, openSecret(openFirstName)},
			person: profileOperator,
			projects: func(st *store.Store) projectaccess.Access {
				client := projectaccess.New(dispatch.URL, dispatch.Account, nil)
				client.UseClock(fake.Now)
				client.Keep(st, slog.New(slog.DiscardHandler), nil)
				return client
			},
		}, fake), dispatch
	}
	silence := func(t *testing.T, s standingCalls, dispatch *projectaccesstest.Server) (lastGood time.Time) {
		t.Helper()
		asked := s.fake(t).Now()
		dispatch.SetDown(true)
		for at := asked; at.Sub(asked) < projectaccess.CacheTTL; {
			lastGood, at = at, at.Add(watchInterval)
			s.readTo(t, at)
		}
		return lastGood
	}

	t.Run("and ends at its limit where a call of no project goes on", func(t *testing.T) {
		s, dispatch := start(t)
		tagged, ofProject := s.open(t, openProjectName, 0)
		untagged, ofNone := s.open(t, openFirstName, 1)
		good := silence(t, s, dispatch)
		read := good.Add(149 * watchInterval)
		s.readTo(t, read)
		target := net.JoinHostPort(boundHost, "443")
		if answer, _ := s.requestRaw(http.MethodConnect, target, target, basic(tagged.password)); answer.StatusCode != http.StatusServiceUnavailable || answer.Header.Get(codeHeader) != codeGrantUnreadable {
			t.Fatalf("a new CONNECT by the grant of the project = %d %s; want 503 %s", answer.StatusCode, answer.Header.Get(codeHeader), codeGrantUnreadable)
		}
		s.endsAt(t, tagged, ofProject, good.Add(lostContactLimit))
		awaitCalls(t, s.registry, 1)
		for range 2 {
			read = read.Add(149 * watchInterval)
			s.readTo(t, read)
			s.carried(t, "past the limit of the other", untagged, ofNone)
		}
	})
	t.Run("and goes on with a new limit where Dispatch answers again before it", func(t *testing.T) {
		s, dispatch := start(t)
		tagged, call := s.open(t, openProjectName, 0)
		first := silence(t, s, dispatch)
		s.readTo(t, first.Add(100*watchInterval))
		dispatch.SetDown(false)
		s.readTo(t, first.Add(101*watchInterval))
		good := silence(t, s, dispatch)
		s.fake(t).Set(first.Add(lostContactLimit))
		s.carried(t, "at its first limit", tagged, call)
		s.readTo(t, good.Add(149*watchInterval))
		s.endsAt(t, tagged, call, good.Add(lostContactLimit))
	})
}

// TestAnOpenCallLosesContactByItsGrantsChecksAndNotByItsValue: the watch reads a grant's value again once
// it has run out or the policy has moved. A reading is good while the grant's release checks stand
// under the live policy version, whether the value can be read or not. So a call ends at its
// lost-contact limit where the policy moved and the checks cannot be made under it, and goes on where
// the secret store alone gives no answer, also once the broker releases nothing new since its policy
// has not been validated for ten minutes.
func TestAnOpenCallLosesContactByItsGrantsChecksAndNotByItsValue(t *testing.T) {
	t.Parallel()
	storeDown := errors.New("the secret store gives no answer")
	start := func(t *testing.T) (standingCalls, openGrant, *heldCall, time.Time) {
		t.Helper()
		fake := clocktest.New(time.Now())
		s := newStandingCalls(t, profileWorld{stored: []memory.Secret{openSecret(openFirstName)}, person: profileOperator}, fake)
		s.grants.machine.Load().Clock = fake
		grant, call := s.open(t, openFirstName, 0)
		return s, grant, call, fake.Now()
	}
	movePolicy := func(t *testing.T, s standingCalls, name string) {
		t.Helper()
		before := s.grants.PolicyVersion()
		s.local.Put(openSecret(name))
		if err := s.grants.machine.Load().Policy.Refresh(t.Context()); err != nil {
			t.Fatalf("load the changed policy: %v", err)
		}
		if s.grants.PolicyVersion() == before {
			t.Fatalf("the policy version is %s before and after a secret was added; want it moved", before)
		}
	}
	refused := func(t *testing.T, s standingCalls, grant openGrant, code string) {
		t.Helper()
		answer, _ := s.get(s.client(grant.password), "https://"+boundHost+"/v1/new", "Authorization", "Bearer "+grant.holder)
		if answer.StatusCode != http.StatusServiceUnavailable || answer.Header.Get(codeHeader) != code {
			t.Fatalf("a new request of the grant = %d %s; want 503 %s", answer.StatusCode, answer.Header.Get(codeHeader), code)
		}
	}
	outlives := func(t *testing.T, s standingCalls, grant openGrant, call *heldCall, good time.Time) (read time.Time) {
		t.Helper()
		read = good.Add(149 * watchInterval)
		s.readTo(t, read)
		s.fake(t).Set(good.Add(lostContactLimit))
		s.carried(t, "ten minutes after its last reading but one", grant, call)
		return read
	}

	t.Run("a value that ran out while the secret store is down", func(t *testing.T) {
		s, grant, call, admitted := start(t)
		s.local.Fail("read", storeDown)
		s.proxy.DropName(openFirstName)
		refused(t, s, grant, codeGrantUnreadable)
		read := outlives(t, s, grant, call, admitted)
		read = outlives(t, s, grant, call, read)
		refused(t, s, grant, codePolicyStale)
		outlives(t, s, grant, call, read)
	})
	t.Run("a policy that moved and a value that cannot be read after the checks", func(t *testing.T) {
		s, grant, call, admitted := start(t)
		movePolicy(t, s, openSecondName)
		s.local.Fail("read", storeDown)
		read := outlives(t, s, grant, call, admitted)
		outlives(t, s, grant, call, read)
	})
	t.Run("a policy that moved and checks that cannot be made", func(t *testing.T) {
		s, grant, call, admitted := start(t)
		movePolicy(t, s, openSecondName)
		s.readTo(t, admitted.Add(watchInterval))
		good := outlives(t, s, grant, call, admitted)
		movePolicy(t, s, openProjectName)
		if _, err := s.st.Pool.Exec(t.Context(), `alter table policy_head rename to policy_head_out_of_reach`); err != nil {
			t.Fatalf("take the policy head out of reach: %v", err)
		}
		s.readTo(t, good.Add(149*watchInterval))
		refused(t, s, grant, codeGrantUnreadable)
		s.endsAt(t, grant, call, good.Add(lostContactLimit))
	})
}

// TestARequestThatWaitedReadsItsGrantAgainAsItsCallOpens: a request's hold, values and lookup can take
// longer than one watch interval after the read that admitted it. The watch of its call counts from
// that read. Where an interval has passed, the request reads its grant again before anything leaves: a
// grant that has ended refuses it, and a read that says nothing about the grant lets it go on.
func TestARequestThatWaitedReadsItsGrantAgainAsItsCallOpens(t *testing.T) {
	t.Parallel()
	waiting := func(t *testing.T, waited time.Duration, meanwhile func(*watchedGrants)) (*rig, *metrics.Registry, *heldCall, time.Time) {
		t.Helper()
		r, watched, registry := newCarriedRig(t, testRules())
		holdCalls(r)
		began := r.fake(t).Now()
		gate := watched.shut(t, "values "+testGrantID)
		call := startHeld(r, r.client(workerPlaceholder), heldPath(0), "Authorization", "Bearer "+workerPlaceholder)
		testwait.Receive(t, "the request's read of its values to begin", gate.arrived)
		r.fake(t).Advance(waited)
		if meanwhile != nil {
			meanwhile(watched)
		}
		gate.open()
		return r, registry, call, began
	}
	t.Run("a call that opens within the interval is read one interval after its admission", func(t *testing.T) {
		r, registry, call, began := waiting(t, 3*time.Second, nil)
		defer call.cancel()
		awaitCalls(t, registry, 1)
		if watch, limit := armedAt(r.fake(t), began.Add(watchInterval)), armedAt(r.fake(t), began.Add(lostContactLimit)); watch != 1 || limit != 1 {
			t.Fatalf("%d timers are armed one interval and %d the lost-contact limit after the read that admitted the call; want one of each", watch, limit)
		}
	})
	t.Run("a grant that still stands is read one interval after its second read and its limit counts from the first", func(t *testing.T) {
		r, registry, call, began := waiting(t, watchInterval, nil)
		defer call.cancel()
		awaitCalls(t, registry, 1)
		if watch, limit := armedAt(r.fake(t), began.Add(2*watchInterval)), armedAt(r.fake(t), began.Add(lostContactLimit)); watch != 1 || limit != 1 {
			t.Fatalf("%d timers are armed one interval after the second read and %d the lost-contact limit after the first; want one of each", watch, limit)
		}
	})
	t.Run("a grant that ended meanwhile refuses it", func(t *testing.T) {
		r, _, call, _ := waiting(t, watchInterval, func(watched *watchedGrants) {
			watched.refuseConnection(workerPlaceholder, requests.ErrGrantNotLive)
		})
		endedWith(t, "the request whose grant ended while it waited", []*heldCall{call}, http.StatusProxyAuthRequired, codeGrantNotLive, requests.ErrGrantNotLive.Error())
		if sent, cuts := r.requests(), r.logs.cuts(); len(sent) != 0 || len(cuts) != 0 {
			t.Fatalf("the service got %+v of a request whose grant had ended, and the watch ended %d calls; want it refused before its call opened", sent, len(cuts))
		}
	})
	t.Run("a grant that cannot be read then carries it", func(t *testing.T) {
		r, registry, call, _ := waiting(t, watchInterval, func(watched *watchedGrants) {
			watched.refuseConnection(workerPlaceholder, databaseDown)
		})
		defer call.cancel()
		r.awaitSent(t, "the service to get the request")
		awaitCalls(t, registry, 1)
	})
}

// TestAWatchReadThatWaitsForValuesEndsWhatItAlreadyKnows: the values of a grant can take an upstream's
// time to read. What the grant's own row says ends its open calls without waiting for them, and a read
// that waits for another request's read of the same values ends at its own bound, so that the next
// read still finds the grant ended.
func TestAWatchReadThatWaitsForValuesEndsWhatItAlreadyKnows(t *testing.T) {
	t.Parallel()
	open := func(t *testing.T) (*rig, *watchedGrants, *heldCall) {
		t.Helper()
		r, watched, registry := newCarriedRig(t, testRules())
		holdCalls(r)
		call := startHeld(r, r.client(workerPlaceholder), heldPath(0), "Authorization", "Bearer "+workerPlaceholder)
		awaitCalls(t, registry, 1)
		watched.setPolicyVersion("policy-that-has-the-values-read-again")
		return r, watched, call
	}
	t.Run("a name that left the grant", func(t *testing.T) {
		r, watched, call := open(t)
		gate := watched.shut(t, "values "+testGrantID)
		withheld := testConnection()
		withheld.Names = map[string]requests.AirlockGrantName{openSecondName: withheld.Names[workerName]}
		watched.setConnection(workerPlaceholder, withheld)
		r.watchTick(t)
		testwait.Receive(t, "the watch's read of the values to begin", gate.arrived)
		endedWith(t, "the call whose name left its grant, while the values are read", []*heldCall{call}, http.StatusForbidden, codeNoBoundName, workerName+" is no longer a name of this grant")
	})
	t.Run("a grant that ends while another request reads its values", func(t *testing.T) {
		r, watched, call := open(t)
		r.proxy.watchBound = shortBound
		gate := watched.shut(t, "values "+testGrantID)
		other := startHeld(r, r.client(workerPlaceholder), heldPath(1), "Authorization", "Bearer "+workerPlaceholder)
		defer other.cancel()
		testwait.Receive(t, "the other request's read of the values to begin", gate.arrived)
		r.watchTick(t)
		awaitWatchesArmed(t, r, r.fake(t).Now().Add(watchInterval))
		watched.refuseConnection(workerPlaceholder, requests.ErrGrantNotLive)
		r.watchTick(t)
		endedWith(t, "the call whose grant ended", []*heldCall{call}, http.StatusProxyAuthRequired, codeGrantNotLive, requests.ErrGrantNotLive.Error())
	})
}

// TestTheEndOfAnOpenCallClosesItsConnectionUnderTheTLSClose: crypto/tls writes a close_notify before it
// closes a socket, and gives that write five seconds. The connection of an ended call closes
// watchCloseBound after the cut, while that write still waits for a command that takes nothing.
func TestTheEndOfAnOpenCallClosesItsConnectionUnderTheTLSClose(t *testing.T) {
	t.Parallel()
	wrap, held := firstHeld()
	r := newRig(t, Options{Clock: fakeClock()}, wrap)
	_, conn, reader := joinedThrough(t, r)
	frame(t, conn, reader, "a frame while the grant carries it")
	socket := testwait.Receive(t, "the command's connection", held)
	socket.holdWrite()
	r.grants.refuseConnection(workerPlaceholder, requests.ErrGrantNotLive)
	r.watchTick(t)
	fake := r.fake(t)
	fake.AwaitArmedAt(t, "the close of the ended call's connection", fake.Now().Add(watchCloseBound))
	fake.Advance(watchCloseBound)
	socket.waitClosing(t)
}

// TestACallThatHasNoAnswerYetIsRefusedWhenItsGrantEnds: a tunnel whose dial still waits and a plain
// forward whose service has not answered end in the grant's own words, and leave the watch.
func TestACallThatHasNoAnswerYetIsRefusedWhenItsGrantEnds(t *testing.T) {
	t.Parallel()
	refused := func(t *testing.T, r *rig, registry *metrics.Registry, answer *http.Response, body string) {
		t.Helper()
		if answer.StatusCode != http.StatusProxyAuthRequired || answer.Header.Get(codeHeader) != codeGrantNotLive || !strings.Contains(body, requests.ErrGrantNotLive.Error()) {
			t.Fatalf("the call was answered %d %s %q; want 407 %s in the grant's words", answer.StatusCode, answer.Header.Get(codeHeader), body, codeGrantNotLive)
		}
		awaitCalls(t, registry, 0)
	}
	t.Run("a tunnel", func(t *testing.T) {
		r, watched, registry := newCarriedRig(t, testRules())
		r.holdDial = func(ctx context.Context) context.Context {
			<-ctx.Done()
			return ctx
		}
		conn, err := net.Dial("tcp", r.addr)
		if err != nil {
			t.Fatalf("dial the proxy: %v", err)
		}
		defer conn.Close()
		target := net.JoinHostPort(echoHost, "443")
		if _, err := io.WriteString(conn, "CONNECT "+target+" HTTP/1.1\r\nHost: "+target+"\r\n"+basic(workerPlaceholder)+"\r\n"); err != nil {
			t.Fatalf("write the CONNECT: %v", err)
		}
		awaitCalls(t, registry, 1)
		watched.refuseConnection(workerPlaceholder, requests.ErrGrantNotLive)
		r.watchTick(t)
		if err := conn.SetReadDeadline(readDeadline(t)); err != nil {
			t.Fatal(err)
		}
		answer, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatalf("read the answer to the CONNECT: %v", err)
		}
		refused(t, r, registry, answer, bodyOf(t, answer))
	})
	t.Run("a plain forward", func(t *testing.T) {
		r, watched, registry := newCarriedRig(t, testRules())
		plain := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) { <-request.Context().Done() }))
		t.Cleanup(plain.Close)
		r.addresses[openPlainHost] = []netip.Addr{netip.MustParseAddr("93.184.216.70")}
		r.dialTo[net.JoinHostPort(openPlainHost, "80")] = plain.Listener.Addr().String()
		done := r.callInBackground(r.client(workerPlaceholder), http.MethodGet, "http://"+openPlainHost+"/", "")
		awaitCalls(t, registry, 1)
		watched.refuseConnection(workerPlaceholder, requests.ErrGrantNotLive)
		r.watchTick(t)
		got := testwait.Receive(t, "the plain forward to be answered", done)
		if got.err != nil {
			t.Fatalf("the plain forward ended with %v; want the proxy's refusal", got.err)
		}
		refused(t, r, registry, got.answer, got.body)
	})
}
