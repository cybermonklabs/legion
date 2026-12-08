package main

// relay_socket.go is the edge listener's relay socket: GET /v1/sessions/{session}/relay, a
// WebSocket on which a session that holds no NATS connection of its own (an outside person's
// agent, reaching the edge over HTTPS with its Dispatch agent token)
// receives its relay frames and answers them, for as long as Dispatch accepts the token and the
// shared listener holds the session bound to it. Only an edge serves it (edge.go); a shared
// listener answers the path 404 (relaySocketNotServed).
//
// At its open the gate has admitted the token (edgeGate), and the socket forwards the session's
// edge check (edgeForward.check): the shared listener answers 200 for a session bound to the token
// and for an id with no record, since a client opens its socket before it registers and the
// registration's create alone binds the id, and refuses with its own answer every other, 403
// session_not_bound for a session another token or an in-house credential registered, which the
// socket's upgrade is refused with as it is. Then the replica's caps hold (admit), and the socket
// takes the NATS connection of the pair of its token and its session (edgeSessionConns): one for
// each pair that holds a socket on this replica, which the sockets of that pair share, which
// closes with the pair's last socket, and which a socket another token opened for the same session
// never shares, so a stranger's token cannot hold the connection a session needs. The NATS auth
// service admits that connection with the agent token (natscred.EdgeSession) and grants it the
// session's delivery subject spelled with the token's id and the publish of that session's own
// receipts, and nothing else (natsgrant.EdgeSession).
//
// The wire is the subprotocol envoy-relay.v1, text frames of JSON (a frame the server sends past
// relaySocketWriteFragment comes as one message in fragments of that size, write):
//
//   - the client's {"op":"sub","sid":<int>,"subject":<s>} subscribes the session's relay subject,
//     which the client names as it knows it (bus.DeliverSubject), and which the socket subscribes
//     spelled with its token (bus.EdgeDeliverSubject) on the pair's connection; it is answered
//     {"op":"err","sid":<int>,"code":"subject_not_granted"} for any other subject, the agent
//     stream's included; a sub past relaySocketMaxSubscriptions (one) is answered that sid's err
//     subscription_limit and the socket stays open; a sub that succeeds is answered nothing;
//   - {"op":"unsub","sid":<int>} ends that subscription;
//   - {"op":"pub","subject":<s>,"data":<base64>} publishes data on s, which must be the receipt
//     subject of a frame this socket forwarded in the last relaySocketReplyWindow and data one of
//     the relay's reply words (received, progress, done, nak), else
//     {"op":"err","code":"publish_not_granted"};
//   - the server's {"op":"msg","sid":…,"subject":…,"reply":…,"headers":{…},"data":<base64>} is
//     one relay frame, under the subject the client subscribed, its headers always present as
//     nats.Header in JSON (each name as NATS carries it, case kept, to every one of its values in
//     order), the relay's Envoy-Subject among them;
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
// A frame's receipt subject is the shared listener's (bus.EdgeSessionReplySubject), which names
// the socket's token and session: the socket forwards a frame only with such a receipt
// (edgeReceiptOf), so the client of one session is handed no other session's receipt to publish.
// The connection probe (connection_probe.go) is never forwarded and never answered: the
// subscription itself is what keeps the session connected, and a probe costs its sender at most its
// one second. The shared listener has held each frame to the projects Dispatch answers the token
// sees (edge_bound.go) before it publishes it, so the socket judges no frame's project.
//
// While a socket is open it asks Dispatch about its token again every relaySocketCheckEvery, on its
// ping tick, and once more when the last answer that held it reaches agenttoken.AnswerLife (watch),
// forwards the session's edge check on each accepted answer, and closes with the code its client
// reopens by (verdict). The socket's queue bounds what it holds for a client that reads slower than
// its frames come, at relaySocketPendingMsgs frames and relaySocketPendingBytes, what all of one
// person's sockets on a replica hold together, at relaySocketCallerPendingBytes, and what all of a
// replica's sockets hold together, at relaySocketReplicaPendingBytes (relay_socket_queue.go); the
// frame that would pass any of them closes its socket 1013 slow_consumer. A replica holds at most
// relaySocketMaxPerPair sockets of one pair of a token and a session and
// relaySocketMaxPerCaller of one person, past which an upgrade is refused 429, and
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
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/agenttoken"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	// relaySocketPattern is the socket's route, one segment the session.
	relaySocketPattern = "/v1/sessions/{session}/relay"
	// relaySubprotocol is the one subprotocol the socket speaks; an upgrade that offers none of
	// it is refused 400.
	relaySubprotocol = "envoy-relay.v1"
	// relaySocketCheckDefault is how often an open socket pings its client, asks Dispatch about its
	// token and forwards its session's edge check: inside the 120 s backend timeout of the edge's
	// load balancer, and the 20 s of R2's bound by which a socket's revoked token closes it.
	relaySocketCheckDefault = 20 * time.Second
	// relaySocketReadLimit is the largest frame a client may send; a larger one closes the socket
	// 1009, which gorilla/websocket writes.
	relaySocketReadLimit = 1 << 20
	// relaySocketMaxPerPair is how many sockets one pair of a token and a session may hold open
	// on one replica; the next is refused 429.
	relaySocketMaxPerPair = 4
	// relaySocketMaxPerCaller is how many sockets one person may hold open on one replica, over all
	// of the sessions and tokens of theirs, and so how many session connections the person makes
	// the replica open; the next is refused 429. One person trading many tokens, each for a
	// session of its own, so cannot take every place of a replica (relaySocketMaxPerListener) from
	// everyone else.
	relaySocketMaxPerCaller = 16
	// relaySocketMaxPerListener is how many sockets one replica holds open, of every session; the
	// next is refused 503, on which its client opens it on another replica.
	relaySocketMaxPerListener = 256
	// relaySocketMaxSubscriptions is how many subscriptions one socket may hold. A socket has one
	// subject to subscribe, so a client needs one; a second would multiply every frame.
	relaySocketMaxSubscriptions = 1
	// relayEdgeInFlight is how many of an edge-bound session's frames the shared listener's relay
	// holds in flight, sent and not yet answered done or nak: its consumer's MaxAckPending
	// (sessionDelivery.maxAckPendingOf, bus.SessionConsumers.SetMaxAckPending), where every other
	// session's consumer holds bus.SessionConsumerMaxAckPending. It is what the session's socket at
	// the edge holds whole, in count and in bytes (relaySocketPendingMsgs, relaySocketPendingBytes),
	// so a client that reads its frames as they come is never sent more at once than its socket
	// holds, however large the session's backlog and its frames.
	relayEdgeInFlight = 16
	// relaySocketPendingMsgs and relaySocketPendingBytes bound what one socket holds for its
	// client: the frames it took from its subscription and has not yet written, the one being
	// written included. The frame that would pass either closes the socket 1013 slow_consumer,
	// and each frame it held is sent again by the shared listener's relay, which hears no receipt
	// for it. That relay holds at most relayEdgeInFlight (16) of a session's frames in flight, so
	// the count is 2 × 16 = 32 frames, the window and a redelivery beside the frames it replaces,
	// and the bytes are 16 × relayFrameMaxBytes = 16 × (1 MiB + 4 KiB) = 16 MiB + 64 KiB, the whole
	// window at the largest frame the relay sends. A client that reads promptly never comes near
	// either, and a socket opened again after a close holds nothing until the relay, starting
	// again at the ack floor, sends it at most the window, so a backlog of the largest frames never
	// closes it again on the same frames. What all of a replica's sockets hold together is bounded
	// by relaySocketReplicaPendingBytes, not by their number.
	relaySocketPendingMsgs  = 2 * relayEdgeInFlight
	relaySocketPendingBytes = relayEdgeInFlight * relayFrameMaxBytes
	// relaySocketReplicaPendingBytes bounds what all of one replica's sockets hold for their
	// clients together, the replica's count (relaySockets.buffered) of the bytes each socket took
	// and has not yet written: 256 MiB, whoever opened the sockets. The frame that would take the
	// count past it closes its socket 1013 slow_consumer. Beside it, each socket remembers at most
	// relaySocketMaxReplies receipt subjects of about 150 bytes each, about 150 KiB a socket and
	// 38 MiB for relaySocketMaxPerListener of them, which the count does not hold.
	relaySocketReplicaPendingBytes = 256 << 20
	// relaySocketCallerPendingBytes bounds what one person's sockets on a replica hold for their
	// clients together (relayCaller.buffered): a quarter of the replica's budget, 64 MiB, so one
	// person's many slow sockets fill at most that share of it, and no one person alone closes
	// other people's sockets by filling it. The frame that would take a person past it closes its
	// socket 1013 slow_consumer.
	relaySocketCallerPendingBytes = relaySocketReplicaPendingBytes / 4
	// relayFrameMaxBytes is the most one relay frame weighs in a socket's queue, as nats.go sizes
	// a message (nats.Msg.Size: its subject, its reply, its headers and its data): the hub carries
	// at most its max_payload of headers and data, nats-server's 1 MiB, and a message's subject and
	// reply share its one protocol line, which nats-server's max_control_line, 4 KiB, bounds.
	relayFrameMaxBytes = 1<<20 + 4<<10
	// relaySocketReplyWindow is how long a forwarded frame's receipt subject may be published on.
	relaySocketReplyWindow = 10 * time.Minute
	// relaySocketMaxReplies bounds the receipt subjects one socket remembers; past it the oldest
	// is forgotten first, and a receipt of a frame it forgot is refused publish_not_granted, on
	// which the shared listener's relay sends the frame again.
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
	// relaySocketCheckWait bounds one recheck whole: the ask of Dispatch and the forward of the
	// session's edge check.
	relaySocketCheckWait = 10 * time.Second
	// relaySocketCloseGrace is how long a socket the server closed waits for its client's close
	// frame before it drops the connection, so the close frame is read before the connection ends.
	relaySocketCloseGrace = time.Second
	// relaySocketPongFloor is the least the reader waits for a frame or a pong before it takes
	// the client for gone, whatever relaySocketCheckEvery a test gives it.
	relaySocketPongFloor = 10 * time.Second
)

// The close codes and reasons an open socket ends with, and what its client does on each: 4403
// reopens after 1 s, doubling to 60 s; 1013 after 5 s, doubling to 60 s; 1012 at once.
const (
	relaySocketCloseRefused = 4403

	relaySocketReasonRefused             = "credential_refused"
	relaySocketReasonNotBound            = listenerwire.EdgeReasonSessionNotBound
	relaySocketReasonDispatchUnavailable = "dispatch_unavailable"
	relaySocketReasonUpstreamUnavailable = "upstream_unavailable"
	relaySocketReasonNATSUnavailable     = "nats_unavailable"
	relaySocketReasonSlowConsumer        = "slow_consumer"
	relaySocketReasonStopping            = "listener_stopping"
	relaySocketReasonTextOnly            = "text_frames_only"
)

// The codes of the err frame.
const (
	relayErrSubjectNotGranted = "subject_not_granted"
	relayErrPublishNotGranted = "publish_not_granted"
	relayErrBadFrame          = "bad_frame"
	relayErrSubscriptionLimit = "subscription_limit"
)

// relaySockets is an edge replica's relay sockets: the route that opens them and every one this
// replica holds open, so a stop closes each with 1012.
type relaySockets struct {
	// tokens asks Dispatch about each socket's token at every recheck.
	tokens *agenttoken.Admission
	// forward forwards each socket's edge check to the shared listener.
	forward *edgeForward
	// conns is the session connections of the pairs that hold a socket here.
	conns  *edgeSessionConns
	logger *logging.Logger
	// upgrader upgrades an admitted request to the socket.
	upgrader websocket.Upgrader
	// relaySocketCheckEvery is how often an open socket pings its client, asks Dispatch about its
	// token and forwards its edge check: relaySocketCheckDefault, which only a test of the package
	// lowers.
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
	// (relaySocketReplicaPendingBytes), and callerBudget what one person's hold together
	// (relaySocketCallerPendingBytes); only a test changes them.
	maxSockets                int
	pendingMsgs, pendingBytes int
	budget, callerBudget      int64
	// buffered is the bytes every socket of the replica holds for its client, which budget
	// bounds (relaySocket.enqueue).
	buffered atomic.Int64
	// now is the clock the receipts' window and an answer's life are read on.
	now func() time.Time

	mu sync.Mutex
	// open is each pair of a token and a session holding a socket, with its sockets.
	open map[edgePair]map[*relaySocket]struct{}
	// callers is each person holding a socket open, by relayCallerKey.
	callers map[string]*relayCaller
	count   int
	stopped bool
}

// newRelaySockets serves relay sockets admitted by the edge's gate, asking tokens about each one
// again while it is open, forwarding its session's edge check through forward, and serving its
// frames on the pair connections conns holds.
func newRelaySockets(tokens *agenttoken.Admission, forward *edgeForward, conns *edgeSessionConns, logger *logging.Logger) *relaySockets {
	return &relaySockets{
		tokens:  tokens,
		forward: forward,
		conns:   conns,
		logger:  logger,
		upgrader: websocket.Upgrader{
			Subprotocols:     []string{relaySubprotocol},
			HandshakeTimeout: relaySocketWriteWait,
			WriteBufferSize:  relaySocketWriteFragment,
			// CheckOrigin is gorilla's own: an upgrade that carries no Origin, as a client
			// outside a browser sends none, or an Origin of the request's own host is taken, and
			// any other Origin refused 403. The socket is admitted by a bearer, which a page of
			// another origin cannot present, so this fences nothing today; it keeps the socket
			// safe should a cookie ever admit it.
		},
		relaySocketCheckEvery: relaySocketCheckDefault,
		closeGrace:            relaySocketCloseGrace,
		writeWait:             relaySocketWriteWait,
		maxSockets:            relaySocketMaxPerListener,
		pendingMsgs:           relaySocketPendingMsgs,
		pendingBytes:          relaySocketPendingBytes,
		budget:                relaySocketReplicaPendingBytes,
		callerBudget:          relaySocketCallerPendingBytes,
		now:                   time.Now,
		open:                  map[edgePair]map[*relaySocket]struct{}{},
		callers:               map[string]*relayCaller{},
	}
}

// relaySocketNotServed is a shared listener's answer at the socket's path: the 404 /v1 answers a
// path it serves nothing at, since only an edge serves the socket.
func relaySocketNotServed(w http.ResponseWriter, _ *http.Request) {
	writeJSONError(w, http.StatusNotFound, "not found")
}

// serve opens one socket. The gate admitted its token (edgeGate); here the session the path names
// is refused 400 unless it is one NATS subject token (bus.SubjectToken), since its relay subject
// would otherwise be a wildcard, or reach under another session's, and the upgrade is refused 400
// without the subprotocol. Every wait before the upgrade's answer ends by the request's answerBy
// (edgeAnswerMargin), so a refusal is written before the server's deadline cuts the connection.
// The session's edge check is forwarded, and a refusal of it is the upgrade's answer as the shared
// listener wrote it; a check that got no answer by then, or a redirect, is 503. Then the caps hold
// (admit): 429 past relaySocketMaxPerPair or relaySocketMaxPerCaller, and 503 past the replica's
// cap of sockets or once the listener is stopping. Then the pair's connection is taken, a
// connection that did not open by then being 503 with Retry-After 1; once the socket is upgraded,
// that connection's reconnects keep nats.go's own waits (edgeSessionConns.dial).
func (s *relaySockets) serve(w http.ResponseWriter, r *http.Request) {
	session := r.PathValue("session")
	if !bus.SubjectToken(session) {
		writeJSONError(w, http.StatusBadRequest, "the session is not one NATS subject token: it holds a '.', '*', '>', whitespace or a control character")
		return
	}
	admitted, ok := edgeCallerOf(r)
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if !slices.Contains(websocket.Subprotocols(r), relaySubprotocol) {
		writeJSONError(w, http.StatusBadRequest, "the relay socket speaks the subprotocol "+relaySubprotocol)
		return
	}
	opening, cancel := context.WithDeadline(r.Context(), admitted.answerBy)
	defer cancel()
	answer, err := s.forward.check(opening, session, admitted.token)
	switch {
	case err != nil:
		s.logger.Warn("edge: the relay socket's edge check got no answer; its upgrade is refused 503",
			slog.String("session_id", session), slog.String("error", err.Error()))
		w.Header().Set("Retry-After", "1")
		writeJSONError(w, http.StatusServiceUnavailable, "the edge could not check the session with the listener it forwards to; try again shortly")
		return
	case answer.status != http.StatusOK:
		s.logger.Warn("edge: the listener it forwards to refused the relay socket's edge check; its upgrade is refused with that answer",
			slog.String("session_id", session), slog.String("token_id", admitted.caller.TokenID), slog.Int("status", answer.status))
		answer.write(w)
		return
	}
	socket := &relaySocket{
		sockets:  s,
		session:  session,
		admitted: admitted.caller,
		token:    admitted.token,
		subs:     map[int64]*nats.Subscription{},
		replies:  map[string]time.Time{},
		done:     make(chan struct{}),
		pumped:   make(chan struct{}),
		wake:     make(chan struct{}, 1),
	}
	socket.answeredAt.Store(admitted.caller.AskedAt.UnixNano())
	if status, refusal := s.admit(socket); status != 0 {
		w.Header().Set("Retry-After", strconv.Itoa(relaySocketRefusalRetryAfter))
		writeJSONError(w, status, refusal)
		return
	}
	defer s.release(socket)
	conn, err := s.conns.acquire(opening, socket.pair(), admitted.token)
	if err != nil {
		s.logger.Warn("edge: the relay socket's session connection did not open; its upgrade is refused 503",
			slog.String("session_id", session), slog.String("token_id", admitted.caller.TokenID), slog.String("error", err.Error()))
		w.Header().Set("Retry-After", "1")
		writeJSONError(w, http.StatusServiceUnavailable, "the edge could not open the session's connection to the message bus; try again shortly")
		return
	}
	defer s.conns.release(conn)
	socket.nc = conn.nc
	ws, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		// Upgrade has answered the request itself.
		return
	}
	if !s.attach(socket, ws) {
		// The listener began to stop during the upgrade.
		_ = ws.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseServiceRestart, relaySocketReasonStopping), time.Now().Add(relaySocketWriteWait))
		_ = ws.Close()
		return
	}
	s.logger.Info("edge: relay socket opened", slog.String("session_id", session), slog.String("token_id", admitted.caller.TokenID))
	socket.read()
}

// relaySocketRefusalRetryAfter is the Retry-After, in seconds, of an upgrade refused at a cap
// (admit): a place frees when a socket closes.
const relaySocketRefusalRetryAfter = 5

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
// replica, refuses every upgrade after it 503, and then closes every session connection. It
// returns once each close frame is written, or its connection dropped for a client that reads
// nothing, within relaySocketCloseGrace (end). It is safe to call more than once.
func (s *relaySockets) stop() {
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
	s.conns.closeAll()
}

// relaySocket is one open socket.
type relaySocket struct {
	sockets *relaySockets
	conn    *websocket.Conn
	session string
	// admitted is Dispatch's answer the socket was opened on: its token's id, which every later
	// answer must name, and its person, whose places and bytes the socket is counted against.
	admitted agenttoken.Caller
	// token is the agent token, which every recheck presents; it reaches no log line.
	token string
	// answeredAt is when the ask began of the last answer that held the socket open, in Unix
	// nanoseconds: the gate's at the open, then each recheck's whose edge check the shared
	// listener answered 200 (verdict). The socket closes 1013 once it is agenttoken.AnswerLife old.
	answeredAt atomic.Int64
	// nc is the pair's session connection.
	nc *nats.Conn
	// caller is the admitted person's count on the replica, set by admit: its sockets and the
	// bytes they hold.
	caller *relayCaller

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

	endOnce sync.Once
	done    chan struct{}
	// pumped is closed once the pump has returned, after its last settle.
	pumped chan struct{}
}

// pair is the socket's token, by Dispatch's id for it, and its session, which its place and its
// connection are kept under.
func (s *relaySocket) pair() edgePair {
	return edgePair{token: s.admitted.TokenID, session: s.session}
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

// subscribe takes a sub: the session's relay subject alone, as the client names it
// (bus.DeliverSubject), subscribed spelled with the socket's token (bus.EdgeDeliverSubject) on the
// pair's connection and flushed before the reader reads on. A subject that cannot be spelled with
// the token and the session is no subject the pair's grant holds, and is answered
// subject_not_granted.
func (socket *relaySocket) subscribe(frame relayClientFrame) {
	if frame.SID == nil {
		socket.badFrame(nil)
		return
	}
	sid := *frame.SID
	if frame.Subject != bus.DeliverSubject(socket.session) {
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
	subject, err := bus.EdgeDeliverSubject(socket.admitted.TokenID, socket.session)
	if err != nil {
		socket.sockets.logger.Warn("edge: the relay socket cannot spell its relay subject",
			slog.String("session_id", socket.session), slog.String("error", err.Error()))
		socket.refuse(frame.SID, relayErrSubjectNotGranted)
		return
	}
	sub, err := socket.nc.Subscribe(subject, func(msg *nats.Msg) { socket.forward(sid, msg) })
	if err != nil {
		socket.endNATS("subscribe", err)
		return
	}
	// nats.go's own buffer, ahead of forward, is capped at the socket's limits; a frame it drops
	// there the shared listener's relay sends again, since it hears no receipt for it.
	if err := sub.SetPendingLimits(socket.sockets.pendingMsgs, socket.sockets.pendingBytes); err != nil {
		_ = sub.Unsubscribe()
		socket.endNATS("bound a subscription's pending frames", err)
		return
	}
	if err := socket.nc.FlushTimeout(relaySocketFlushWait); err != nil {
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
	if err := socket.nc.FlushTimeout(relaySocketFlushWait); err != nil {
		socket.endNATS("flush an unsubscribe", err)
	}
}

// publish takes a pub: a receipt of a frame this socket forwarded, whose body is one of the
// relay's reply words (relayReplyReceived, Progress, Done, Nak; the relay ignores any other),
// published on the pair's connection and flushed before the reader reads on. A pub of another
// subject or another body is refused publish_not_granted, so a client publishes nothing but
// receipts, each a word long. The connection keeps a reconnect buffer, so a receipt sent while it
// reconnects, as it does at each end of its user's life, goes out once it is back: a flush that
// fails while it reconnects leaves the socket open, and the shared listener's relay sends again a
// frame whose receipt it never heard.
func (socket *relaySocket) publish(frame relayClientFrame) {
	if !socket.forwarded(frame.Subject) || !relayReceiptBody(frame.Data) {
		socket.refuse(nil, relayErrPublishNotGranted)
		return
	}
	if err := socket.nc.Publish(frame.Subject, frame.Data); err != nil {
		socket.endNATS("publish a receipt", err)
		return
	}
	if err := socket.nc.FlushTimeout(relaySocketFlushWait); err != nil && !socket.nc.IsReconnecting() {
		socket.endNATS("flush a receipt", err)
	}
}

// relayReceiptBody reports whether data is one of the replies the shared listener's relay reads
// (onReply), read as onReply reads it.
func relayReceiptBody(data []byte) bool {
	switch string(bytes.TrimSpace(data)) {
	case relayReplyReceived, relayReplyProgress, relayReplyDone, relayReplyNak:
		return true
	}
	return false
}

// forward takes one message of a subscription, on the subscription's own goroutine: a relay frame
// of the socket's session under its token alone (edgeReceiptOf), never the connection probe, is
// held for the client (enqueue), whose queue is the bound on what the socket holds, and the pump
// writes it.
func (socket *relaySocket) forward(sid int64, msg *nats.Msg) {
	if _, probe := msg.Header[bus.ConnectionProbeHeader]; probe {
		return
	}
	if !edgeReceiptOf(msg.Reply, socket.admitted.TokenID, socket.session) {
		socket.stray(msg)
		return
	}
	socket.enqueue(sid, msg)
}

// edgeReceiptOf reports whether reply is the receipt subject of a relay frame of session sent
// under the token tokenID, as bus.ParseEdgeSessionReply reads one (bus.EdgeSessionReplySubject's
// _INBOX.<inbox>.<token id>.<session id>.<token>), which the pair's grant publishes
// (bus.EdgeSessionReplies). So the client of one session is handed no other session's receipt to
// publish, whoever put a frame on its relay subject.
func edgeReceiptOf(reply, tokenID, session string) bool {
	parsed, ok := bus.ParseEdgeSessionReply(reply)
	return ok && parsed.TokenID == tokenID && parsed.SessionID == session
}

// endSlowConsumer ends the socket 1013 slow_consumer, for why: its client opens it again after 5 s,
// and the shared listener's relay sends the frames the socket held again, since it heard no
// receipt for them.
func (socket *relaySocket) endSlowConsumer(why string) {
	held, bytes := socket.held()
	socket.sockets.logger.Warn("edge: the relay socket's client reads its frames slower than they come; it is closed",
		slog.String("session_id", socket.session), slog.String("why", why),
		slog.Int("held_frames", held), slog.Int("held_bytes", bytes),
		slog.Int64("caller_held_bytes", socket.caller.buffered.Load()), slog.Int64("replica_held_bytes", socket.sockets.buffered.Load()))
	socket.end(websocket.CloseTryAgainLater, relaySocketReasonSlowConsumer)
}

// stray logs, once a socket, a message on the relay subject that is no relay frame of the
// socket's session: one whose reply is no receipt naming the session and the token
// (edgeReceiptOf), which this socket publishes no answer to.
func (socket *relaySocket) stray(msg *nats.Msg) {
	if !socket.strayLogged.Swap(true) {
		socket.sockets.logger.Warn("edge: the relay socket passed over a message on its relay subject whose reply is no receipt of its session",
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

// write writes one data frame to the client (writeFragments). A write that ends because the
// socket ended under it (end wrote its close frame first, or dropped the connection) is
// errRelaySocketEnded too.
func (socket *relaySocket) write(frame any) error {
	socket.writeMu.Lock()
	defer socket.writeMu.Unlock()
	if socket.ended.Load() {
		return errRelaySocketEnded
	}
	if err := socket.conn.SetWriteDeadline(time.Now().Add(socket.sockets.writeWait)); err != nil {
		return err
	}
	if err := writeFragments(socket.conn, frame); err != nil {
		if socket.ended.Load() {
			return errRelaySocketEnded
		}
		return err
	}
	return nil
}

// writeFragments writes frame to conn as one text message, as gorilla/websocket's WriteJSON does,
// but hands gorilla the frame's JSON in pieces of relaySocketWriteFragment (fragments), so gorilla
// sends it in fragments of that size and a close or a ping goes between two of them.
func writeFragments(conn *websocket.Conn, frame any) error {
	w, err := conn.NextWriter(websocket.TextMessage)
	if err != nil {
		return err
	}
	err = json.NewEncoder(fragments{w}).Encode(frame)
	if closeErr := w.Close(); err == nil {
		err = closeErr
	}
	return err
}

// fragments hands w what it is given in pieces of at most relaySocketWriteFragment bytes, which
// gorilla/websocket's message writer copies into its buffer of that size and sends as fragments.
type fragments struct{ w io.Writer }

func (f fragments) Write(p []byte) (int, error) {
	written := 0
	for written < len(p) {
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
// the session: its client opens it again after 5 s, on whichever replica answers.
func (socket *relaySocket) endNATS(step string, err error) {
	socket.sockets.logger.Warn("edge: the relay socket could not reach NATS; it is closed",
		slog.String("session_id", socket.session), slog.String("step", step), slog.String("error", err.Error()))
	socket.end(websocket.CloseTryAgainLater, relaySocketReasonNATSUnavailable)
}

// end ends the socket once: it forwards nothing more, drops every subscription and the frames it
// held and had not begun to write (drop; the pump settles the one it is writing once its write
// returns).
// With code 0 - a read or a write that failed - it drops the connection at once. Otherwise it
// writes the close frame of code and drops the connection once the client has answered it or
// relaySocketCloseGrace has passed since end began, so a close and a stop are bounded by the grace
// whatever the client reads.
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
		socket.sockets.logger.Info("edge: relay socket closed",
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

// watch is the socket's tick: every relaySocketCheckEvery, and once the last answer that held the
// socket reaches agenttoken.AnswerLife, it asks Dispatch and the shared listener about the socket
// again and closes it on the verdict; it closes it 1013 nats_unavailable once a subscription has
// ended under it; and otherwise pings the client (ping). It writes nothing itself, so a write
// blocked on a client that reads nothing never holds back a check. One check is in flight at a
// time.
func (socket *relaySocket) watch() {
	ticker := time.NewTicker(socket.sockets.relaySocketCheckEvery)
	defer ticker.Stop()
	expiry := time.NewTimer(socket.untilAnswerAges())
	defer expiry.Stop()
	for {
		select {
		case <-socket.done:
			return
		case <-ticker.C:
		case <-expiry.C:
		}
		if code, reason := socket.verdict(); code != 0 {
			socket.end(code, reason)
			return
		}
		expiry.Reset(socket.untilAnswerAges())
		if !socket.subscribed() {
			socket.end(websocket.CloseTryAgainLater, relaySocketReasonNATSUnavailable)
			return
		}
		socket.ping()
	}
}

// answered is the moment the ask began of the last answer that held the socket open.
func (socket *relaySocket) answered() time.Time {
	return time.Unix(0, socket.answeredAt.Load())
}

// untilAnswerAges is how long until the last answer that held the socket reaches
// agenttoken.AnswerLife, at least a millisecond.
func (socket *relaySocket) untilAnswerAges() time.Duration {
	return max(agenttoken.AnswerEnds(socket.answered()).Sub(socket.sockets.now()), time.Millisecond)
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

// subscribed reports whether every subscription the socket holds is still the server's. A
// connection that reconnects keeps its subscriptions; only one the edge closed loses them.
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

// verdict asks Dispatch about the socket's token again (agenttoken.Admit), forwards the session's
// edge check on an accepted answer, and answers the close code and reason the socket ends with, 0
// while it stays open:
//
//   - Dispatch no longer accepts the token (agenttoken.ErrNotAccepted: revoked, no project left, its
//     person's access lost to every project), or answers another token's id for it: 4403
//     credential_refused, with nothing forwarded, so a refused token ends nothing of any session;
//   - the shared listener refuses the edge check 403 (session_not_bound: another token or an
//     in-house credential registered the id, or ended the binding): 4403 session_not_bound; and
//     401, the shared listener's own Dispatch refusing the token: 4403 credential_refused;
//   - an accepted answer whose edge check the shared listener answered 200 holds the socket open
//     and is the answer its age is read from (answeredAt);
//   - Dispatch gave no answer, or the shared listener's check got none or answered anything else:
//     the socket stays open while the last answer that held it is younger than
//     agenttoken.AnswerLife, and closes 1013 dispatch_unavailable or upstream_unavailable once it
//     is not, so its client comes back rather than discards a token that may be live.
func (socket *relaySocket) verdict() (int, string) {
	ctx, cancel := context.WithTimeout(context.Background(), relaySocketCheckWait)
	defer cancel()
	logger := socket.sockets.logger
	caller, err := socket.sockets.tokens.Admit(ctx, socket.token)
	unanswered := relaySocketReasonDispatchUnavailable
	var unavailable *agenttoken.UnavailableError
	switch {
	case errors.As(err, &unavailable):
		logger.Warn("edge: Dispatch gave no answer about the relay socket's agent token",
			slog.String("session_id", socket.session), slog.String("error", err.Error()))
	case err != nil:
		logger.Warn("edge: Dispatch no longer accepts the relay socket's agent token; it is closed",
			slog.String("session_id", socket.session), slog.String("token_id", socket.admitted.TokenID), slog.String("reason", err.Error()))
		return relaySocketCloseRefused, relaySocketReasonRefused
	case caller.TokenID != socket.admitted.TokenID:
		logger.Warn("edge: Dispatch's answer for the relay socket's agent token names another token; it is closed",
			slog.String("session_id", socket.session), slog.String("token_id", socket.admitted.TokenID), slog.String("answered_token_id", caller.TokenID))
		return relaySocketCloseRefused, relaySocketReasonRefused
	default:
		answer, err := socket.sockets.forward.check(ctx, socket.session, socket.token)
		switch {
		case err == nil && answer.status == http.StatusOK:
			socket.answeredAt.Store(caller.AskedAt.UnixNano())
			return 0, ""
		case err == nil && answer.status == http.StatusForbidden:
			logger.Warn("edge: the listener it forwards to refused the relay socket's edge check; it is closed",
				slog.String("session_id", socket.session), slog.String("token_id", socket.admitted.TokenID))
			return relaySocketCloseRefused, relaySocketReasonNotBound
		case err == nil && answer.status == http.StatusUnauthorized:
			logger.Warn("edge: the listener it forwards to refused the relay socket's agent token; it is closed",
				slog.String("session_id", socket.session), slog.String("token_id", socket.admitted.TokenID))
			return relaySocketCloseRefused, relaySocketReasonRefused
		case err != nil:
			logger.Warn("edge: the relay socket's edge check got no answer",
				slog.String("session_id", socket.session), slog.String("error", err.Error()))
		default:
			logger.Warn("edge: the relay socket's edge check was not answered 200",
				slog.String("session_id", socket.session), slog.Int("status", answer.status))
		}
		unanswered = relaySocketReasonUpstreamUnavailable
	}
	if agenttoken.LiveAt(socket.answered(), socket.sockets.now()) {
		return 0, ""
	}
	logger.Warn("edge: the last answer that held the relay socket open is past its life; it is closed",
		slog.String("session_id", socket.session), slog.String("reason", unanswered), slog.Duration("life", agenttoken.AnswerLife))
	return websocket.CloseTryAgainLater, unanswered
}
