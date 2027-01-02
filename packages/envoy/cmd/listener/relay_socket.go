package main

import (
	"bytes"
	"cmp"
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
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/sessionpath"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	relaySocketPattern             = "/v1/sessions/{session}/relay"
	relaySubprotocol               = "envoy-relay.v1"
	relayLiveViewHeader            = "Envoy-Relay-Live-View"
	relayLiveViewInfoWait          = time.Second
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
	relaySocketCloseExpired = 4401
	relaySocketCloseRefused = 4403

	relaySocketReasonExpired           = "credential_expired"
	relaySocketReasonRefused           = "credential_refused"
	relaySocketReasonMembershipHeld    = "membership_held"
	relaySocketReasonDeadlinePassed    = "deadline_passed"
	relaySocketReasonBrokerUnavailable = "broker_unavailable"
	relaySocketReasonNATSUnavailable   = "nats_unavailable"
	relaySocketReasonSlowConsumer      = "slow_consumer"
	relaySocketReasonStopping          = "listener_stopping"
	relaySocketReasonTextOnly          = "text_frames_only"
	relaySocketReasonPathElsewhere     = "path_elsewhere"
)

const (
	relayErrSubjectNotGranted = "subject_not_granted"
	relayErrPublishNotGranted = "publish_not_granted"
	relayErrBadFrame          = "bad_frame"
	relayErrSubscriptionLimit = "subscription_limit"
)

var (
	relaySocketCheckBuild      string
	relaySocketCheckWaitBuild  string
	relaySocketPongFloorBuild  string
	relaySocketCloseGraceBuild string
	relaySocketFlushWaitBuild  string
	relaySocketWriteWaitBuild  string
)

func relaySocketCheckInterval() time.Duration {
	return listenerBuildDuration("relaySocketCheckBuild", relaySocketCheckBuild, relaySocketCheckDefault)
}

type relaySockets struct {
	client                    *bus.Client
	brokers                   *brokerTokens
	logger                    *logging.Logger
	repositories              *edgeRepositories
	entries                   *storedEntries
	records                   *censusRecords
	delivery                  *sessionDelivery
	laneRefused               *metrics.Counter
	upgrader                  websocket.Upgrader
	relaySocketCheckEvery     time.Duration
	closeGrace                time.Duration
	writeWait                 time.Duration
	flushWait                 time.Duration
	pongFloor                 time.Duration
	clock                     clock.Clock
	checkContext              func() (context.Context, context.CancelFunc)
	maxSockets                int
	pendingMsgs, pendingBytes int
	budget, callerBudget      int64
	buffered                  atomic.Int64
	now                       func() time.Time
	writeControl              func(conn *websocket.Conn, messageType int, data []byte, deadline time.Time) error
	newExpiryTimer            func(time.Duration) clock.Timer
	liveViewLogCauses         sync.Map

	mu      sync.Mutex
	open    map[string]map[*relaySocket]struct{}
	callers map[string]*relayCaller
	count   int
	stopped bool
}

func newRelaySockets(client *bus.Client, brokers *brokerTokens, logger *logging.Logger) *relaySockets {
	writeWait := listenerBuildDuration("relaySocketWriteWaitBuild", relaySocketWriteWaitBuild, relaySocketWriteWait)
	s := &relaySockets{
		client:  client,
		brokers: brokers,
		logger:  logger,
		upgrader: websocket.Upgrader{
			Subprotocols:     []string{relaySubprotocol},
			HandshakeTimeout: writeWait,
			WriteBufferSize:  relaySocketWriteFragment,
		},
		relaySocketCheckEvery: relaySocketCheckInterval(),
		closeGrace:            listenerBuildDuration("relaySocketCloseGraceBuild", relaySocketCloseGraceBuild, relaySocketCloseGrace),
		writeWait:             writeWait,
		flushWait:             listenerBuildDuration("relaySocketFlushWaitBuild", relaySocketFlushWaitBuild, relaySocketFlushWait),
		pongFloor:             listenerBuildDuration("relaySocketPongFloorBuild", relaySocketPongFloorBuild, relaySocketPongFloor),
		checkContext:          listenerRelaySocketCheckContext(relaySocketCheckWaitBuild),
		maxSockets:            relaySocketMaxPerListener,
		pendingMsgs:           relaySocketPendingMsgs,
		pendingBytes:          relaySocketPendingBytes,
		budget:                relaySocketReplicaPendingBytes,
		callerBudget:          relaySocketCallerPendingBytes,
		now:                   time.Now,
		writeControl:          (*websocket.Conn).WriteControl,
		newExpiryTimer:        clock.Real().NewTimer,
		open:                  map[string]map[*relaySocket]struct{}{},
		callers:               map[string]*relayCaller{},
	}
	configureRelaySocketObservation(s)
	return s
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
	caller, ok := brokerCaller(r)
	expires, timed := brokerTokenExpires(r)
	if !ok || !timed {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if refusal := sessionNotBound(r, s.logger, session); refusal != "" {
		writeJSONError(w, http.StatusForbidden, refusal)
		return
	}
	if !slices.Contains(websocket.Subprotocols(r), relaySubprotocol) {
		writeJSONError(w, http.StatusBadRequest, "the relay socket speaks the subprotocol "+relaySubprotocol)
		return
	}
	if asked := askedBy(caller, true, session); s.delivery.askSide(r.Context(), session, &asked.told).Side == sessionpath.NotOld {
		refusal := asked.refusal(session, errServedElsewhere)
		s.delivery.countRefusedPath(session, refusal)
		writeJSON(w, refusal.status, refusal.answer())
		return
	}
	socket := &relaySocket{
		sockets:      s,
		session:      session,
		admitted:     caller,
		expires:      expires,
		check:        r.Clone(context.Background()),
		repositories: s.repositories,
		subs:         map[int64]*nats.Subscription{},
		replies:      map[string]time.Time{},
		done:         make(chan struct{}),
		pumped:       make(chan struct{}),
		wake:         make(chan struct{}, 1),
		entryAtOpen:  s.entryProjects(session),
	}
	if newRelaySocketObservation != nil {
		socket.observation = newRelaySocketObservation(socket)
	}
	if status, refusal := s.admit(socket); status != 0 {
		writeJSON(w, status, refusal)
		return
	}
	defer func() { s.records.testHooks().socketLeft(socket.pairing) }()
	defer s.release(socket)
	var headers http.Header
	socket.liveViewSubject = s.grantedLiveViewSubject(r.Context(), session)
	if socket.liveViewSubject != "" {
		headers = http.Header{relayLiveViewHeader: {"true"}}
	}
	conn, err := s.upgrader.Upgrade(s.records.testHooks().socketUpgrade(w), r, headers)
	if err != nil {
		return
	}
	socket.pairing = s.records.socketOpened(session)
	s.records.testHooks().socketBeforeAttach()
	if !s.attach(socket, conn) {
		s.records.socketClosed(socket.pairing, session, websocket.CloseServiceRestart, relaySocketReasonStopping)
		_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseServiceRestart, relaySocketReasonStopping), time.Now().Add(s.writeWait))
		_ = conn.Close()
		return
	}
	socket.read()
}

func (s *relaySockets) grantedLiveViewSubject(ctx context.Context, session string) string {
	ctx, cancel := context.WithTimeout(ctx, relayLiveViewInfoWait)
	defer cancel()
	reply, err := s.client.RequestCore(ctx, natsgrant.LoginSubject, s.client.Connection().NewInbox(), nil)
	if err != nil {
		switch {
		case errors.Is(err, bus.ErrPublishDenied), errors.Is(err, nats.ErrPermissionViolation):
			s.logLiveViewDisabled(slog.LevelInfo, "login_info_refused")
		case errors.Is(err, nats.ErrNoResponders):
			s.logLiveViewDisabled(slog.LevelWarn, "login_info_no_responders")
		case errors.Is(err, context.DeadlineExceeded), errors.Is(err, nats.ErrTimeout), errors.Is(ctx.Err(), context.DeadlineExceeded):
			s.logLiveViewDisabled(slog.LevelWarn, "login_info_timeout")
		case !errors.Is(ctx.Err(), context.Canceled):
			s.logLiveViewDisabled(slog.LevelWarn, "login_info_request_failed")
		}
		return ""
	}
	var login struct {
		Data *struct {
			Permissions struct {
				Publish struct {
					Allow []string `json:"allow"`
					Deny  []string `json:"deny"`
				} `json:"publish"`
			} `json:"permissions"`
		} `json:"data"`
	}
	if err := json.Unmarshal(reply.Data, &login); err != nil || login.Data == nil {
		s.logLiveViewDisabled(slog.LevelWarn, "login_info_unreadable")
		return ""
	}
	subject := contracts.AgentStreamFramesSubject(session)
	matches := func(pattern string) bool { return bus.SubjectContains(pattern, subject) }
	publish := login.Data.Permissions.Publish
	if !slices.ContainsFunc(publish.Allow, matches) || slices.ContainsFunc(publish.Deny, matches) {
		s.logLiveViewDisabled(slog.LevelInfo, "publish_not_granted")
		return ""
	}
	return subject
}

func (s *relaySockets) logLiveViewDisabled(level slog.Level, cause string) {
	if _, logged := s.liveViewLogCauses.LoadOrStore(cause, struct{}{}); !logged {
		s.logger.LogEvent(level, "relay live view disabled", slog.String("cause", cause))
	}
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
	sockets         *relaySockets
	conn            *websocket.Conn
	session         string
	pairing         uint64
	admitted        ciphertoken.Caller
	caller          *relayCaller
	expires         time.Time
	check           *http.Request
	repositories    *edgeRepositories
	entryAtOpen     []string
	observation     *relaySocketObservation
	liveViewSubject string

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
	unknownNaks atomic.Int64
	noticeHolds atomic.Int64
	pendingGap  atomic.Uint32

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
	return max(3*s.relaySocketCheckEvery, s.pongFloor)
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
			recorded := 0
			if errors.Is(err, websocket.ErrReadLimit) {
				recorded = websocket.CloseMessageTooBig
			}
			socket.endRecorded(0, "", recorded)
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
	subject := bus.DeliverSubject(socket.session)
	if frame.Subject != subject {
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
	if err := conn.FlushTimeout(socket.sockets.flushWait); err != nil {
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
	if err := socket.sockets.client.Connection().FlushTimeout(socket.sockets.flushWait); err != nil {
		socket.endNATS("flush an unsubscribe", err)
	}
}

func (socket *relaySocket) publish(frame relayClientFrame) {
	what := "a receipt"
	if socket.liveViewSubject != "" && frame.Subject == socket.liveViewSubject {
		what = "a live-view frame"
	} else {
		_, first := relayFirstHandling(frame.Data)
		if (first && !relayProofOf(frame.Subject, socket.session)) ||
			(!first && (!socket.forwarded(frame.Subject) || !relayReceiptBody(frame.Data))) {
			socket.refuse(nil, relayErrPublishNotGranted)
			return
		}
	}
	conn := socket.sockets.client.Connection()
	if err := conn.Publish(frame.Subject, frame.Data); err != nil {
		socket.endNATS("publish "+what, err)
		return
	}
	if err := conn.FlushTimeout(socket.sockets.flushWait); err != nil {
		socket.endNATS("flush "+what, err)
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
	subject := msg.Header.Get(bus.RelayHeaderSubject)
	verdict, cause := socket.frameVerdict(subject, msg)
	verdict, outdated := socket.byStoredEntry(verdict, subject, msg)
	verdict = lastFrameStep(verdict, msg.Data, true, socket.session, socket.sockets.logger)
	socket.endUnknownNaks(verdict)
	if verdict.action != framePass {
		socket.withhold(msg, subject, verdict, cause)
		if outdated {
			socket.end(relaySocketCloseExpired, relaySocketReasonExpired)
		}
		return
	}
	for key := range msg.Header {
		if strings.EqualFold(key, bus.RelayHeaderScopeSubject) || strings.EqualFold(key, bus.RelayHeaderProjects) {
			delete(msg.Header, key)
		}
	}
	if pending := socket.pendingGap.Swap(0); pending != 0 {
		reason := bus.RelayGapReason(pending - 1)
		if marked, own := bus.RelayGapOf(msg.Header); marked {
			reason = bus.JoinRelayGap(true, reason, own)
		}
		bus.MarkRelayGap(msg.Header, reason)
	}
	if verdict.projected != nil {
		projected := *msg
		projected.Data = verdict.data(msg.Data)
		msg = &projected
	}
	socket.enqueue(sid, msg)
}

func (s *relaySockets) entryProjects(session string) []string {
	if s.entries == nil {
		return nil
	}
	entry, err := s.entries.sessions.Get(session)
	if err != nil {
		return nil
	}
	return entry.Projects
}

func (socket *relaySocket) byStoredEntry(verdict frameVerdict, subject string, msg *nats.Msg) (_ frameVerdict, outdated bool) {
	entries := socket.sockets.entries
	if entries == nil || verdict.action != frameDrop {
		return verdict, false
	}
	var place storedMessagePlace
	if _, seq, streamID, err := relayNoticeIdentity(msg.Header); err == nil {
		place = storedMessagePlace{streamID: streamID, seq: seq}
	}
	covered := entries.cover(place)
	entry, err := entries.sessions.Get(socket.session)
	if err != nil {
		return frameGivesBack(), false
	}
	byEntry := &relaySocket{sockets: socket.sockets, session: socket.session, repositories: socket.repositories,
		admitted: ciphertoken.Caller{Projects: entry.Projects}}
	stored, _ := byEntry.frameVerdict(subject, msg)
	switch {
	case stored.action == framePass:
		return frameGivesBack(), !sameProjects(entry.Projects, socket.entryAtOpen)
	case !covered:
		entries.ask(place)
	case stored.action == frameDrop && !entries.sessions.Narrowing(entry):
		return verdict, false
	}
	return frameGivesBack(), false
}

func (socket *relaySocket) withhold(msg *nats.Msg, subject string, verdict frameVerdict, cause error) {
	answer := bus.RelayReplyDone
	marked, gapReason := bus.RelayGapOf(msg.Header)
	switch {
	case verdict.action == frameEnd:
		if marked {
			socket.owePendingGap(gapReason)
		}
	case verdict.action == frameAnswerUnknown, verdict.action == frameHold, verdict.action == frameGiveBack, marked:
		answer = bus.RelayReplyNak
	}
	switch {
	case laneRefusal(verdict.reason):
		socket.sockets.laneRefused.Inc([2]string{"reason", verdict.reason}, [2]string{"path", laneRefusedSocketNotice})
		subject = verdict.storedSubject
	case answer == bus.RelayReplyDone && socket.repositories != nil:
		socket.repositories.withheld.Inc([2]string{"reason", verdict.reason})
	}
	switch {
	case verdict.action == frameGiveBack:
	case verdict.action == frameHold:
		socket.logNoticeHold(msg, subject, verdict.reason, answer, cause)
	case verdict.action != frameAnswerUnknown:
		socket.sockets.logger.Info("listener: the relay socket withheld a frame from its session",
			slog.String("session_id", socket.session), slog.String("subject", subject), slog.String("reason", verdict.reason), slog.String("answer", answer))
	case socket.unknownNaks.Add(1) == 1:
		socket.sockets.logger.Info("listener: the relay socket withheld a frame from its session for want of a fresh repository answer; it answers each such frame nak, unlogged, until a fresh answer decides a GitHub frame of its session, which is logged",
			slog.String("session_id", socket.session), slog.String("subject", subject), slog.String("reason", verdict.reason), slog.String("answer", answer))
	}
	withheld := &nats.Msg{Subject: msg.Reply, Header: nats.Header{}, Data: []byte(answer)}
	if verdict.action != frameGiveBack {
		withheld.Header.Set(relayHeaderAnswer, relayAnswerWithheld)
		withheld.Header.Set(relayHeaderAnswerReason, verdict.reason)
	}
	withheld.Header.Set(relayHeaderWithheld, "true")
	withheld.Header.Set(relayHeaderSending, cmp.Or(msg.Header.Get(relayHeaderSending), "1"))
	if err := socket.sockets.client.Connection().PublishMsg(withheld); err != nil {
		socket.sockets.logger.Warn("listener: the relay socket could not answer a frame it withheld; the relay sends it again",
			slog.String("session_id", socket.session), slog.String("error", bus.Reconnecting(err).Error()))
	}
}

func (socket *relaySocket) owePendingGap(reason bus.RelayGapReason) {
	for {
		held := socket.pendingGap.Load()
		joined := uint32(bus.JoinRelayGap(held != 0, bus.RelayGapReason(max(held, 1)-1), reason)) + 1
		if socket.pendingGap.CompareAndSwap(held, joined) {
			return
		}
	}
}

func (socket *relaySocket) endUnknownNaks(verdict frameVerdict) {
	if !verdict.answered {
		return
	}
	if naked := socket.unknownNaks.Swap(0); naked > 0 {
		socket.sockets.logger.Info("listener: the relay socket decides its session's GitHub frames by a fresh repository answer again",
			slog.String("session_id", socket.session), slog.Int64("given_back", naked))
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
		if socket.ended.Load() || errors.Is(err, websocket.ErrCloseSent) {
			return errRelaySocketEnded
		}
		return err
	}
	return nil
}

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

func (socket *relaySocket) refuse(sid *int64, code string) {
	if err := socket.write(relayErrFrame{Op: "err", SID: sid, Code: code}); err != nil && !errors.Is(err, errRelaySocketEnded) {
		socket.end(0, "")
	}
}

func (socket *relaySocket) endNATS(step string, err error) {
	socket.sockets.logger.Warn(relaySocketNATSEnd(err),
		slog.String("session_id", socket.session), slog.String("step", step), slog.String("error", bus.Reconnecting(err).Error()))
	socket.end(websocket.CloseTryAgainLater, relaySocketReasonNATSUnavailable)
}

func relaySocketNATSEnd(err error) string {
	switch {
	case errors.Is(err, nats.ErrConnectionDraining), errors.Is(err, nats.ErrConnectionClosed):
		return "listener: the relay socket found the listener's NATS client draining or closed; it is closed"
	case errors.Is(err, nats.ErrMaxPayload):
		return "listener: the relay socket could not publish a payload larger than NATS allows; it is closed"
	}
	return "listener: the relay socket could not reach NATS; it is closed"
}

func (socket *relaySocket) end(code int, reason string) { socket.endRecorded(code, reason, code) }

func (socket *relaySocket) endRecorded(code int, reason string, recorded int) {
	socket.endOnce.Do(func() {
		if socket.observation != nil {
			socket.observation.ended(socket.sockets.now(), code, reason)
		}
		socket.sockets.records.socketClosed(socket.pairing, socket.session, recorded, reason)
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
		if err := socket.sockets.writeControl(socket.conn, websocket.CloseMessage, websocket.FormatCloseMessage(code, reason), deadline); err != nil {
			_ = socket.conn.Close()
			return
		}
		time.AfterFunc(time.Until(deadline), func() { _ = socket.conn.Close() })
	})
}

func (socket *relaySocket) watch() {
	s := socket.sockets
	var ticks <-chan time.Time
	var ticker *time.Ticker
	var watchTimer clock.Timer
	var nextWatch time.Time
	if s.clock == nil {
		ticker = time.NewTicker(s.relaySocketCheckEvery)
		ticks = ticker.C
	} else {
		nextWatch = s.clock.Now().Add(s.relaySocketCheckEvery)
		watchTimer = s.clock.NewTimerAt(nextWatch)
		ticks = watchTimer.C()
	}
	var expiry <-chan time.Time
	var expiryTimer clock.Timer
	nextExpiry := socket.expires
	if !nextExpiry.IsZero() {
		expiryTimer = s.newExpiryTimer(nextExpiry.Sub(s.now()))
		expiry = expiryTimer.C()
	}
	var ordinal uint64
	if socket.observation != nil {
		ordinal = 1
	}
	defer func() {
		if ticker != nil {
			ticker.Stop()
		}
		if watchTimer != nil {
			watchTimer.Stop()
		}
		if expiryTimer != nil {
			expiryTimer.Stop()
		}
		if socket.observation != nil {
			socket.observation.emit(observationSocketWatchExited, ordinal, s.now(), time.Time{}, time.Time{})
		}
	}()
	if socket.observation != nil {
		socket.observation.emit(observationSocketCheckArmed, ordinal, s.now(), nextWatch, nextExpiry)
	}
	for {
		tookWatch := false
		select {
		case <-socket.done:
			return
		case <-ticks:
			tookWatch = true
		case <-expiry:
			expiry, nextExpiry = nil, time.Time{}
		}
		code, reason := socket.verdict()
		if code == 0 && !socket.subscribed() {
			code, reason = websocket.CloseTryAgainLater, relaySocketReasonNATSUnavailable
		}
		if code != 0 {
			socket.end(code, reason)
		}
		if socket.observation != nil {
			socket.observation.emit(observationSocketCheckCompleted, ordinal, s.now(), time.Time{}, time.Time{})
		}
		if socket.ended.Load() {
			return
		}
		socket.ping()
		if tookWatch && watchTimer != nil {
			now := s.clock.Now()
			for !nextWatch.After(now) {
				nextWatch = nextWatch.Add(s.relaySocketCheckEvery)
			}
			watchTimer.ResetAt(nextWatch)
		}
		if socket.observation != nil {
			ordinal++
			socket.observation.emit(observationSocketCheckArmed, ordinal, s.now(), nextWatch, nextExpiry)
		}
	}
}

func (socket *relaySocket) ping() {
	if !socket.pinging.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer socket.pinging.Store(false)
		if err := socket.sockets.writeControl(socket.conn, websocket.PingMessage, nil, time.Now().Add(socket.sockets.writeWait)); err != nil && !errors.Is(err, websocket.ErrCloseSent) && !socket.ended.Load() {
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

func (socket *relaySocket) verdict() (code int, reason string) {
	ctx, cancel := socket.sockets.checkContext()
	defer cancel()
	if socket.observation != nil {
		defer func() { socket.observation.checked(ctx, reason) }()
	}
	verifier := socket.sockets.brokers.verifier.Load()
	caller, until, err := verifier.LiveUntil(ctx, socket.check)
	var why string
	switch {
	case err == nil:
		if !until.IsZero() && !socket.sockets.now().Before(until) {
			return relaySocketCloseExpired, relaySocketReasonExpired
		}
		if caller.Held {
			socket.sockets.logger.Warn("listener: the broker answers the relay socket's person held; it is closed",
				slog.String("session_id", socket.session), slog.String("reason", relaySocketReasonMembershipHeld))
			return relaySocketCloseRefused, relaySocketReasonMembershipHeld
		}
		if sameRelayCaller(caller, socket.admitted) {
			if asked := askedBy(caller, true, socket.session); socket.sockets.delivery.lastSide(socket.session, &asked.told).Side == sessionpath.NotOld {
				return websocket.CloseTryAgainLater, relaySocketReasonPathElsewhere
			}
			return 0, ""
		}
		why = "the broker's answer names another caller than the socket was opened as"
	case errors.Is(err, ciphertoken.ErrExpiring):
		return relaySocketCloseExpired, relaySocketReasonExpired
	case errors.Is(err, ciphertoken.ErrNotActive):
		if !socket.expires.IsZero() && !socket.sockets.now().Before(socket.expires) {
			return relaySocketCloseExpired, relaySocketReasonExpired
		}
		why = err.Error()
	case errors.Is(err, ciphertoken.ErrNotASession), errors.Is(err, ciphertoken.ErrKeyMismatch):
		why = err.Error()
	case errors.Is(err, ciphertoken.ErrStandingLapsed):
		socket.sockets.logger.Warn("listener: whether the relay socket's person may still act could not be read; it is closed",
			slog.String("session_id", socket.session), slog.String("reason", relaySocketReasonDeadlinePassed))
		return websocket.CloseTryAgainLater, relaySocketReasonDeadlinePassed
	default:
		socket.sockets.logger.Warn(relaySocketBrokerEnd(err),
			slog.String("session_id", socket.session), slog.String("reason", brokerTokenReason(err)))
		return websocket.CloseTryAgainLater, relaySocketReasonBrokerUnavailable
	}
	socket.sockets.logger.Warn("listener: the relay socket's token no longer admits it; it is closed",
		slog.String("session_id", socket.session), slog.String("why", why))
	return relaySocketCloseRefused, relaySocketReasonRefused
}

func relaySocketBrokerEnd(err error) string {
	if _, unread := errors.AsType[*ciphertoken.AccountTokenError](err); unread {
		return "listener: the relay socket could not read the listener's account token, so it could not ask the broker about its token; it is closed"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "listener: the relay socket's wait for the broker's answer about its token ran out; it is closed"
	}
	return "listener: the relay socket could not ask the broker about its token; it is closed"
}

func sameRelayCaller(answer, admitted ciphertoken.Caller) bool {
	return answer.Session == admitted.Session && answer.Person == admitted.Person && answer.Service == admitted.Service &&
		answer.ProjectScope == admitted.ProjectScope && answer.ReadOnly == admitted.ReadOnly &&
		slices.Equal(answer.Projects, admitted.Projects)
}
