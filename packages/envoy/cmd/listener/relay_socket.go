package main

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
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/agenttoken"
	"github.com/sjawhar/envoy/internal/bus"

	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	relaySocketPattern             = "/v1/sessions/{session}/relay"
	relaySubprotocol               = "envoy-relay.v1"
	relaySocketCheckDefault        = 20 * time.Second
	relaySocketReadLimit           = 1 << 20
	relaySocketMaxPerSession       = 4
	relaySocketMaxPerCaller        = 16
	relaySocketMaxPerListener      = 256
	relaySocketMaxSubscriptions    = 1
	relaySocketPendingMsgs         = 2 * relayEdgeInFlight
	relaySocketPendingBytes        = relayEdgeInFlight * relayFrameMaxBytes
	relaySocketReplicaPendingBytes = 256 << 20
	relaySocketCallerPendingBytes  = relaySocketReplicaPendingBytes / 4
	relayFrameMaxBytes             = 1 << 20
	relaySocketReplyWindow         = 10 * time.Minute
	relaySocketMaxReplies          = 1 << 10
	relaySocketWriteWait           = 10 * time.Second
	relaySocketWriteFragment       = 4 << 10
	relaySocketFlushWait           = 5 * time.Second
	relaySocketCheckWait           = 10 * time.Second
	relaySocketCloseGrace          = time.Second
	relaySocketPongFloor           = 10 * time.Second
)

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

const (
	relayErrSubjectNotGranted = "subject_not_granted"
	relayErrPublishNotGranted = "publish_not_granted"
	relayErrBadFrame          = "bad_frame"
	relayErrSubscriptionLimit = "subscription_limit"
)

var relaySocketCheckBuild string

func relaySocketCheckInterval() time.Duration {
	return listenerBuildDuration("relaySocketCheckBuild", relaySocketCheckBuild, relaySocketCheckDefault)
}

type relaySockets struct {
	client                    *bus.Client
	tokens                    *agenttoken.Admission
	sessions                  *session.SessionRegistry
	logger                    *logging.Logger
	upgrader                  websocket.Upgrader
	bindingRecheckSent        bus.Sent
	relaySocketCheckEvery     time.Duration
	closeGrace                time.Duration
	writeWait                 time.Duration
	maxSockets                int
	pendingMsgs, pendingBytes int
	budget, callerBudget      int64
	buffered                  atomic.Int64
	now                       func() time.Time
	newExpiryTimer            func(time.Duration) clock.Timer

	mu      sync.Mutex
	open    map[string]map[*relaySocket]struct{}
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
		newExpiryTimer:        clock.Real().NewTimer,
		open:                  map[string]map[*relaySocket]struct{}{},
		callers:               map[string]*relayCaller{},
	}
}

func relaySocketRoute(sockets *relaySockets) http.Handler {
	if sockets == nil {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			writeJSONError(w, http.StatusNotFound, "not found")
		})
	}
	return http.HandlerFunc(sockets.serve)
}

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
	if !slices.Contains(websocket.Subprotocols(r), relaySubprotocol) {
		writeJSONError(w, http.StatusBadRequest, "the relay socket speaks the subprotocol "+relaySubprotocol)
		return
	}
	raw, _ := strings.CutPrefix(r.Header.Get("Authorization"), bearerPrefix)
	socket := &relaySocket{
		sockets:  s,
		session:  session,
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
		return
	}
	if !s.attach(socket, conn) {
		_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseServiceRestart, relaySocketReasonStopping), time.Now().Add(relaySocketWriteWait))
		_ = conn.Close()
		return
	}
	s.logger.Info("listener: relay socket opened", slog.String("session_id", session))
	socket.read()
}

func (s *relaySockets) attach(socket *relaySocket, conn *websocket.Conn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return false
	}
	socket.conn = conn
	return true
}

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

type relaySocket struct {
	sockets    *relaySockets
	conn       *websocket.Conn
	session    string
	admitted   agenttoken.Caller
	caller     *relayCaller
	raw        string
	validUntil atomic.Int64
	scopeWrite atomic.Uint32

	writeMu sync.Mutex
	ended   atomic.Bool
	pinging atomic.Bool

	subsMu sync.Mutex
	subs   map[int64]*nats.Subscription

	queueMu   sync.Mutex
	queue     []queuedFrame
	heldMsgs  int
	heldBytes int
	wake      chan struct{}

	repliesMu   sync.Mutex
	replies     map[string]time.Time
	replyOrder  []forwardedReply
	strayLogged atomic.Bool
	noticeHolds atomic.Int64

	endOnce sync.Once
	done    chan struct{}
	pumped  chan struct{}
}

type forwardedReply struct {
	subject string
	at      time.Time
}

type relayClientFrame struct {
	Op      string `json:"op"`
	SID     *int64 `json:"sid"`
	Subject string `json:"subject"`
	Data    []byte `json:"data"`
}

type relayMsgFrame struct {
	Op      string      `json:"op"`
	SID     int64       `json:"sid"`
	Subject string      `json:"subject"`
	Reply   string      `json:"reply"`
	Headers nats.Header `json:"headers"`
	Data    string      `json:"data"`
}

type relayErrFrame struct {
	Op   string `json:"op"`
	SID  *int64 `json:"sid,omitempty"`
	Code string `json:"code"`
}

func (s *relaySockets) pongWait() time.Duration {
	return max(3*s.relaySocketCheckEvery, relaySocketPongFloor)
}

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

func (socket *relaySocket) handle(data []byte) {
	select {
	case <-socket.done:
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

func (socket *relaySocket) badFrame(sid *int64) {
	socket.refuse(sid, relayErrBadFrame)
	socket.end(websocket.ClosePolicyViolation, relayErrBadFrame)
}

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
	subject, err := bus.EdgeDeliverSubject(socket.admitted.TokenID, socket.session)
	if err != nil {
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
		socket.refuse(frame.SID, relayErrSubscriptionLimit)
		return
	}
	conn := socket.sockets.client.Connection()
	sub, err := conn.Subscribe(subject, func(msg *nats.Msg) { socket.forward(sid, msg) })
	if err != nil {
		socket.endNATS("subscribe", err)
		return
	}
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
		_ = sub.Unsubscribe()
		return
	}
	socket.subs[sid] = sub
}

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

func (socket *relaySocket) publish(frame relayClientFrame) {
	_, first := relayFirstHandling(frame.Data)
	if !socket.liveAnswer() || (first && !relayProofOf(frame.Subject, socket.session)) ||
		(!first && (!socket.forwarded(frame.Subject) || !relayReceiptBody(frame.Data))) {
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

func relayReceiptBody(data []byte) bool {
	switch string(bytes.TrimSpace(data)) {
	case bus.RelayReplyReceived, bus.RelayReplyProgress, bus.RelayReplyDone, bus.RelayReplyNak:
		return true
	}
	if _, summary := parseRelayRefusalSummary(data); summary {
		return true
	}
	_, class := parseRelayRefusedClass(data)
	return class
}

func (socket *relaySocket) forward(sid int64, msg *nats.Msg) {
	if _, probe := msg.Header[bus.ConnectionProbeHeader]; probe {
		return
	}
	if !relayReceiptOf(msg.Reply, socket.session) {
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
	if verdict.projected != nil {
		projected := *msg
		projected.Data = verdict.data(msg.Data)
		msg = &projected
	}
	socket.enqueue(sid, msg)
}

func (socket *relaySocket) withhold(msg *nats.Msg, subject string, verdict frameVerdict, cause error) {
	answer := bus.RelayReplyDone
	if verdict.action == frameHold || msg.Header.Get(bus.RelayHeaderGap) == "true" {
		answer = bus.RelayReplyNak
	}
	if verdict.action == frameHold {
		socket.logNoticeHold(msg, subject, verdict.reason, answer, cause)
	} else {
		socket.sockets.logger.Info("listener: the relay socket withheld a frame from its session",
			slog.String("session_id", socket.session), slog.String("subject", subject), slog.String("reason", verdict.reason), slog.String("answer", answer))
	}
	marked := &nats.Msg{Subject: msg.Reply, Header: nats.Header{}, Data: []byte(answer)}
	marked.Header.Set(relayHeaderAnswer, relayAnswerWithheld)
	marked.Header.Set(relayHeaderAnswerReason, verdict.reason)
	marked.Header.Set(relayHeaderWithheld, "true")
	if err := socket.sockets.client.Connection().PublishMsg(marked); err != nil {
		socket.sockets.logger.Warn("listener: the relay socket could not answer a frame it withheld; the relay sends it again",
			slog.String("session_id", socket.session), slog.String("error", bus.Reconnecting(err).Error()))
	}
}

func relayReceiptOf(reply, session string) bool {
	rest, ok := strings.CutPrefix(reply, bus.RelayReplyPrefix)
	if !ok {
		return false
	}
	tokens := strings.Split(rest, ".")
	if len(tokens) == 4 {
		return !slices.Contains(tokens, "") && tokens[2] == session
	}
	return len(tokens) == 5 && !slices.Contains(tokens, "") && tokens[2] == session &&
		bus.FirstHandlingToken(tokens[3]) && bus.FirstHandlingToken(tokens[4])
}

func relayProofOf(subject, session string) bool {
	rest, ok := strings.CutPrefix(subject, bus.RelayReplyPrefix)
	if !ok {
		return false
	}
	tokens := strings.Split(rest, ".")
	return len(tokens) == 5 && natsgrant.SessionToken(tokens[0]) && natsgrant.SessionToken(tokens[1]) && tokens[2] == session &&
		tokens[3] == "first" && bus.FirstHandlingToken(tokens[4])
}

func (socket *relaySocket) endSlowConsumer(why string) {
	held, bytes := socket.held()
	socket.sockets.logger.Warn("listener: the relay socket's client reads its frames slower than they come; it is closed",
		slog.String("session_id", socket.session), slog.String("why", why),
		slog.Int("held_frames", held), slog.Int("held_bytes", bytes),
		slog.Int64("caller_held_bytes", socket.caller.buffered.Load()), slog.Int64("replica_held_bytes", socket.sockets.buffered.Load()))
	socket.end(websocket.CloseTryAgainLater, relaySocketReasonSlowConsumer)
}

func (socket *relaySocket) stray(msg *nats.Msg) {
	if !socket.strayLogged.Swap(true) {
		socket.sockets.logger.Warn("listener: the relay socket passed over a message on its relay subject whose reply is no receipt of its session",
			slog.String("session_id", socket.session), slog.String("reply", msg.Reply))
	}
}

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

func (socket *relaySocket) forwarded(subject string) bool {
	socket.repliesMu.Lock()
	defer socket.repliesMu.Unlock()
	at, ok := socket.replies[subject]
	return ok && socket.sockets.now().Sub(at) <= relaySocketReplyWindow
}

var errRelaySocketEnded = errors.New("the relay socket has ended")

const (
	relayScopeOpen uint32 = iota
	relayScopeFinishing
	relayScopeRefused
)

func (socket *relaySocket) refuseScope() {
	if socket.scopeWrite.Swap(relayScopeRefused) == relayScopeFinishing {
		_ = socket.conn.Close()
	}
	socket.validUntil.Store(0)
}

func (socket *relaySocket) write(frame any) error {
	socket.writeMu.Lock()
	defer socket.writeMu.Unlock()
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

func (socket *relaySocket) refuse(sid *int64, code string) {
	if err := socket.write(relayErrFrame{Op: "err", SID: sid, Code: code}); err != nil && !errors.Is(err, errRelaySocketEnded) {
		socket.end(0, "")
	}
}

func (socket *relaySocket) endNATS(step string, err error) {
	socket.sockets.logger.Warn("listener: the relay socket could not reach NATS; it is closed",
		slog.String("session_id", socket.session), slog.String("step", step), slog.String("error", bus.Reconnecting(err).Error()))
	socket.end(websocket.CloseTryAgainLater, relaySocketReasonNATSUnavailable)
}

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
			_ = socket.conn.Close()
			return
		}
		socket.sockets.logger.Info("listener: relay socket closed",
			slog.String("session_id", socket.session), slog.Int("code", code), slog.String("reason", reason))
		deadline := time.Now().Add(socket.sockets.closeGrace)
		if err := socket.conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, reason), deadline); err != nil {
			_ = socket.conn.Close()
			return
		}
		time.AfterFunc(time.Until(deadline), func() { _ = socket.conn.Close() })
	})
}

func (socket *relaySocket) watch() {
	ticker := time.NewTicker(socket.sockets.relaySocketCheckEvery)
	defer ticker.Stop()
	expiry := socket.sockets.newExpiryTimer(socket.answerRemaining())
	defer expiry.Stop()
	for {
		select {
		case <-socket.done:
			return
		case <-ticker.C:
		case <-expiry.C():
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
