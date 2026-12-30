package proxy

import (
	"bufio"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// upgradePath is the path these rows upgrade at: the stand-in service answers an upgrade
// there and its own body everywhere else, as S does in the broker's local stack.
const upgradePath = "/v1/socket"

// upgradeStandIn makes the stand-in service answer 101 at that path and then speak the little
// line protocol these rows pass frames with: one line in, one line out. It is proxyrulestest's
// own upgrade stand, the one cmd/dev-proxy-stands installs on S, so these rows and a check
// script drive the one answer.
func upgradeStandIn(t *testing.T, r *rig) {
	t.Helper()
	r.answerWith(proxyrulestest.NewUpgradeStand(proxyrulestest.UpgradeOptions{Path: upgradePath}).Answer)
}

// upgradeThrough opens a connection to the bound host through the proxy, sends the upgrade
// request on it as a GET at upgradePath, and answers the 101 and the connection the frames pass
// on.
func upgradeThrough(t *testing.T, r *rig) (*http.Response, net.Conn, *bufio.Reader) {
	t.Helper()
	return upgradeThroughPath(t, r, workerPlaceholder, http.MethodGet, upgradePath)
}

// upgradeThroughPath is upgradeThrough with placeholder as the proxy password and the upgrade's
// own Authorization, at the method and path given, for a row whose point is one of the three: the
// grant whose person the hold asks about (held_test.go), and the method and the path a joined
// connection's line writes (refusal_record_test.go's clip table).
func upgradeThroughPath(t *testing.T, r *rig, placeholder, method, path string) (*http.Response, net.Conn, *bufio.Reader) {
	t.Helper()
	conn := connectForUpgrade(t, r, placeholder)
	upgraded, reader := requestUpgrade(t, conn, placeholder, method, path)
	return upgraded, conn, reader
}

// connectForUpgrade is the connection upgradeThroughPath sends its upgrade on: a CONNECT to the
// bound host with placeholder as the proxy password, and the TLS of the proxy's own certificate
// over it, with nothing sent on it yet. A row that holds a write of the socket under it
// (heldConn) asks for the hold between this and requestUpgrade, so the hold takes the proxy's
// first write after the handshake, the 101's.
func connectForUpgrade(t *testing.T, r *rig, placeholder string) *tls.Conn {
	t.Helper()
	answer, conn, _ := r.connectRaw(net.JoinHostPort(boundHost, "443"), basic(placeholder))
	if answer.StatusCode != http.StatusOK {
		t.Fatalf("the CONNECT answered %d; want 200", answer.StatusCode)
	}
	decrypted := tls.Client(conn, &tls.Config{RootCAs: r.trust, ServerName: boundHost})
	if err := decrypted.Handshake(); err != nil {
		t.Fatalf("the TLS handshake with the proxy: %v", err)
	}
	t.Cleanup(func() { decrypted.Close() })
	return decrypted
}

// requestUpgrade sends the upgrade request on decrypted, at the method and path given with
// placeholder as its Authorization, and answers the service's answer and the reader the bytes
// after it arrive on.
func requestUpgrade(t *testing.T, decrypted *tls.Conn, placeholder, method, path string) (*http.Response, *bufio.Reader) {
	t.Helper()
	request := method + " " + path + " HTTP/1.1\r\n" +
		"Host: " + boundHost + "\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Version: 13\r\n" +
		"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n" +
		"Authorization: Bearer " + placeholder + "\r\n\r\n"
	if _, err := decrypted.Write([]byte(request)); err != nil {
		t.Fatalf("write the upgrade request: %v", err)
	}
	reader := bufio.NewReader(decrypted)
	upgraded, err := http.ReadResponse(reader, &http.Request{Method: http.MethodGet})
	if err != nil {
		t.Fatalf("read the answer to the upgrade: %v", err)
	}
	return upgraded, reader
}

// TestAWebSocketUpgradeIsSwappedAndThenJoined: an upgrade is a request like any other until the
// service answers 101 - so the value reaches the service in the header the entry names, and the
// Upgrade and Connection headers survive the swap - and after the 101 the two connections are
// one and the frames cross it both ways.
func TestAWebSocketUpgradeIsSwappedAndThenJoined(t *testing.T) {
	r := newRig(t, Options{})
	upgradeStandIn(t, r)

	upgraded, conn, reader := upgradeThrough(t, r)
	if upgraded.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("the upgrade answered %d; want 101", upgraded.StatusCode)
	}
	if got := upgraded.Header.Get("Upgrade"); got != "websocket" {
		t.Errorf("the answer's Upgrade = %q; want websocket", got)
	}

	seen := r.requests()
	if len(seen) != 1 {
		t.Fatalf("the service saw %d requests; want the upgrade", len(seen))
	}
	if got, want := seen[0].Header.Get("Authorization"), "Bearer "+workerValue; got != want {
		t.Fatalf("the service saw Authorization %q; want %q: the swap reaches an upgrade's own headers", got, want)
	}
	if got := seen[0].Header.Get("Upgrade"); got != "websocket" {
		t.Errorf("the service saw Upgrade %q; want websocket: the header has to survive the rewrite", got)
	}
	if got := seen[0].Header.Get("Connection"); !strings.Contains(strings.ToLower(got), "upgrade") {
		t.Errorf("the service saw Connection %q; want it to name Upgrade", got)
	}

	if _, err := conn.Write([]byte("a frame from the command\n")); err != nil {
		t.Fatalf("write a frame to the joined connection: %v", err)
	}
	frame, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("read the service's frame: %v", err)
	}
	if want := "the service read a frame from the command\n"; frame != want {
		t.Fatalf("the service's frame is %q; want %q: the bytes pass both ways", frame, want)
	}
}

// TestNoProtocolSwitchIsCarriedOnADecryptedConnection: on a connection the proxy has decrypted, a
// CONNECT asks the service to open a tunnel and an Upgrade naming h2c asks it to speak HTTP/2 in
// the clear on that connection; either way what crosses after the answer is no request the proxy
// reads, so the decision would be made for one request and the value carried with every byte
// after it. Each is refused with its own words, under PROTOCOL_SWITCH_REFUSED, and the service is
// sent nothing - under an entry that allows every method and path, so what refuses them is the
// proxy and not the entry's methods. These are HTTP/1.1 requests; their HTTP/2 forms are
// TestEachStreamOfOneH2ConnectionIsDecidedOnItsOwn's CONNECT stream, and an Upgrade header, which
// net/http's HTTP/2 server answers 400 before any handler runs. The named revert: the refusal
// taken out of serveBound, which carries both to the service.
// If this test fails because it is brittle, delete it.
func TestNoProtocolSwitchIsCarriedOnADecryptedConnection(t *testing.T) {
	for _, row := range []struct {
		name, request, reason string
	}{
		{
			name: "a CONNECT",
			request: "CONNECT " + boundHost + ":443 HTTP/1.1\r\n" +
				"Host: " + boundHost + ":443\r\n" +
				"Authorization: Bearer " + workerPlaceholder + "\r\n\r\n",
			reason: "a CONNECT inside a connection the proxy decrypted",
		},
		{
			name: "an upgrade to h2c",
			request: "GET /v1/things HTTP/1.1\r\n" +
				"Host: " + boundHost + "\r\n" +
				"Connection: Upgrade, HTTP2-Settings\r\n" +
				"Upgrade: h2c\r\n" +
				"HTTP2-Settings: AAMAAABkAARAAAAAAAIAAAAA\r\n" +
				"Authorization: Bearer " + workerPlaceholder + "\r\n\r\n",
			reason: "an upgrade to h2c",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRuledRig(t, proxyrules.Rules{
				Kinds: []proxyrules.Kind{swapKind(workerKind, []string{boundHost}, "authorization")},
				Names: []proxyrules.Binding{swapBinding(workerName, workerKind)},
			}, Options{})
			answer, conn, _ := r.connectRaw(net.JoinHostPort(boundHost, "443"), basic(workerPlaceholder))
			if answer.StatusCode != http.StatusOK {
				t.Fatalf("the CONNECT answered %d; want 200", answer.StatusCode)
			}
			decrypted := tls.Client(conn, &tls.Config{RootCAs: r.trust, ServerName: boundHost})
			t.Cleanup(func() { decrypted.Close() })
			if _, err := decrypted.Write([]byte(row.request)); err != nil {
				t.Fatalf("write the request: %v", err)
			}
			if err := decrypted.SetReadDeadline(readDeadline(t)); err != nil {
				t.Fatalf("set the read deadline: %v", err)
			}
			refused, err := http.ReadResponse(bufio.NewReader(decrypted), &http.Request{Method: http.MethodGet})
			if err != nil {
				t.Fatalf("read the answer: %v", err)
			}
			body, _ := io.ReadAll(refused.Body)
			if refused.StatusCode != http.StatusForbidden || !strings.Contains(string(body), row.reason) {
				t.Fatalf("the request was answered %d %q; want 403 naming %q", refused.StatusCode, body, row.reason)
			}
			if seen := r.requests(); len(seen) != 0 {
				t.Fatalf("the service was sent %v; want nothing", seen)
			}
			if refusals := r.logs.refusals(); len(refusals) != 1 || refusals[0].fields["code"] != codeProtocolSwitch {
				t.Fatalf("the refusal recorded %v; want one record coded %s", refusals, codeProtocolSwitch)
			}
		})
	}
}

// TestTheIdleLimitEndsAQuietUpgradedConnection: the joined connection is the command's own, so
// the limit that ends a quiet tunnel ends a quiet upgrade too - a WebSocket nobody is speaking
// on is state the broker holds for nobody.
//
// The window begins when the proxy begins writing the 101: its bytes reach the command, and the
// command reads them, before that write returns. The row makes that order certain: it holds the
// socket write of the 101 once its bytes have gone, moves the clock half the window, lets the
// write return, and moves the other half once the join is reading what the command sends, which
// it starts only after the write has returned through the limit. A fake's move waits for the
// function of each timer it fires, so the move that ends the window has closed the socket by the
// time it returns.
func TestTheIdleLimitEndsAQuietUpgradedConnection(t *testing.T) {
	const idle = 400 * time.Millisecond
	fake := fakeClock()
	wrap, held := firstHeld()
	r := newRig(t, Options{Idle: idle, Clock: fake}, wrap)
	upgradeStandIn(t, r)

	conn := connectForUpgrade(t, r, workerPlaceholder)
	socket := testwait.Receive(t, "the connection the proxy's listener accepted", held)
	released := make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	defer release()
	socket.holdWriteUntil(released)
	upgraded, reader := requestUpgrade(t, conn, workerPlaceholder, http.MethodGet, upgradePath)
	if upgraded.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("the upgrade answered %d; want 101", upgraded.StatusCode)
	}
	if at := fake.AwaitArmed(t, "the idle limit of the joined connection", 1)[0]; !at.Equal(fake.Now().Add(idle)) {
		t.Fatalf("the idle limit is armed for %s; want %s, the whole of the %s window", at, fake.Now().Add(idle), idle)
	}
	fake.Advance(idle / 2)
	release()
	socket.waitReading(t)
	fake.Advance(idle - idle/2)
	select {
	case <-socket.closing:
	default:
		t.Fatal("the socket stayed open past the idle window that began when the 101's write began")
	}
	if err := conn.SetReadDeadline(readDeadline(t)); err != nil {
		t.Fatalf("set the read deadline: %v", err)
	}
	rest, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("the joined connection was not closed by the idle limit: %v", err)
	}
	if len(rest) != 0 {
		t.Fatalf("the joined connection carried %q after the upgrade; want nothing", rest)
	}
}

// watchFast is Options.Watch for the rows that still run the watch of a carried call on the wall
// clock (enrollment_test.go and held_test.go): short enough that a row does not wait out the real
// interval, long enough that a handful of them are a handful of reads and not a busy loop.
const watchFast = 20 * time.Millisecond

// cutWait is the span the rows still on the wall clock (enrollment_test.go and held_test.go) take
// their bounds from while they wait for a cut they expect: held_test.go's read deadline, and in
// enrollment_test.go's cut row its request's context (twice it) and the bound its verdict holds
// the cut to (took > cutWait).
const cutWait = 5 * time.Second

// frameStand is the stand-in service the rows below pass frames to. proxyrulestest's own stand
// answers one frame and lets its connection go, which is the join ending by itself; a row about
// a grant that ends under an open join needs a service that keeps reading, and it needs to read
// back which frames reached that service, since the frame a closed connection did not carry is
// what says it was closed.
type frameStand struct {
	// path is the path this stand answers 101 at; a request to any other path is the stand-in
	// service's own line.
	path string

	mu     sync.Mutex
	frames []string

	// done is closed when the answer below has returned, which is after the proxy's own
	// ServeHTTP returned and closed the connection to this service: what the stand holds
	// then is all it will ever hold, so a row reads the frames once this says so rather
	// than sleeping for a frame that may still be on its way.
	done     chan struct{}
	doneOnce sync.Once
}

// finish says the hijacked answer has returned. The once is there because one service may
// answer more than one upgrade in a row's life, and a channel is closed once.
func (f *frameStand) finish() {
	f.doneOnce.Do(func() { close(f.done) })
}

// waitDone waits for that answer to return, woken by the stand's own goroutine.
func (f *frameStand) waitDone(t *testing.T) {
	t.Helper()
	testwait.Receive(t, "the service's answer to return once the join was over", f.done)
}

// Answer is proxyrulestest.Answer: 101 at the stand's path, and then one line back for each line
// in, as proxyrulestest's own stand answers its one.
func (f *frameStand) Answer(w http.ResponseWriter, _ *http.Request, seen proxyrulestest.Request) bool {
	if seen.Path != f.path {
		return false
	}
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "the stand-in service cannot be taken over", http.StatusInternalServerError)
		return true
	}
	conn, buffered, err := hijacker.Hijack()
	if err != nil {
		http.Error(w, "the stand-in service could not hijack: "+err.Error(), http.StatusInternalServerError)
		return true
	}
	defer f.finish()
	defer conn.Close()
	if _, err := buffered.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n"); err != nil {
		return true
	}
	if err := buffered.Flush(); err != nil {
		return true
	}
	for {
		line, err := buffered.ReadString('\n')
		if err != nil {
			return true
		}
		f.mu.Lock()
		f.frames = append(f.frames, strings.TrimSpace(line))
		f.mu.Unlock()
		if _, err := buffered.WriteString("the service read " + strings.TrimSpace(line) + "\n"); err != nil {
			return true
		}
		if err := buffered.Flush(); err != nil {
			return true
		}
	}
}

// read is every frame the service has read, as a copy of its own: a row reads them while the
// service is still being sent frames.
func (f *frameStand) read() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.frames)
}

// joinedThrough upgrades through the proxy as a GET at upgradePath to a frameStand of its own and
// answers that stand and the joined connection, with the 101 already read.
func joinedThrough(t *testing.T, r *rig) (*frameStand, net.Conn, *bufio.Reader) {
	t.Helper()
	stand, conn, reader, _ := joinedThroughPath(t, r, http.MethodGet, upgradePath)
	return stand, conn, reader
}

// joinedThroughPath is joinedThrough at the method and path given, with the 101 itself, for a row
// whose point is the method or the path the join's own line writes.
func joinedThroughPath(t *testing.T, r *rig, method, path string) (*frameStand, net.Conn, *bufio.Reader, *http.Response) {
	t.Helper()
	stand := &frameStand{path: path, done: make(chan struct{})}
	r.answerWith(stand.Answer)
	upgraded, conn, reader := upgradeThroughPath(t, r, workerPlaceholder, method, path)
	if upgraded.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("the upgrade answered %d; want 101", upgraded.StatusCode)
	}
	return stand, conn, reader, upgraded
}

// frame writes one frame on a joined connection and reads the service's answer to it, which is
// what says the join is carrying bytes.
func frame(t *testing.T, conn net.Conn, reader *bufio.Reader, line string) {
	t.Helper()
	if err := conn.SetReadDeadline(readDeadline(t)); err != nil {
		t.Fatalf("set the read deadline: %v", err)
	}
	if _, err := conn.Write([]byte(line + "\n")); err != nil {
		t.Fatalf("write %q to the joined connection: %v", line, err)
	}
	answer, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("read the service's answer to %q: %v", line, err)
	}
	if want := "the service read " + line + "\n"; answer != want {
		t.Fatalf("the service answered %q; want %q", answer, want)
	}
}

// waitClosed reads the joined connection until it ends, which is what the proxy's close looks
// like from the command's side. A connection the close missed sits here until the shared wait
// gives up (readDeadline) and answers a timeout instead, which fails the row.
func waitClosed(t *testing.T, conn net.Conn, reader *bufio.Reader) {
	t.Helper()
	if err := conn.SetReadDeadline(readDeadline(t)); err != nil {
		t.Fatalf("set the read deadline: %v", err)
	}
	rest, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("the joined connection was not closed: %v", err)
	}
	if len(rest) != 0 {
		t.Fatalf("the joined connection carried %q before it closed; want nothing", rest)
	}
}

// TestAJoinedConnectionIsClosedWhenItsGrantStopsCarryingIt: a joined connection is the one
// connection no later request is read on, so the read that stops every other call of a grant
// that has ended never runs for it, and the idle limit bounds nothing on a socket a service
// pings. The grant is read for the connection itself instead, and a grant that no longer
// carries it closes it: the frames stop, and a frame written after that reaches no service.
// If this test fails because it is brittle, delete it.
func TestAJoinedConnectionIsClosedWhenItsGrantStopsCarryingIt(t *testing.T) {
	withheld := testConnection()
	withheld.Names = map[string]requests.AirlockGrantName{
		"OTHER_TOKEN": {Slots: map[string]string{requests.SlotValue: placeholder.Prefix + "otherotherotherotherotherother01"}},
	}
	for _, row := range []struct {
		name   string
		end    func(f *fakeGrants)
		reason string
	}{
		{"the grant has ended", func(f *fakeGrants) {
			f.refuseConnection(workerPlaceholder, requests.ErrGrantNotLive)
		}, requests.ErrGrantNotLive.Error()},
		{"every name of the grant is withheld", func(f *fakeGrants) {
			f.refuseConnection(workerPlaceholder, requests.ErrAirlockNoNames)
		}, requests.ErrAirlockNoNames.Error()},
		{"the name this upgrade was decided for is withheld", func(f *fakeGrants) {
			f.setConnection(workerPlaceholder, withheld)
		}, workerName + " is no longer a name of this grant"},
	} {
		t.Run(row.name, func(t *testing.T) {
			const carried = "a frame while the grant carries this connection"
			r := newRig(t, Options{Clock: fakeClock()})
			stand, conn, reader := joinedThrough(t, r)
			frame(t, conn, reader, carried)

			row.end(r.grants)
			r.watchTick(t)
			waitClosed(t, conn, reader)
			_, _ = conn.Write([]byte("a frame after the grant stopped carrying it\n"))
			stand.waitDone(t)
			if frames := stand.read(); !slices.Equal(frames, []string{carried}) {
				t.Fatalf("the service read %q; want the one frame from before the grant stopped carrying the connection", frames)
			}

			lines := r.logs.joins()
			if len(lines) != 1 {
				t.Fatalf("the proxy wrote %d lines for the close; want the one", len(lines))
			}
			if got := lines[0].fields["reason"]; got != row.reason {
				t.Errorf("the close logged the reason %v; want %q", got, row.reason)
			}
			if got := lines[0].fields["grant"]; got != testGrantID {
				t.Errorf("the close logged the grant %v; want %s", got, testGrantID)
			}
			for key, value := range lines[0].fields {
				if text, ok := value.(string); ok && (strings.Contains(text, workerPlaceholder) || strings.Contains(text, workerValue)) {
					t.Errorf("the close logged %s = %q; want neither the placeholder nor the value", key, text)
				}
			}
		})
	}
}

// TestAJoinedConnectionIsClosedWhenTheCurrentPolicyRefusesItsGrant: the connection read says
// nothing about the policy - it checks the grant's liveness, its enrollment's lease and the
// names its operator withheld, and no more - so a grant the current policy refuses is found by
// the read of the values, the one every other request of that grant makes for itself. A joined
// connection makes it too, and is closed by what it answers: the frames stop, and a frame
// written after that reaches no service, where a new call of that grant is already answered 407.
// If this test fails because it is brittle, delete it.
func TestAJoinedConnectionIsClosedWhenTheCurrentPolicyRefusesItsGrant(t *testing.T) {
	refusal := fmt.Errorf("%w: the current policy no longer allows %s", requests.ErrGrantNotLive, workerName)
	const carried = "a frame while the policy allows this grant"
	r := newRig(t, Options{Clock: fakeClock()})
	stand, conn, reader := joinedThrough(t, r)
	frame(t, conn, reader, carried)

	r.grants.refuseValues(refusal)
	r.grants.setPolicyVersion("policy-v2")
	r.watchTick(t)
	waitClosed(t, conn, reader)
	_, _ = conn.Write([]byte("a frame after the policy refused the grant\n"))
	stand.waitDone(t)
	if frames := stand.read(); !slices.Equal(frames, []string{carried}) {
		t.Fatalf("the service read %q; want the one frame from before the policy refused the grant", frames)
	}

	lines := r.logs.joins()
	if len(lines) != 1 {
		t.Fatalf("the proxy wrote %d lines for the close; want the one", len(lines))
	}
	if got := lines[0].fields["reason"]; got != refusal.Error() {
		t.Errorf("the close logged the reason %v; want %q, the read's own words", got, refusal)
	}
}

// TestAJoinedConnectionIsClosedWhenTheBrokerNoLongerReleasesItsSlot: a joined connection decided
// for one github-app installation's slot is closed once the broker's read of the name no longer
// releases that slot - the installation has gone - on the rule a new call of that slot is refused
// by (serveBound): the frames stop, and a frame written after that reaches no service. Before
// this, the watcher read the name alone, and the join ran on with the gone installation's token.
// The named revert: proxy-carry-ignores-slot.
// If this test fails because it is brittle, delete it.
func TestAJoinedConnectionIsClosedWhenTheBrokerNoLongerReleasesItsSlot(t *testing.T) {
	const carried = "a frame while the broker releases this slot"
	r := newRig(t, Options{Clock: fakeClock()})
	r.useGitHubAppGrant()
	stand, conn, reader := joinedThrough(t, r)
	frame(t, conn, reader, carried)

	r.removeAcmeInstallation()
	r.watchTick(t)
	waitClosed(t, conn, reader)
	_, _ = conn.Write([]byte("a frame after the broker stopped releasing the slot\n"))
	stand.waitDone(t)
	if frames := stand.read(); !slices.Equal(frames, []string{carried}) {
		t.Fatalf("the service read %q; want the one frame from before the broker stopped releasing the slot", frames)
	}
	lines := r.logs.joins()
	if len(lines) != 1 {
		t.Fatalf("the proxy wrote %d lines for the close; want the one", len(lines))
	}
	if got := lines[0].fields["reason"]; got != noAcmeValue {
		t.Errorf("the close logged the reason %v; want %q", got, noAcmeValue)
	}
	if got := lines[0].fields["slot"]; got != githubAcmeSlot {
		t.Errorf("the close logged the slot %v; want %s", got, githubAcmeSlot)
	}
}

// TestAJoinedConnectionIsClosedAtItsGrantsExpiry: when a grant ends is a time the broker already
// holds, so a joined connection is closed at it without reading anything.
func TestAJoinedConnectionIsClosedAtItsGrantsExpiry(t *testing.T) {
	fake := fakeClock()
	expires := fake.Now().Add(time.Hour)
	bounded := testConnection()
	bounded.Expires = &expires
	r := newRig(t, Options{Clock: fake})
	r.grants.setConnection(workerPlaceholder, bounded)
	stand, conn, reader := joinedThrough(t, r)
	frame(t, conn, reader, "a frame before the grant expires")

	fake.AwaitArmedAt(t, "the watch of the joined connection", fake.Now().Add(watchInterval))
	fake.Set(expires)
	waitClosed(t, conn, reader)
	if frames := stand.read(); len(frames) != 1 {
		t.Fatalf("the service read %q; want the one frame from before the expiry", frames)
	}
}

// TestAGrantReadThatFailedLeavesAJoinedConnectionAlone: a read that did not happen says nothing
// about the grant, so the connection stays open and the error goes to the log. A store down for
// a minute cutting every WebSocket the airlock carries would be an outage of its own.
func TestAGrantReadThatFailedLeavesAJoinedConnectionAlone(t *testing.T) {
	r := newRig(t, Options{Clock: fakeClock()})
	stand, conn, reader := joinedThrough(t, r)
	frame(t, conn, reader, "a frame while the store answers")

	before := r.grants.connectionReads()
	r.grants.refuseConnection(workerPlaceholder, databaseDown)
	for range 3 {
		r.watchTick(t)
	}
	testwait.Until(t, "the watcher to have read the grant three more times", func() (int, bool) {
		reads := r.grants.connectionReads()
		return reads, reads >= before+3
	})
	frame(t, conn, reader, "a frame while the store is down")

	if frames := stand.read(); len(frames) != 2 {
		t.Fatalf("the service read %q; want both frames: a read that failed closes no connection", frames)
	}
	if lines := r.logs.joins(); len(lines) != 0 {
		t.Fatalf("the proxy closed the joined connection and logged %d lines for it; want none", len(lines))
	}
}

// TestAJoinedConnectionSurvivesAMintWhoseUpstreamCouldNotBeAsked: the values read of a grant
// holding a minted name re-mints it, and a minter that could not ask its upstream - no answer,
// a 5xx, a rate limit - refuses with ErrMintUpstream inside an ErrMintFailed. That is a
// refusal of the requests package and no answer about this grant: the grant is live and the
// command's placeholder still opens it. A minted cloud login behind the airlock must survive
// a transient upstream failure without losing every WebSocket the grant carries.
func TestAJoinedConnectionSurvivesAMintWhoseUpstreamCouldNotBeAsked(t *testing.T) {
	upstream := fmt.Errorf("%w: %w: github app 42: installation 7: 502 Bad Gateway", requests.ErrMintFailed, secrets.ErrMintUpstream)
	r := newRig(t, Options{Clock: fakeClock()})
	stand, conn, reader := joinedThrough(t, r)
	frame(t, conn, reader, "a frame while the minter answers")

	before := r.grants.valueReads(testGrantID)
	r.grants.refuseValues(upstream)
	r.grants.setPolicyVersion("policy-v2")
	for range 3 {
		r.watchTick(t)
	}
	testwait.Until(t, "the watcher to have read the grant's values three more times", func() (int, bool) {
		reads := r.grants.valueReads(testGrantID)
		return reads, reads >= before+3
	})
	frame(t, conn, reader, "a frame while the minter's upstream is down")

	if frames := stand.read(); len(frames) != 2 {
		t.Fatalf("the service read %q; want both frames: a mint whose upstream could not be asked closes no connection", frames)
	}
	if lines := r.logs.joins(); len(lines) != 0 {
		t.Fatalf("the proxy closed the joined connection and logged %d lines for it; want none", len(lines))
	}
}

// TestAJoinedConnectionSurvivesAnUnreadRequestersGroup: the values read a joined connection makes
// after a policy change can find a name's requesters group unread (requests.RequesterGroupUnread).
// That pauses the grant and ends nothing: the connection stays open and its frames still reach the
// service. The control: a values read that finds the grant ended (an EndedGrantError) closes it,
// as every refusal of the grant does. The named revert: grantRefusal answering
// requests.RequesterGroupUnread 407.
// If this test fails because it is brittle, delete it.
func TestAJoinedConnectionSurvivesAnUnreadRequestersGroup(t *testing.T) {
	ended := &requests.EndedGrantError{GrantID: testGrantID, Reason: &requests.EndedGrant{GrantID: testGrantID, Why: requests.GrantRevoked}}
	for _, row := range []struct {
		name   string
		why    error
		closed bool
	}{
		{"an unread requesters group", requests.RequesterGroupUnread{Name: workerName, Groups: "readers@example.com"}, false},
		{"the control: an ended grant", ended, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			const carried = "a frame before the values read"
			r := newRig(t, Options{Clock: fakeClock()})
			stand, conn, reader := joinedThrough(t, r)
			frame(t, conn, reader, carried)

			before := r.grants.valueReads(testGrantID)
			r.grants.refuseValues(row.why)
			r.grants.setPolicyVersion("policy-v2")
			if row.closed {
				r.watchTick(t)
				waitClosed(t, conn, reader)
				_, _ = conn.Write([]byte("a frame after the grant ended\n"))
				stand.waitDone(t)
				if frames := stand.read(); !slices.Equal(frames, []string{carried}) {
					t.Fatalf("the service read %q; want the one frame from before the grant ended", frames)
				}
				if lines := r.logs.joins(); len(lines) != 1 || lines[0].fields["reason"] != requests.ErrGrantNotLive.Error() {
					t.Fatalf("the close lines = %+v; want one, naming %q", lines, requests.ErrGrantNotLive)
				}
				return
			}
			for range 3 {
				r.watchTick(t)
			}
			testwait.Until(t, "the watcher to have read the grant's values three more times", func() (int, bool) {
				reads := r.grants.valueReads(testGrantID)
				return reads, reads >= before+3
			})
			frame(t, conn, reader, "a frame while the requesters group is unread")
			if frames := stand.read(); len(frames) != 2 {
				t.Fatalf("the service read %q; want both frames: an unread requesters group closes no connection", frames)
			}
			if lines := r.logs.joins(); len(lines) != 0 {
				t.Fatalf("the proxy closed the joined connection and logged %d lines for it; want none", len(lines))
			}
		})
	}
}

// TestAJoinedConnectionOfAPausedGrantEndsWithItsValuesRead: the grant a joined connection carries
// is paused: its connection read is refused with requests.RequesterGroupUnread, for a name of a
// requester role, and answers the grant beside the refusal, as the broker's read does. A fresh read
// of another name's requesters group that no longer lists the person, for a name with no requester
// role, is a real end that only the values read finds. The watch reads on from the paused connection
// read to the values read when it is due, here after a policy change, and a values read that finds
// the grant ended closes the connection. The control: a values read that finds the grant paused too
// keeps it open, and its frames still reach the service. The named revert: the watch deciding on the
// paused connection read as on any read that failed (readCarried), which never reads the values and
// carries the connection on past the end: the ended row then finds the connection open, and the
// control finds no values read. Both waits are bounded by cutWait, not by the binary's shared wait
// (readDeadline, testwait.GiveUpAt), so the revert fails this test's own rows and leaves the shared
// wait whole for the rows after it.
// If this test fails because it is brittle, delete it.
func TestAJoinedConnectionOfAPausedGrantEndsWithItsValuesRead(t *testing.T) {
	paused := requests.RequesterGroupUnread{Name: workerName, Groups: "readers@example.com"}
	ended := &requests.EndedGrantError{GrantID: testGrantID, Reason: &requests.EndedGrant{GrantID: testGrantID, Why: requests.GrantRevoked}}
	for _, row := range []struct {
		name   string
		why    error
		closed bool
	}{
		{"a values read that finds the grant ended", ended, true},
		{"the control: a values read that finds the grant paused too", paused, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			const carried = "a frame before the pause"
			r := newRig(t, Options{Clock: fakeClock()})
			stand, conn, reader := joinedThrough(t, r)
			frame(t, conn, reader, carried)

			r.grants.pauseGrant(workerPlaceholder, &paused)
			before := r.grants.valueReads(testGrantID)
			r.grants.refuseValues(row.why)
			r.grants.setPolicyVersion("policy-v2")
			if row.closed {
				r.watchTick(t)
				if err := conn.SetReadDeadline(time.Now().Add(cutWait)); err != nil {
					t.Fatalf("set the read deadline: %v", err)
				}
				if rest, err := io.ReadAll(reader); err != nil || len(rest) != 0 {
					t.Fatalf("the joined connection was not closed within %v of the values read that found the grant ended (%q, %v)", cutWait, rest, err)
				}
				_, _ = conn.Write([]byte("a frame after the grant ended\n"))
				stand.waitDone(t)
				if frames := stand.read(); !slices.Equal(frames, []string{carried}) {
					t.Fatalf("the service read %q; want the one frame from before the grant ended", frames)
				}
				if lines := r.logs.joins(); len(lines) != 1 || lines[0].fields["reason"] != requests.ErrGrantNotLive.Error() {
					t.Fatalf("the close lines = %+v; want one, naming %q", lines, requests.ErrGrantNotLive)
				}
				return
			}
			for range 3 {
				r.watchTick(t)
			}
			if !testwait.Holds(cutWait, testwait.Poll, func() bool { return r.grants.valueReads(testGrantID) >= before+3 }) {
				t.Fatalf("the watcher read the paused grant's values %d times within %v of three watch reads; want 3: a paused connection read reads on to the values read", r.grants.valueReads(testGrantID)-before, cutWait)
			}
			frame(t, conn, reader, "a frame while the grant is paused")
			if frames := stand.read(); len(frames) != 2 {
				t.Fatalf("the service read %q; want both frames: a paused grant closes no connection", frames)
			}
			if lines := r.logs.joins(); len(lines) != 0 {
				t.Fatalf("the proxy closed the joined connection and logged %d lines for it; want none", len(lines))
			}
		})
	}
}

// blockedClose is the socket under a joined connection's TLS, with a Close that waits to be
// released and nothing else of it changed. tls.Conn.Close writes close_notify and closes the
// socket under it only after that write, so a Close held here holds open the exact window
// between the two, which is the window the row below is about. A Close that finds a Write of
// the TLS in flight writes no close_notify (heldConn says what that does to a row).
type blockedClose struct {
	net.Conn
	release chan struct{}
}

func (c *blockedClose) Close() error {
	<-c.release
	return c.Conn.Close()
}

// heldConn is a socket the proxy's listener accepted with four things of a row's own, for the
// rows that hold a moment open over the whole proxy rather than over a join of their own: the
// cut row below, which composes it over the held close rather than repeating that, and the idle
// limit's row (TestTheIdleLimitEndsAQuietUpgradedConnection). It is under everything the proxy
// then builds on that connection - the hijack, the idle limit, the cut, the decrypted
// connection's TLS and the join's own copy.
//
// SetReadDeadline does nothing once the row has armed it, and passes through before that.
// That is the poller's own answer made certain rather than waited for: the read the cut has
// to stop is parked in the poller, and a deadline in the past does not end a read whose socket
// became readable before the deadline was set, which is what happens about one run in two
// hundred on a loaded machine. Armed, it is what happens in every run.
//
// Read says when a read of the connection under it is in flight and when it has returned. The
// counts are monotone, which is what lets a wait be for one named read rather than for a
// glance at a state the next read may already have left behind.
//
// Close says when the cut's close has reached the socket, which a row can wait for whichever
// way crypto/tls closes. tls.Conn.Close writes close_notify and then closes the socket, but a
// Close that finds a Write of the connection in flight writes no close_notify and closes the
// socket at once (crypto/tls's Conn.Close). The proxy's write of the service's last answer is
// such a Write until it has returned, which on a loaded machine can be after the cut: a row
// that waited for the command to read close_notify while the socket was held open then waited
// for an alert nobody writes, until the shared wait gave up. cutJoined stops the reads before it
// closes, so a close that has reached the socket is a cut that has been decided, either way.
//
// Write, once the row has asked for it, hands its bytes on and returns only once the socket's
// Close has been called (holdWrite) or once the channel the row gave has closed (holdWriteUntil):
// the bytes reach the command, and every write above them - the tls.Conn's and the idle limit's -
// is still in flight, which is the loaded machine's order made certain.
type heldConn struct {
	net.Conn
	armed atomic.Bool

	// closing is closed by the first Close of the socket (closed does it once).
	closing chan struct{}
	closed  func()

	mu           sync.Mutex
	writeRelease <-chan struct{}
	started      int
	returned     int
}

// newHeldConn is conn with nothing armed and nothing held.
func newHeldConn(conn net.Conn) *heldConn {
	closing := make(chan struct{})
	return &heldConn{Conn: conn, closing: closing, closed: sync.OnceFunc(func() { close(closing) })}
}

// firstHeld is the wrap a row hands newRig to hold the connection the proxy's listener accepts,
// and the channel that connection arrives on, as a heldConn over whatever the wraps before it
// made of the socket. The send cannot wait, since it runs inside the listener's Accept: the row
// opens the one connection and takes the first, and a second would be a connection this row
// never meant.
func firstHeld() (func(net.Conn) net.Conn, <-chan *heldConn) {
	held := make(chan *heldConn, 1)
	return func(c net.Conn) net.Conn {
		socket := newHeldConn(c)
		select {
		case held <- socket:
		default:
		}
		return socket
	}, held
}

// arm makes every read deadline set from here on do nothing.
func (c *heldConn) arm() { c.armed.Store(true) }

// holdWrite makes the next write of the socket return only once the socket's Close has been
// called. The write takes the hold as it starts, so a write that started before this call and
// has not returned yet is not the one held: in the cut row, the 101's, whose bytes the command
// has read before the row asks for the hold.
func (c *heldConn) holdWrite() { c.holdWriteUntil(c.closing) }

// holdWriteUntil is holdWrite with the return held until release closes rather than until the
// socket's Close.
func (c *heldConn) holdWriteUntil(release <-chan struct{}) {
	c.mu.Lock()
	c.writeRelease = release
	c.mu.Unlock()
}

func (c *heldConn) Write(b []byte) (int, error) {
	c.mu.Lock()
	release := c.writeRelease
	c.writeRelease = nil
	c.mu.Unlock()
	n, err := c.Conn.Write(b)
	if release != nil {
		<-release
	}
	return n, err
}

func (c *heldConn) Close() error {
	c.closed()
	return c.Conn.Close()
}

// waitClosing waits for the cut's close to reach the socket.
func (c *heldConn) waitClosing(t *testing.T) {
	t.Helper()
	testwait.Receive(t, "the cut's close to reach the socket under the joined connection", c.closing)
}

func (c *heldConn) SetReadDeadline(deadline time.Time) error {
	if c.armed.Load() {
		return nil
	}
	return c.Conn.SetReadDeadline(deadline)
}

func (c *heldConn) Read(b []byte) (int, error) {
	c.mu.Lock()
	c.started++
	c.mu.Unlock()
	n, err := c.Conn.Read(b)
	c.mu.Lock()
	c.returned++
	c.mu.Unlock()
	return n, err
}

// waitReading waits until a read of the socket is in flight - the join's copy of the command's
// side, parked with nothing to read: in the cut row the one read the cut has to stop, and in the
// idle limit's row the sign that the 101's write has returned through the limit - and answers
// which read that is.
func (c *heldConn) waitReading(t *testing.T) int {
	t.Helper()
	return testwait.Until(t, "a read of the socket to be in flight", func() (int, bool) {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.started, c.started > c.returned
	})
}

// waitReturned waits for the read waitReading answered to return. It waits for that one read
// rather than for a moment with none in flight because a proxy that carried the late frame
// starts its next read of the socket at once: a waiter that read the counts after that would
// be waiting for a moment that has already passed, and a row must not turn on which goroutine
// the scheduler ran first.
func (c *heldConn) waitReturned(t *testing.T, read int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("read %d of the socket, the one in flight when the cut was decided, to have returned", read), func() (int, bool) {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.returned, c.returned >= read
	})
}

// copySink stands for the service at the far end of a join: it holds every byte the copy from
// the command carried to it. The bytes it holds are logtest.Buffer's.
type copySink struct {
	logtest.Buffer
}

// read is every byte the service has been carried so far, which a row reads while the copy to
// it is still running.
func (s *copySink) read() string {
	return s.String()
}

// waitFor waits until the service holds want.
func (s *copySink) waitFor(t *testing.T, want, when string) {
	t.Helper()
	testwait.Until(t, when+" the service to hold "+want, func() (string, bool) {
		held := s.read()
		return held, strings.Contains(held, want)
	})
}

// joinedStandIn is one joined connection and nothing else of the proxy: the command's side,
// the side the proxy holds and closes, the copy to the service that httputil.ReverseProxy
// runs for a join, and the socket's own Close held until the row lets it go. The rows above
// drive the whole proxy because what they prove is what it decides; this one is about what a
// close does to the bytes in flight under it, which is decided by those two halves alone.
type joinedStandIn struct {
	command *tls.Conn     // the command's side, which writes the frames
	joined  *tls.Conn     // the side the watch's cut closes (cutCarried, cutJoined)
	cut     *cutConn      // the connection under that side's TLS, which the cut stops
	sink    *copySink     // the service the join copies the command's side to
	copied  chan struct{} // closed when that copy returns
	release func()        // lets the socket under joined close
}

// newJoinedStandIn builds that connection over a real TCP socket, since the frame written in
// the window has to sit somewhere the kernel holds it while the close is in the middle of it,
// which an in-memory pipe has nowhere to do.
func newJoinedStandIn(t *testing.T) *joinedStandIn {
	t.Helper()
	authority := newTestAuthority(t)
	certificate, err := authority.leaf(boundHost)
	if err != nil {
		t.Fatalf("the joined connection's certificate: %v", err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the joined connection: %v", err)
	}
	defer func() { _ = listener.Close() }()

	released := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(released) }) }
	t.Cleanup(release)

	type served struct {
		conn *tls.Conn
		cut  *cutConn
		err  error
	}
	serving := make(chan served, 1)
	go func() {
		raw, err := listener.Accept()
		if err != nil {
			serving <- served{err: err}
			return
		}
		cut := &cutConn{Conn: &blockedClose{Conn: raw, release: released}}
		joined := tls.Server(cut, &tls.Config{Certificates: []tls.Certificate{*certificate}})
		if err := joined.Handshake(); err != nil {
			serving <- served{err: err}
			return
		}
		serving <- served{conn: joined, cut: cut}
	}()

	trust := x509.NewCertPool()
	trust.AddCert(authority.Certificate())
	command, err := tls.Dial("tcp", listener.Addr().String(), &tls.Config{RootCAs: trust, ServerName: boundHost})
	if err != nil {
		t.Fatalf("dial the joined connection: %v", err)
	}
	t.Cleanup(func() { _ = command.Close() })
	answered := testwait.Receive(t, "the side the proxy holds to finish its handshake", serving)
	if answered.err != nil {
		t.Fatalf("the side the proxy holds: %v", answered.err)
	}

	join := &joinedStandIn{
		command: command,
		joined:  answered.conn,
		cut:     answered.cut,
		sink:    &copySink{},
		copied:  make(chan struct{}),
		release: release,
	}
	go func() {
		defer close(join.copied)
		_, _ = io.Copy(join.sink, join.joined)
	}()
	return join
}

// waitCopied waits for the copy to the service to return. After the cut that return is the
// row's own event, since the cut is what ends the copy and nothing is timed to make it
// happen; at the end of either half it says the copy is over, so what the service holds then
// is all it will ever hold.
func (j *joinedStandIn) waitCopied(t *testing.T, when string) {
	t.Helper()
	testwait.Receive(t, "the copy to the service to return "+when, j.copied)
}

// readEnd reads the command's side to the end of the stream, which is the close_notify the
// close wrote: the command is told the stream has ended, and the socket under it is still
// open while it is told, which is the window itself.
func (j *joinedStandIn) readEnd(t *testing.T) {
	t.Helper()
	if err := j.command.SetReadDeadline(readDeadline(t)); err != nil {
		t.Fatalf("set the command's read deadline: %v", err)
	}
	rest, err := io.ReadAll(j.command)
	if err != nil {
		t.Fatalf("read the command's side to the end of the stream: %v", err)
	}
	if len(rest) != 0 {
		t.Fatalf("the command read %q before the end of the stream; want nothing", rest)
	}
}

// TestTheCloseOfAJoinedConnectionCutsTheCommandsSideFirst: the connection the close ends is a
// *tls.Conn, and tls.Conn.Close writes close_notify first and closes the socket under it only
// after that write, which crypto/tls gives five seconds of its own. The command reads that
// close_notify as the end of the stream while the socket is still open and the join's copy of
// the command's side is still reading it, so a command that answers the end of a stream with
// one more frame - which is what a framed protocol does - has that frame carried to the
// service after the airlock decided the grant no longer carries the connection. cutJoined
// ends the reads of the command's side before the close, which shuts that window.
//
// The plain close is the row's negative control, and it belongs in it because it is what says
// the window is real: the late frame crosses it, so the cut above is what shut it rather than
// a window that had closed itself. The socket's own Close waits for the row to let it go, so
// the window is held open rather than raced for, and every wait is on an event another
// goroutine makes happen rather than on a sleep.
func TestTheCloseOfAJoinedConnectionCutsTheCommandsSideFirst(t *testing.T) {
	const (
		carried = "a frame while the grant carries this connection\n"
		late    = "a frame after the grant stopped carrying it\n"
	)
	for _, row := range []struct {
		name  string
		close func(*joinedStandIn)
		// crosses is whether the late frame reaches the service, which is what the
		// control shows and what the cut must not.
		crosses bool
	}{
		{"the cut before the close carries no frame written after it", func(j *joinedStandIn) { cutJoined(j.cut, j.joined) }, false},
		{"a plain close carries one, which is the window the cut shuts", func(j *joinedStandIn) { _ = j.joined.Close() }, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			join := newJoinedStandIn(t)
			if _, err := join.command.Write([]byte(carried)); err != nil {
				t.Fatalf("write the frame from before the close: %v", err)
			}
			join.sink.waitFor(t, carried, "before the close")

			go row.close(join)
			if row.crosses {
				join.readEnd(t)
			} else {
				join.waitCopied(t, "after the cut")
			}
			if _, err := join.command.Write([]byte(late)); err != nil {
				t.Fatalf("write the late frame: %v", err)
			}
			if row.crosses {
				join.sink.waitFor(t, late, "while the socket under the close was still open")
			}

			join.release()
			join.waitCopied(t, "after the socket under the close was let go")
			want := carried
			if row.crosses {
				want = carried + late
			}
			if got := join.sink.read(); got != want {
				t.Fatalf("the service read %q; want %q", got, want)
			}
		})
	}
}

// TestAJoinedConnectionIsClosedCarryingNoFrameWrittenAfterTheCut holds the cut's own window
// open over the whole proxy: serveBound, the hijack, and the join httputil.ReverseProxy runs,
// which is where the frame that must not cross would cross. The three
// TestAJoinedConnectionIsClosed rows before TestTheCloseOfAJoinedConnectionCutsTheCommandsSideFirst
// drive the same proxy but let the close finish, so the window between the close_notify the command
// reads as the end of the stream and the close of the socket under it is never held open:
// they read that the frames stop, which a connection whose socket has already gone also
// reads. The row below holds that socket open with a Close of its own, and makes the read
// deadline cutJoined sets the nothing it is for a read the poller has already found readable,
// so that what is left is the defect itself - one read of the command's side in flight when
// the grant stopped carrying the connection, and one frame written after the cut's close has
// reached the socket, which is after the command was sent close_notify whenever crypto/tls
// writes one. The cut decides that frame is carried nowhere, and the service reads only what
// crossed before it.
//
// The row waits for the close at the socket rather than for the command to read close_notify,
// since crypto/tls writes none when the cut comes while a write of the connection is in
// flight (heldConn): a loaded machine can still be returning from the write of the service's
// last answer then, and a row that waited for the alert sat out the whole wait. Its second
// case holds that write in flight, so the close with no close_notify is taken in every run
// whatever the machine's load, and in either case the command's side is read to its end once
// the socket is let go, which either close ends.
//
// Every wait here is for something another goroutine makes happen: a read parked on the
// socket, that read returning, the cut's close reaching the socket, the call's line being
// written, the service's answer returning, the command's side ending. Nothing is waited out.
func TestAJoinedConnectionIsClosedCarryingNoFrameWrittenAfterTheCut(t *testing.T) {
	const (
		carried = "a frame while the grant carries this connection"
		late    = "a frame after the grant stopped carrying it"
	)
	for _, row := range []struct {
		name string
		// inFlight holds the write of the service's answer to the carried frame in flight
		// until the cut's close has reached the socket.
		inFlight bool
	}{
		{"the cut as it comes", false},
		{"the cut while the write of the answer is in flight", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			released := make(chan struct{})
			release := sync.OnceFunc(func() { close(released) })

			wrap, held := firstHeld()
			r := newRig(t, Options{Clock: fakeClock()}, func(c net.Conn) net.Conn {
				return &blockedClose{Conn: c, release: released}
			}, wrap)
			t.Cleanup(release)

			stand, conn, reader := joinedThrough(t, r)
			socket := testwait.Receive(t, "the connection the proxy's listener accepted", held)
			if row.inFlight {
				socket.holdWrite()
			}
			frame(t, conn, reader, carried)

			reading := socket.waitReading(t)
			socket.arm()

			r.grants.refuseConnection(workerPlaceholder, requests.ErrGrantNotLive)
			r.watchTick(t)
			socket.waitClosing(t)
			if _, err := conn.Write([]byte(late + "\n")); err != nil {
				t.Fatalf("write the frame after the cut: %v", err)
			}
			socket.waitReturned(t, reading)
			release()
			waitClosed(t, conn, reader)

			r.logs.callsAtLeast(t, 1)
			stand.waitDone(t)
			if frames := stand.read(); !slices.Equal(frames, []string{carried}) {
				t.Fatalf("the service read %q; want only %q, the frame from before the grant stopped carrying the connection", frames, []string{carried})
			}
		})
	}
}
