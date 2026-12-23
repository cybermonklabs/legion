package main

// relay_socket.go is an edge listener's relay socket: GET /v1/sessions/{session}/relay, a
// WebSocket on which a session that holds no NATS connection of its own (an outside person's
// agent, reaching the edge over HTTPS) receives its relay frames and answers them while
// Dispatch's answer for its personal agent token is current.
//
// The wire is the subprotocol envoy-relay.v1, text frames of JSON (a frame the server sends past
// relaySocketWriteFragment comes as one message in fragments of that size, write):
//
//   - the client's {"op":"sub","sid":<int>,"subject":<s>} subscribes, on the sockets' own NATS
//     connection, the token-specific subject for the session. On the wire the client names
//     bus.DeliverSubject; any other subject is answered {"op":"err","sid":<int>,"code":"subject_not_granted"}, the agent
//     stream's included; a sub past relaySocketMaxSubscriptions (one) is answered that sid's err
//     subscription_limit and the socket stays open; a sub that succeeds is answered nothing;
//   - {"op":"unsub","sid":<int>} ends that subscription;
//   - {"op":"pub","subject":<s>,"data":<base64>} publishes data on s, which must be the receipt
//     subject of a frame this socket forwarded in the last relaySocketReplyWindow and data one of
//     the relay's reply words (received, progress, done, nak), a refusal's class that parses
//     (parseRelayRefusedClass) or a refusal summary that parses (parseRelayRefusalSummary), else
//     {"op":"err","code":"publish_not_granted"};
//   - the server's {"op":"msg","sid":…,"subject":…,"reply":…,"headers":{…},"data":<base64>} is
//     one relay frame, its headers always present as nats.Header in JSON (each name as NATS carries
//     it, case kept, to every one of its values in order), the relay's Envoy-Subject among them;
//   - {"op":"err","code":"bad_frame"}, then a close 1008 with reason bad_frame, answers a frame the
//     socket cannot read at all: not JSON, an unknown op, a sub or unsub naming no sid, or a sub
//     of a sid already held.
//
// The socket reads its frames one at a time on one reader and handles each whole before it reads
// the next: a sub's subscribe and the flush that makes the server hold it, a pub's publish and
// its flush. So the client's flush(), a WebSocket ping, is answered by gorilla/websocket's own
// ping handler on that reader only once every frame read before it is handled; nothing here
// installs another.
//
// A frame's receipt subject is the owning machine's, under its receipt family
// (natsgrant.EdgeRelayReplyPrefix; startSessionRelays in edge mode), which the edge's grant
// publishes for every machine and subscribes for its own: the socket takes a receipt under any
// machine's family (bus.RelayReplyPrefix), since it answers frames other machines own, so long as
// the receipt names the socket's own session (relayReceiptOf), and no reply inbox is answered from
// here. The connection probe (connection_probe.go) is never forwarded and never answered: the
// subscription itself is what keeps the session connected, and a probe costs its sender at most its
// one second. A message on the relay subject that is no relay frame of the session (its reply no
// receipt naming the session) is not forwarded either, and neither is a frame the edge's rule
// withholds (edgeFrameVerdict, edge_frames.go): one the relay's Envoy-Subject header and its
// envelope give no project of the token the socket was opened with, whatever published it. Such
// a frame is answered without a delivery receipt. A claimed too-large notice is checked against
// the stored original; an unverified notice is retried rather than acknowledged.
//
// The socket rechecks its bearer with Dispatch on the ping tick and stops using any answer at
// its deadline, even while Dispatch is unavailable.
// The socket's queue bounds what it holds for a client that reads slower than its
// frames come, at relaySocketPendingMsgs frames and relaySocketPendingBytes, what all of one
// caller's sockets on a replica hold together, at relaySocketCallerPendingBytes, and what all of a
// replica's sockets hold together, at relaySocketReplicaPendingBytes (relay_socket_queue.go); the
// frame that would pass any of them closes its socket 1013 slow_consumer. A replica holds at most
// relaySocketMaxPerCaller sockets of one caller, past which an upgrade is refused 429, and
// relaySocketMaxPerListener in all, past which it is refused 503.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/agenttoken"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	// relaySocketPattern is the socket's route, one segment the session.
	relaySocketPattern = "/v1/sessions/{session}/relay"
	// relaySubprotocol is the one subprotocol the socket speaks; an upgrade that offers none of
	// it is refused 400.
	relaySubprotocol = "envoy-relay.v1"
	// Check well before AnswerLife so an unanswered recheck can be retried before expiry.
	relaySocketCheckDefault = 20 * time.Second
	// relaySocketReadLimit is the largest frame a client may send; a larger one closes the socket
	// 1009, which gorilla/websocket writes.
	relaySocketReadLimit = 1 << 20
	// relaySocketMaxPerSession is how many sockets one session may hold open on one replica; the
	// next is refused 429.
	relaySocketMaxPerSession = 4
	// relaySocketMaxPerCaller is how many sockets one caller - a person, or the service a token
	// that names no person is - may hold open on one replica, over all of its sessions; the next is
	// refused 429. One person trading many tokens, each for a session of its own, so cannot take
	// every place of a replica (relaySocketMaxPerListener) from everyone else.
	relaySocketMaxPerCaller = 16
	// relaySocketMaxPerListener is how many sockets one replica holds open, of every session; the
	// next is refused 503, on which its client opens it on another replica.
	relaySocketMaxPerListener = 256
	// relaySocketMaxSubscriptions is how many subscriptions one socket may hold. A socket has one
	// subject to subscribe, so a client needs one; a second would multiply every frame.
	relaySocketMaxSubscriptions = 1
	// relaySocketPendingMsgs and relaySocketPendingBytes bound what one socket holds for its
	// client: the frames it took from its subscription and has not yet written, the one being
	// written included. The frame that would pass either closes the socket 1013 slow_consumer,
	// and each frame it held is sent again by its owning relay, which hears no receipt for it. The
	// owning relay holds at most relayEdgeInFlight of a session's frames in flight, so a client
	// that reads promptly never comes near them: twice that many frames (a redelivery beside the
	// frames it replaces), and that many frames of relayFrameMaxBytes, which leaves no such room
	// for frames near that size. A socket alone may so hold 16 MiB; what all of a replica's
	// sockets hold together is bounded by relaySocketReplicaPendingBytes, not by their number.
	relaySocketPendingMsgs  = 2 * relayEdgeInFlight
	relaySocketPendingBytes = relayEdgeInFlight * relayFrameMaxBytes
	// relaySocketReplicaPendingBytes bounds what all of one replica's sockets hold for their
	// clients together, the replica's count (relaySockets.buffered) of the bytes each socket took
	// and has not yet written: 256 MiB, a quarter of the listener container's default 1Gi
	// (infra/gcp, defaultClusteredHubListenerMemory), whoever opened the sockets. The frame that
	// would take the count past it closes its socket 1013 slow_consumer. Beside it, each socket
	// remembers at most relaySocketMaxReplies receipt subjects of about 150 bytes each, about
	// 150 KiB a socket and 38 MiB for relaySocketMaxPerListener of them, which the count does not
	// hold.
	relaySocketReplicaPendingBytes = 256 << 20
	// relaySocketCallerPendingBytes bounds what one caller's sockets on a replica hold for their
	// clients together (relayCaller.buffered): a quarter of the replica's budget, 64 MiB, so one
	// person's many slow sockets fill at most that share of it, and no one caller alone closes
	// other callers' sockets by filling it. The frame that would take a caller past it closes its
	// socket 1013 slow_consumer.
	relaySocketCallerPendingBytes = relaySocketReplicaPendingBytes / 4
	// relayFrameMaxBytes is the largest message the hub carries (nats-server's max_payload, 1 MiB),
	// and so the largest relay frame. A stored message is republished to a session with headers of
	// the relay's own, so the GitHub route stores an envelope that carries GitHub's body whole only
	// below the max payload less contracts.GithubBodyHeadroom, and its marker above.
	relayFrameMaxBytes = 1 << 20
	// relaySocketReplyWindow is how long a forwarded frame's receipt subject may be published on.
	relaySocketReplyWindow = 10 * time.Minute
	// relaySocketMaxReplies bounds the receipt subjects one socket remembers; past it the oldest
	// is forgotten first, and a receipt of a frame it forgot is refused publish_not_granted, on
	// which the owning relay sends the frame again. 1024 is 64 times the frames the owning relay
	// holds in flight for the session (relayEdgeInFlight).
	relaySocketMaxReplies = 1 << 10
	// relaySocketWriteWait bounds one write to the client, a frame or a control frame.
	relaySocketWriteWait = 10 * time.Second
	// relaySocketWriteFragment is the size of the fragments a data frame goes out in: the
	// upgrader's write buffer, and the most write hands gorilla/websocket at once, so gorilla sends
	// each frame as fragments of this size and takes its connection's write lock for one fragment
	// at a time. A close or a ping (WriteControl) waits for that lock, so it waits for one fragment,
	// not the whole frame. gorilla writes a piece past twice its buffer as one fragment under the
	// lock: a close behind a frame of 1 MiB (about 1.4 MB of JSON) would wait past
	// relaySocketCloseGrace for a client that reads slower than 1.4 MB a second, and be lost.
	relaySocketWriteFragment = 4 << 10
	// relaySocketFlushWait bounds the flush that makes the server hold a sub, an unsub or a pub.
	relaySocketFlushWait = 5 * time.Second
	// relaySocketCheckWait bounds the Dispatch read and the binding refresh together.
	relaySocketCheckWait = 10 * time.Second
	// relaySocketCloseGrace is how long a socket the server closed waits for its close frame to be
	// written and its client's answer before it drops the connection, so the close frame is read
	// before the connection ends.
	relaySocketCloseGrace = time.Second
	// relaySocketPongFloor is the least the reader waits for a frame or a pong before it takes
	// the client for gone, whatever relaySocketCheckEvery a test gives it.
	relaySocketPongFloor = 10 * time.Second
)

// A refused credential and an unanswered check have different retry behavior on the wire.
const (
	relaySocketCloseRefused = 4403

	relaySocketReasonRefused         = "credential_refused"
	relaySocketReasonMembershipHeld  = "membership_held"
	relaySocketReasonDeadlinePassed  = "deadline_passed"
	relaySocketReasonUnanswered      = "agent_token_unanswered"
	relaySocketReasonNATSUnavailable = "nats_unavailable"
	relaySocketReasonSlowConsumer    = "slow_consumer"
	relaySocketReasonStopping        = "listener_stopping"
	relaySocketReasonTextOnly        = "text_frames_only"
)

// The codes of the err frame.
const (
	relayErrSubjectNotGranted = "subject_not_granted"
	relayErrPublishNotGranted = "publish_not_granted"
	relayErrBadFrame          = "bad_frame"
	relayErrSubscriptionLimit = "subscription_limit"
)

// relaySocketCheckBuild is a test build's check interval, as time.ParseDuration reads it, which a
// test that runs the listener's binary sets with -ldflags "-X main.relaySocketCheckBuild=1s" so a
// socket's token is asked about again within a second (relay_socket_live_test.go). It is empty in
// every other build, whose sockets check every relaySocketCheckDefault.
var relaySocketCheckBuild string

// relaySocketCheckInterval is relaySocketCheckBuild when a build set it, and relaySocketCheckDefault
// otherwise. A build that set it to anything but a positive duration is a broken build, and stops.
func relaySocketCheckInterval() time.Duration {
	return listenerBuildDuration("relaySocketCheckBuild", relaySocketCheckBuild, relaySocketCheckDefault)
}

// relaySockets is an edge listener's relay sockets: the route that opens them and every one this
// replica holds open, so a stop closes each with 1012. Its client is a NATS connection of the
// sockets' own, so a socket's slow consumer, which nats.go records as its connection's last error,
// never reaches the listener's main connection, whose publishes read that error.
type relaySockets struct {
	client             *bus.Client
	tokens             *agenttoken.Admission
	deliveryBroker     *deliveryBroker
	deliveryPrivacy    *listenerPrivacy
	sessions           *session.SessionRegistry
	logger             *logging.Logger
	upgrader           websocket.Upgrader
	bindingRecheckSent bus.Sent
	// relaySocketCheckEvery bounds how often a socket pings and rechecks its bearer.
	relaySocketCheckEvery time.Duration
	// closeGrace is how long a socket the server closed waits for its close frame to be written
	// and its client's answer before it drops the connection: relaySocketCloseGrace, which only a
	// test raises, so a row can read the order of a close and a data frame on the wire with no
	// deadline deciding it.
	closeGrace time.Duration
	// writeWait bounds one data frame's write and one ping's: relaySocketWriteWait, which only a
	// test raises, so a row that holds its client's reads decides nothing by this deadline.
	writeWait time.Duration
	// maxSockets is how many sockets the replica holds open (relaySocketMaxPerListener),
	// pendingMsgs and pendingBytes what one socket holds for its client
	// (relaySocketPendingMsgs, relaySocketPendingBytes), budget what all of them hold together
	// (relaySocketReplicaPendingBytes), and callerBudget what one caller's hold together
	// (relaySocketCallerPendingBytes); only a test changes them.
	maxSockets                int
	pendingMsgs, pendingBytes int
	budget, callerBudget      int64
	// buffered is the bytes every socket of the replica holds for its client, which budget
	// bounds (relaySocket.enqueue).
	buffered atomic.Int64
	// now is the clock used for the Dispatch answer's deadline.
	now func() time.Time

	mu   sync.Mutex
	open map[string]map[*relaySocket]struct{}
	// callers is each caller holding a socket open, by relayCallerKey.
	callers map[string]*relayCaller
	count   int
	stopped bool
}

func newRelaySockets(client *bus.Client, tokens *agenttoken.Admission, sessions *session.SessionRegistry, logger *logging.Logger) *relaySockets {
	return &relaySockets{
		client:   client,
		tokens:   tokens,
		sessions: sessions,
		logger:   logger,
		upgrader: websocket.Upgrader{
			Subprotocols:     []string{relaySubprotocol},
			HandshakeTimeout: relaySocketWriteWait,
			WriteBufferSize:  relaySocketWriteFragment,
			// CheckOrigin is gorilla's own: an upgrade that carries no Origin, as a client
			// outside a browser sends none, or an Origin of the request's own host is taken, and
			// any other Origin refused 403.
		},
		relaySocketCheckEvery: relaySocketCheckInterval(),
		closeGrace:            relaySocketCloseGrace,
		writeWait:             relaySocketWriteWait,
		maxSockets:            relaySocketMaxPerListener,
		pendingMsgs:           relaySocketPendingMsgs,
		pendingBytes:          relaySocketPendingBytes,
		budget:                relaySocketReplicaPendingBytes,
		callerBudget:          relaySocketCallerPendingBytes,
		now:                   time.Now,
		open:                  map[string]map[*relaySocket]struct{}{},
		callers:               map[string]*relayCaller{},
	}
}

// relaySocketRoute is the handler of relaySocketPattern: the sockets' own on an edge listener, and
// on every other listener a 404.
func relaySocketRoute(sockets *relaySockets) http.Handler {
	if sockets == nil {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			writeJSONError(w, http.StatusNotFound, "not found")
		})
	}
	return http.HandlerFunc(sockets.serve)
}

// The upgrade may precede registration, but it must not use a session already bound to
// another token. Its session ID will be a NATS subject token.
func (s *relaySockets) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	session := r.PathValue("session")
	if !natsgrant.SessionToken(session) {
		writeJSONError(w, http.StatusBadRequest, "the session is not one NATS subject token: it holds a '.', '*', '>', whitespace or a control character")
		return
	}
	caller, ok := agentCallerOf(r)
	if !ok {
		refuseEdge(http.StatusUnauthorized, "agent_token_required", "this listener requires a Dispatch personal agent token").write(w)
		return
	}
	if err := s.checkBinding(r.Context(), session, caller, false); err != nil {
		writeSocketBindingError(w, err)
		return
	}
	var deliveryRegistration *oauthwire.DeliveryRegistration
	registration := r.URL.Query().Get("registration_id")
	if (s.deliveryPrivacy != nil) != (registration != "") {
		writeDeliveryBrokerError(w, errDeliveryNotVerified)
		return
	}
	if registration != "" {
		if !deliveryUUID(registration) {
			writeDeliveryBrokerError(w, errDeliveryNotVerified)
			return
		}
		if err := reconfirmEdgeBinding(r.Context(), s.sessions, session, caller); err != nil {
			writeSocketBindingError(w, err)
			return
		}
		input, _ := deliveryRequest(r, session, registration, "check")
		prepared, err := s.deliveryBroker.request(r.Context(), input)
		if err != nil {
			writeDeliveryBrokerError(w, err)
			return
		}
		deliveryRegistration = &prepared
	}
	if !slices.Contains(websocket.Subprotocols(r), relaySubprotocol) {
		writeJSONError(w, http.StatusBadRequest, "the relay socket speaks the subprotocol "+relaySubprotocol)
		return
	}
	raw, _ := strings.CutPrefix(r.Header.Get("Authorization"), bearerPrefix)
	socket := &relaySocket{
		sockets:  s,
		session:  session,
		deliveryRegistration: deliveryRegistration,
		admitted: caller,
		raw:      raw,
		subs:     map[int64]*nats.Subscription{},
		replies:  map[string]time.Time{},
		done:     make(chan struct{}),
		pumped:   make(chan struct{}),
		wake:     make(chan struct{}, 1),
	}
	socket.validUntil.Store(agenttoken.AnswerEnds(caller.AskedAt).UnixMilli())
	if status, refusal := s.admit(socket); status != 0 {
		writeJSONError(w, status, refusal)
		return
	}
	defer s.release(socket)
	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		// Upgrade has answered the request itself.
		return
	}
	if !s.attach(socket, conn) {
		// The listener began to stop during the upgrade.
		_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseServiceRestart, relaySocketReasonStopping), time.Now().Add(relaySocketWriteWait))
		_ = conn.Close()
		return
	}
	s.logger.Info("listener: relay socket opened", slog.String("session_id", session))
	socket.read()
}

// attach gives socket the connection its upgrade made, unless the listener began to stop
// meanwhile. stop ends only the sockets attached, under the same lock, so it never reaches one
// without its connection.
func (s *relaySockets) attach(socket *relaySocket, conn *websocket.Conn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return false
	}
	socket.conn = conn
	return true
}

// stop closes every open socket with 1012, so each client opens it again at once on another
// replica, refuses every upgrade after it 503, and then closes the sockets' own NATS connection.
// It waits for each close frame to be written or its connection to be dropped (end).
// Each socket's close-write grace starts after its unsubscribes, drop and logging.
// It is safe to call more than once.
func (s *relaySockets) stop() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.stopped = true
	var open []*relaySocket
	for _, held := range s.open {
		for socket := range held {
			if socket.conn != nil {
				open = append(open, socket)
			}
		}
	}
	s.mu.Unlock()
	var ends sync.WaitGroup
	for _, socket := range open {
		ends.Go(func() { socket.end(websocket.CloseServiceRestart, relaySocketReasonStopping) })
	}
	ends.Wait()
	s.client.Close()
}

// relaySocket is one open socket.
type relaySocket struct {
	sockets    *relaySockets
	conn       *websocket.Conn
	session    string
	deliveryRegistration *oauthwire.DeliveryRegistration
	admitted   agenttoken.Caller
	caller     *relayCaller
	raw        string
	validUntil atomic.Int64
	scopeWrite atomic.Uint32

	// writeMu orders the data frames written to the client, which gorilla/websocket takes from
	// one writer at a time: the reader's err frames and the pump's msg frames. ended is
	// set once, by end, which takes no lock a data write holds: a write blocked on a client that
	// reads nothing holds writeMu for up to relaySocketWriteWait.
	writeMu sync.Mutex
	ended   atomic.Bool
	// pinging is set while a ping is being written, off the watch's goroutine.
	pinging atomic.Bool

	subsMu sync.Mutex
	subs   map[int64]*nats.Subscription

	// queueMu guards queue, the frames the socket took from its subscription and has not yet
	// begun to write, oldest first, and heldMsgs and heldBytes, what it holds for its client: the
	// queue and the frame the pump is writing. enqueue adds to them, and to its caller's count and
	// the replica's (relayCaller.buffered, relaySockets.buffered), and settle alone takes from all
	// of them, for the pump's frame and for the queue end drops. wake tells the pump the queue
	// holds a frame.
	queueMu   sync.Mutex
	queue     []queuedFrame
	heldMsgs  int
	heldBytes int
	wake      chan struct{}

	// repliesMu guards replies, the receipt subjects of the frames forwarded in the last
	// relaySocketReplyWindow, by when each was forwarded, and replyOrder, the same in the order
	// they were, oldest first, which the prune walks.
	repliesMu  sync.Mutex
	replies    map[string]time.Time
	replyOrder []forwardedReply
	// strayLogged is set once this socket has logged a message on its relay subject that was no
	// relay frame.
	strayLogged atomic.Bool
	// noticeHolds counts unverified notices until the socket verifies one.
	noticeHolds atomic.Int64

	endOnce sync.Once
	done    chan struct{}
	// pumped is closed once the pump has returned, after its last settle.
	pumped chan struct{}
}

// forwardedReply is one receipt subject and when its frame was forwarded.
type forwardedReply struct {
	subject string
	at      time.Time
}

// relayClientFrame is a frame the client sends.
type relayClientFrame struct {
	Op      string `json:"op"`
	SID     *int64 `json:"sid"`
	Subject string `json:"subject"`
	Data    []byte `json:"data"`
}

// relayMsgFrame is one relay frame, forwarded.
type relayMsgFrame struct {
	Op      string      `json:"op"`
	SID     int64       `json:"sid"`
	Subject string      `json:"subject"`
	Reply   string      `json:"reply"`
	Headers nats.Header `json:"headers"`
	Data    string      `json:"data"`
}

// relayErrFrame is the answer to a frame the socket did not take.
type relayErrFrame struct {
	Op   string `json:"op"`
	SID  *int64 `json:"sid,omitempty"`
	Code string `json:"code"`
}

// pongWait is how long the reader waits for any frame or pong before it takes the client for gone:
// three pings' worth, so one late pong closes nothing, and never under relaySocketPongFloor.
func (s *relaySockets) pongWait() time.Duration {
	return max(3*s.relaySocketCheckEvery, relaySocketPongFloor)
}

// read is the socket's one reader: it handles each frame whole before it reads the next, and
// returns once the connection ends and the pump has returned, so the socket's place is given back
// (serve's release) only after its pump has given back the last frame it held (settle).
func (socket *relaySocket) read() {
	conn := socket.conn
	conn.SetReadLimit(relaySocketReadLimit)
	extend := func() { _ = conn.SetReadDeadline(time.Now().Add(socket.sockets.pongWait())) }
	extend()
	conn.SetPongHandler(func(string) error {
		extend()
		return nil
	})
	go socket.watch()
	go socket.pump()
	for {
		kind, data, err := conn.ReadMessage()
		if err != nil {
			// The client's close frame, which gorilla answers, a frame past the read limit, which
			// gorilla answers 1009, or a connection that ended: the socket ends with nothing more
			// to write, and the connection is dropped now. When the listener closed the socket
			// itself, end already ran and left the connection to its grace (relaySocketCloseGrace)
			// for this answer; the answer is in, so the client is not kept waiting out the rest of
			// that grace for its connection's end, which a client that reopens on it waits for.
			// The closed connection fails a write the pump is in at once, and end has closed done,
			// so the pump returns promptly.
			socket.end(0, "")
			_ = conn.Close()
			<-socket.pumped
			return
		}
		extend()
		if kind != websocket.TextMessage {
			socket.end(websocket.CloseUnsupportedData, relaySocketReasonTextOnly)
			continue
		}
		socket.handle(data)
	}
}

// handle takes one client frame.
func (socket *relaySocket) handle(data []byte) {
	select {
	case <-socket.done:
		// The socket has ended; a frame its client sent before the close is not taken.
		return
	default:
	}
	var frame relayClientFrame
	if err := json.Unmarshal(data, &frame); err != nil {
		socket.badFrame(nil)
		return
	}
	switch frame.Op {
	case "sub":
		socket.subscribe(frame)
	case "unsub":
		socket.unsubscribe(frame)
	case "pub":
		socket.publish(frame)
	default:
		socket.badFrame(frame.SID)
	}
}

// badFrame answers a frame the socket cannot read as the wire's - one that is not JSON, of an
// unknown op, a sub or unsub naming no sid, or a sub of a sid the socket already holds - with the
// err frame bad_frame, under sid when it named one, and closes the socket 1008 with that reason:
// its client speaks something else, and nothing it sends next can be read either.
func (socket *relaySocket) badFrame(sid *int64) {
	socket.refuse(sid, relayErrBadFrame)
	socket.end(websocket.ClosePolicyViolation, relayErrBadFrame)
}

// subscribe takes a sub: the socket's own relay subject alone, subscribed on the sockets'
// connection and flushed before the reader reads on.
func (socket *relaySocket) subscribe(frame relayClientFrame) {
	if frame.SID == nil {
		socket.badFrame(nil)
		return
	}
	sid := *frame.SID
	var visible string
	if socket.deliveryRegistration != nil {
		visible = socket.deliveryRegistration.Subject
	}
	subject := visible
	if visible == "" {
		visible = bus.DeliverSubject(socket.session)
		var err error
		subject, err = bus.EdgeDeliverSubject(socket.admitted.TokenID, socket.session)
		if err != nil {
			socket.refuse(frame.SID, relayErrSubjectNotGranted)
			return
		}
	}
	if frame.Subject != visible {
		socket.refuse(frame.SID, relayErrSubjectNotGranted)
		return
	}
	socket.subsMu.Lock()
	_, held := socket.subs[sid]
	full := len(socket.subs) >= relaySocketMaxSubscriptions
	socket.subsMu.Unlock()
	switch {
	case held:
		socket.badFrame(frame.SID)
		return
	case full:
		// The socket stays open: its subscriptions up to the bound go on.
		socket.refuse(frame.SID, relayErrSubscriptionLimit)
		return
	}
	conn := socket.sockets.client.Connection()
	sub, err := conn.Subscribe(subject, func(msg *nats.Msg) { socket.forward(sid, msg) })
	if err != nil {
		socket.endNATS("subscribe", err)
		return
	}
	// nats.go's own buffer, ahead of forward, is capped at the socket's limits; a frame it drops
	// there the owning relay sends again, since it hears no receipt for it.
	if err := sub.SetPendingLimits(socket.sockets.pendingMsgs, socket.sockets.pendingBytes); err != nil {
		_ = sub.Unsubscribe()
		socket.endNATS("bound a subscription's pending frames", err)
		return
	}
	if err := conn.FlushTimeout(relaySocketFlushWait); err != nil {
		_ = sub.Unsubscribe()
		socket.endNATS("flush a subscribe", err)
		return
	}
	socket.subsMu.Lock()
	defer socket.subsMu.Unlock()
	if socket.subs == nil {
		// The socket ended while the subscribe was in flight.
		_ = sub.Unsubscribe()
		return
	}
	socket.subs[sid] = sub
}

// unsubscribe takes an unsub: the subscription of that sid ends, and the flush that makes the
// server drop it comes before the reader reads on. A sid the socket does not hold is nothing.
func (socket *relaySocket) unsubscribe(frame relayClientFrame) {
	if frame.SID == nil {
		socket.badFrame(nil)
		return
	}
	socket.subsMu.Lock()
	sub := socket.subs[*frame.SID]
	delete(socket.subs, *frame.SID)
	socket.subsMu.Unlock()
	if sub == nil {
		return
	}
	_ = sub.Unsubscribe()
	if err := socket.sockets.client.Connection().FlushTimeout(relaySocketFlushWait); err != nil {
		socket.endNATS("flush an unsubscribe", err)
	}
}

// publish takes a pub: a receipt of a frame this socket forwarded, whose body is one of the
// relay's reply words (relayReplyReceived, Progress, Done, Nak), a refusal's class that parses
// (parseRelayRefusedClass) or a refusal summary that parses (parseRelayRefusalSummary), the
// replies the relay reads and no other, published on the sockets' connection and flushed before
// the reader reads on. A pub of another subject or another body is refused publish_not_granted, so
// a client publishes nothing but receipts.
func (socket *relaySocket) publish(frame relayClientFrame) {
	if !socket.liveAnswer() || !socket.forwarded(frame.Subject) || !relayReceiptBody(frame.Data) {
		socket.refuse(nil, relayErrPublishNotGranted)
		return
	}
	conn := socket.sockets.client.Connection()
	if err := conn.Publish(frame.Subject, frame.Data); err != nil {
		socket.endNATS("publish a receipt", err)
		return
	}
	if err := conn.FlushTimeout(relaySocketFlushWait); err != nil {
		socket.endNATS("flush a receipt", err)
	}
}

// relayReceiptBody reports whether data is one of the replies the owning relay reads (onReply),
// read as onReply reads it: a reply word, or a refusal summary or a refusal's class by the same
// parse.
func relayReceiptBody(data []byte) bool {
	switch string(bytes.TrimSpace(data)) {
	case relayReplyReceived, relayReplyProgress, relayReplyDone, relayReplyNak:
		return true
	}
	if _, summary := parseRelayRefusalSummary(data); summary {
		return true
	}
	_, class := parseRelayRefusedClass(data)
	return class
}

// forward takes one message of a subscription, on the subscription's own goroutine: a relay frame
// of the socket's session alone, never the connection probe, is held for the client (enqueue),
// whose queue is the bound on what the socket holds, and the pump writes it.
func (socket *relaySocket) forward(sid int64, msg *nats.Msg) {
	if _, probe := msg.Header[bus.ConnectionProbeHeader]; probe {
		if socket.deliveryRegistration != nil && len(msg.Data) == 0 && socket.liveAnswer() &&
			relayReceiptOf(msg.Reply, socket.receiptSession()) {
			_ = socket.sockets.client.Connection().Publish(msg.Reply, []byte("done"))
		}
		return
	}
	if !relayReceiptOf(msg.Reply, socket.receiptSession()) {
		socket.stray(msg)
		return
	}
	if !socket.liveAnswer() {
		return
	}
	subject := msg.Header.Get(bus.RelayHeaderSubject)
	verdict, cause := socket.frameVerdict(subject, msg)
	if !socket.liveAnswer() {
		return
	}
	if verdict.action != framePass {
		socket.withhold(msg, subject, verdict, cause)
		return
	}
	socket.enqueue(sid, msg)
}

func (socket *relaySocket) receiptSession() string {
	if socket.deliveryRegistration != nil {
		return bus.RegistrationConsumerKey(socket.deliveryRegistration.ID)
	}
	return socket.session
}

// withhold answers a frame the edge's rule withholds on its receipt subject, and logs it. A frame
// that carries a retention gap, or a notice that cannot be verified, is retried.
// Other withheld frames settle without a receipt to the sender.
func (socket *relaySocket) withhold(msg *nats.Msg, subject string, verdict frameVerdict, cause error) {
	answer := relayReplyDone
	if verdict.action == frameHold || msg.Header.Get(bus.RelayHeaderGap) == "true" {
		answer = relayReplyNak
	}
	if verdict.action == frameHold {
		socket.logNoticeHold(msg, subject, verdict.reason, answer, cause)
	} else {
		socket.sockets.logger.Info("listener: the relay socket withheld a frame from its session",
			slog.String("session_id", socket.session), slog.String("subject", subject), slog.String("reason", verdict.reason), slog.String("answer", answer))
	}
	reply := nats.NewMsg(msg.Reply)
	reply.Data = []byte(answer)
	if answer == relayReplyDone {
		reply.Header.Set(relayHeaderWithheld, "true")
	}
	if err := socket.sockets.client.Connection().PublishMsg(reply); err != nil {
		socket.sockets.logger.Warn("listener: the relay socket could not answer a frame it withheld; the relay sends it again",
			slog.String("session_id", socket.session), slog.String("error", bus.Reconnecting(err).Error()))
	}
}

// relayReceiptOf reports whether reply is the receipt subject of a relay frame of session: under
// the receipt family (bus.RelayReplyPrefix), the owning machine's id, its relay's nuid, the session
// and a token, as an edge relay names it (natsgrant.EdgeRelayReplyPrefix, bus.SessionReplySubject),
// each one subject token. So the client of one session is handed no other session's receipt to
// publish, whoever put a frame on its relay subject.
func relayReceiptOf(reply, session string) bool {
	rest, ok := strings.CutPrefix(reply, bus.RelayReplyPrefix)
	if !ok {
		return false
	}
	tokens := strings.Split(rest, ".")
	return len(tokens) == 4 && !slices.Contains(tokens, "") && tokens[2] == session
}

// endSlowConsumer ends the socket 1013 slow_consumer, for why: its client opens it again after 5 s,
// and the owning relay sends the frames the socket held again, since it heard no receipt for them.
func (socket *relaySocket) endSlowConsumer(why string) {
	held, bytes := socket.held()
	socket.sockets.logger.Warn("listener: the relay socket's client reads its frames slower than they come; it is closed",
		slog.String("session_id", socket.session), slog.String("why", why),
		slog.Int("held_frames", held), slog.Int("held_bytes", bytes),
		slog.Int64("caller_held_bytes", socket.caller.buffered.Load()), slog.Int64("replica_held_bytes", socket.sockets.buffered.Load()))
	socket.end(websocket.CloseTryAgainLater, relaySocketReasonSlowConsumer)
}

// stray logs, once a socket, a message on the relay subject that is no relay frame of the
// socket's session: one whose reply is no receipt naming the session (relayReceiptOf), which this
// socket publishes no answer to.
func (socket *relaySocket) stray(msg *nats.Msg) {
	if !socket.strayLogged.Swap(true) {
		socket.sockets.logger.Warn("listener: the relay socket passed over a message on its relay subject whose reply is no receipt of its session",
			slog.String("session_id", socket.session), slog.String("reply", msg.Reply))
	}
}

// remember records reply as a receipt subject the client may publish on, and forgets the ones
// older than relaySocketReplyWindow.
func (socket *relaySocket) remember(reply string) {
	now := socket.sockets.now()
	socket.repliesMu.Lock()
	defer socket.repliesMu.Unlock()
	socket.replies[reply] = now
	socket.replyOrder = append(socket.replyOrder, forwardedReply{subject: reply, at: now})
	for len(socket.replyOrder) > 0 {
		oldest := socket.replyOrder[0]
		if now.Sub(oldest.at) <= relaySocketReplyWindow && len(socket.replyOrder) <= relaySocketMaxReplies {
			break
		}
		if socket.replies[oldest.subject].Equal(oldest.at) {
			delete(socket.replies, oldest.subject)
		}
		socket.replyOrder = socket.replyOrder[1:]
	}
}

// forwarded reports whether subject is the receipt subject of a frame this socket forwarded in the
// last relaySocketReplyWindow.
func (socket *relaySocket) forwarded(subject string) bool {
	socket.repliesMu.Lock()
	defer socket.repliesMu.Unlock()
	at, ok := socket.replies[subject]
	return ok && socket.sockets.now().Sub(at) <= relaySocketReplyWindow
}

// errRelaySocketEnded is a write to a socket that has ended.
var errRelaySocketEnded = errors.New("the relay socket has ended")

const (
	relayScopeOpen uint32 = iota
	relayScopeFinishing
	relayScopeRefused
)

func (socket *relaySocket) refuseScope() {
	// If the writer has started sending the final fragment, a close frame would
	// wait behind it. Only closing the transport can interrupt that write.
	if socket.scopeWrite.Swap(relayScopeRefused) == relayScopeFinishing {
		_ = socket.conn.Close()
	}
	socket.validUntil.Store(0)
}

// write writes one data frame to the client (writeFragments). A write that ends because the
// socket ended under it (end wrote its close frame first, or dropped the connection) is
// errRelaySocketEnded too.
func (socket *relaySocket) write(frame any) error {
	socket.writeMu.Lock()
	defer socket.writeMu.Unlock()
	return socket.writeLocked(frame)
}

func (socket *relaySocket) writeLocked(frame any) error {
	if socket.ended.Load() || socket.scopeWrite.Load() == relayScopeRefused {
		return errRelaySocketEnded
	}
	wait := socket.sockets.writeWait
	_, delivery := frame.(relayMsgFrame)
	if delivery {
		remaining := socket.answerRemaining()
		if remaining <= 0 {
			return errRelaySocketEnded
		}
		wait = min(wait, remaining)
	}
	if err := socket.conn.SetWriteDeadline(time.Now().Add(wait)); err != nil {
		return err
	}
	if err := socket.writeFragments(frame, delivery); err != nil {
		if socket.ended.Load() || socket.scopeWrite.Load() == relayScopeRefused {
			return errRelaySocketEnded
		}
		return err
	}
	return nil
}

// writeFragments sends one text message in pieces so a control frame can go
// between fragments. Only the holder of writeMu may use the Gorilla data writer.
func (socket *relaySocket) writeFragments(frame any, delivery bool) error {
	conn := socket.conn
	w, err := conn.NextWriter(websocket.TextMessage)
	if err != nil {
		return err
	}
	pieces := fragments{w: w}
	if delivery {
		pieces.scopeWrite = &socket.scopeWrite
	}
	err = json.NewEncoder(pieces).Encode(frame)
	if delivery {
		if !socket.scopeWrite.CompareAndSwap(relayScopeOpen, relayScopeFinishing) {
			// Close would send the final fragment. No later data writer may
			// open a new message either: NextWriter closes this one first.
			return errRelaySocketEnded
		}
	}
	if closeErr := w.Close(); err == nil {
		err = closeErr
	}
	if delivery {
		socket.scopeWrite.CompareAndSwap(relayScopeFinishing, relayScopeOpen)
	}
	return err
}

// fragments hands w what it is given in pieces of at most relaySocketWriteFragment bytes, which
// gorilla/websocket's message writer copies into its buffer of that size and sends as fragments.
type fragments struct {
	w          io.Writer
	scopeWrite *atomic.Uint32
}

func (f fragments) Write(p []byte) (int, error) {
	written := 0
	for written < len(p) {
		if f.scopeWrite != nil && f.scopeWrite.Load() == relayScopeRefused {
			return written, errRelaySocketEnded
		}
		n, err := f.w.Write(p[written:min(len(p), written+relaySocketWriteFragment)])
		written += n
		if err != nil {
			return written, err
		}
	}
	return written, nil
}

// refuse answers a frame the socket did not take, under sid when it named one.
func (socket *relaySocket) refuse(sid *int64, code string) {
	if err := socket.write(relayErrFrame{Op: "err", SID: sid, Code: code}); err != nil && !errors.Is(err, errRelaySocketEnded) {
		socket.end(0, "")
	}
}

// endNATS ends the socket 1013 over a NATS call that did not complete, which says nothing about
// the session: its client opens it again after 5 s, on whichever replica answers. The sockets'
// connection keeps no reconnect buffer (bus.Connect), so nats.go refuses a publish at once while
// it reconnects, and the line names that refusal as the reconnect it is (bus.Reconnecting).
func (socket *relaySocket) endNATS(step string, err error) {
	socket.sockets.logger.Warn("listener: the relay socket could not reach NATS; it is closed",
		slog.String("session_id", socket.session), slog.String("step", step), slog.String("error", bus.Reconnecting(err).Error()))
	socket.end(websocket.CloseTryAgainLater, relaySocketReasonNATSUnavailable)
}

// end ends the socket once: it forwards nothing more, drops every subscription and the frames it
// held and had not begun to write (drop; the pump settles the one it is writing once its write
// returns).
// With code 0 - a read or a write that failed - it then drops the connection. Otherwise, after the
// unsubscribes, drop and logging, the close frame's write and the client's answer share
// relaySockets.closeGrace from then, whatever the client reads.
func (socket *relaySocket) end(code int, reason string) {
	socket.endOnce.Do(func() {
		socket.ended.Store(true)
		socket.subsMu.Lock()
		subs := socket.subs
		socket.subs = nil
		socket.subsMu.Unlock()
		for _, sub := range subs {
			_ = sub.Unsubscribe()
		}
		socket.drop()
		close(socket.done)
		if code == 0 {
			// Nothing more is written to a connection whose read or write failed.
			_ = socket.conn.Close()
			return
		}
		socket.sockets.logger.Info("listener: relay socket closed",
			slog.String("session_id", socket.session), slog.Int("code", code), slog.String("reason", reason))
		// No data writer's lock is taken, since a data frame blocked on a client that reads
		// nothing holds it for up to relaySocketWriteWait. gorilla/websocket writes the close frame
		// once the fragment being written has ended (a data frame goes out in fragments of
		// relaySocketWriteFragment, write), waiting for that until the deadline at most, and
		// refuses every frame after the close (ErrCloseSent): the close goes in the middle of a
		// frame, behind one fragment rather than the whole frame. A close frame it could not
		// write by the deadline (the client read too little of the fragment, or of the close
		// itself, in the grace) is not sent, and the connection is dropped at once.
		deadline := time.Now().Add(socket.sockets.closeGrace)
		if err := socket.conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, reason), deadline); err != nil {
			_ = socket.conn.Close()
			return
		}
		time.AfterFunc(time.Until(deadline), func() { _ = socket.conn.Close() })
	})
}

// Rechecks run off the writer so a slow client cannot delay an admission decision.
func (socket *relaySocket) watch() {
	ticker := time.NewTicker(socket.sockets.relaySocketCheckEvery)
	defer ticker.Stop()
	expiry := time.NewTimer(socket.answerRemaining())
	defer expiry.Stop()
	for {
		select {
		case <-socket.done:
			return
		case <-ticker.C:
		case <-expiry.C:
			if !socket.liveAnswer() {
				socket.end(websocket.CloseTryAgainLater, relaySocketReasonUnanswered)
				return
			}
		}
		if code, reason := socket.verdict(); code != 0 {
			socket.end(code, reason)
			return
		}
		expiry.Reset(socket.answerRemaining())
		if !socket.subscribed() {
			socket.end(websocket.CloseTryAgainLater, relaySocketReasonNATSUnavailable)
			return
		}
		socket.ping()
	}
}

// ping writes a ping to the client on a goroutine of its own, one at a time: gorilla/websocket
// writes it once the fragment being written has ended (write), which on a client that reads
// nothing is up to relaySocketWriteWait later. A ping that cannot be written within
// relaySocketWriteWait takes the client for gone and ends the socket, which drops the connection,
// unless the socket ended meanwhile.
func (socket *relaySocket) ping() {
	if !socket.pinging.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer socket.pinging.Store(false)
		if err := socket.conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(socket.sockets.writeWait)); err != nil && !socket.ended.Load() {
			socket.end(0, "")
		}
	}()
}

// subscribed reports whether every subscription the socket holds is still the server's.
func (socket *relaySocket) subscribed() bool {
	socket.subsMu.Lock()
	defer socket.subsMu.Unlock()
	for _, sub := range socket.subs {
		if !sub.IsValid() {
			return false
		}
	}
	return true
}

func (socket *relaySocket) answerRemaining() time.Duration {
	return time.UnixMilli(socket.validUntil.Load()).Sub(socket.sockets.now())
}

func (socket *relaySocket) liveAnswer() bool {
	return socket.answerRemaining() > 0
}

// A failed Dispatch read cannot extend the last affirmative answer.
func (socket *relaySocket) verdict() (int, string) {
	remaining := socket.answerRemaining()
	if remaining <= 0 {
		return websocket.CloseTryAgainLater, relaySocketReasonUnanswered
	}
	ctx, cancel := context.WithTimeout(context.Background(), min(relaySocketCheckWait, remaining))
	defer cancel()
	caller, err := socket.sockets.tokens.Admit(ctx, socket.raw)
	var unavailable *agenttoken.UnavailableError
	switch {
	case errors.As(err, &unavailable):
		if socket.liveAnswer() {
			return 0, ""
		}
		return websocket.CloseTryAgainLater, relaySocketReasonUnanswered
	case err != nil, caller.TokenID != socket.admitted.TokenID, caller.Owner != socket.admitted.Owner:
		socket.refuseScope()
		return relaySocketCloseRefused, relaySocketReasonRefused
	}
	changed := !slices.Equal(caller.Projects, socket.admitted.Projects)
	if changed {
		socket.refuseScope()
	}
	bindingErr := socket.sockets.checkBinding(ctx, socket.session, caller, true)
	if changed {
		return relaySocketCloseRefused, relaySocketReasonRefused
	}
	if err := bindingErr; err != nil {
		if errors.Is(err, session.ErrEdgeNotBound) {
			socket.refuseScope()
			return relaySocketCloseRefused, relaySocketReasonRefused
		}
		if socket.liveAnswer() {
			return 0, ""
		}
		return websocket.CloseTryAgainLater, relaySocketReasonUnanswered
	}
	socket.validUntil.Store(agenttoken.AnswerEnds(caller.AskedAt).UnixMilli())
	return 0, ""
}

func (s *relaySockets) checkBinding(ctx context.Context, id string, caller agenttoken.Caller, refresh bool) error {
	entry, found, err := s.sessions.StoredByWriter(ctx, id)
	if err != nil || !found {
		// A client opens its socket before its first registration. A missing binding has
		// no frames on its token-specific subject.
		return err
	}
	if !entry.BoundTo(caller.TokenID) {
		return session.ErrEdgeNotBound
	}
	if refresh {
		return s.sessions.RecheckEdgeWithin(ctx, id, edgeBindingOf(caller), caller.Projects, s.bindingRecheckSent)
	}
	return nil
}

func writeSocketBindingError(w http.ResponseWriter, err error) {
	if errors.Is(err, session.ErrEdgeNotBound) {
		refuseEdge(http.StatusForbidden, edgeSessionNotBoundReason, "this session belongs to another credential").write(w)
		return
	}
	writeStoreError(context.Background(), w, err, http.StatusServiceUnavailable)
}
