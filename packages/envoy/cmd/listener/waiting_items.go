package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/rolenotice"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	waitingSessionAge      = bus.NotificationsMaxAge - time.Hour
	waitingRoleMargin      = 2 * roleWakeInterval
	waitingHandOutInterval = 30 * time.Second
	waitingHandOutMisses   = 16
	waitingMoveTimeout     = 20 * time.Second
	waitingSlowMove        = time.Second
	waitingSlowPause       = 10 * time.Second
)

const (
	waitsForHeader     = "Envoy-Waits-For"
	waitsSubjectHeader = "Envoy-Waits-Subject"
	waitsMessageHeader = "Envoy-Waits-Message"
	waitsIDHeader      = "Envoy-Waits-Id"
)

const (
	waitsForSession = "session:"
	waitsForRole    = "role:"
)

type waitingItem struct {
	receiver string
	subject  string
	msgID    string
	streamID string
	seq      uint64
	at       time.Time
	header   nats.Header
	data     []byte
}

func sessionWaitingItem(sessionID, streamID string, msg bus.SessionMessage) waitingItem {
	return waitingItem{receiver: waitsForSession + sessionID, subject: msg.Subject, msgID: msg.Header.Get(nats.MsgIdHdr), streamID: streamID,
		seq: msg.StreamSeq, at: msg.StoredAt, header: msg.Header, data: msg.Data}
}

func storedWaitingItem(receiver string, stored bus.StoredMessage) waitingItem {
	header, _ := nats.DecodeHeadersMsg(stored.HeaderBlock)
	return waitingItem{receiver: receiver, subject: stored.Subject, msgID: stored.MsgID, seq: stored.Sequence, at: stored.Time, header: header, data: stored.Data}
}

func (w waitingItem) key() string {
	sum := sha256.Sum256([]byte(strings.Join([]string{w.receiver, w.subject, w.message()}, "\x00")))
	return hex.EncodeToString(sum[:])
}

func (w waitingItem) message() string {
	return strconv.FormatUint(w.seq, 10) + "." + strconv.FormatInt(w.at.UnixNano(), 10)
}

func (w waitingItem) heldHeader() nats.Header {
	header := messageHeader(w.header)
	header.Set(waitsForHeader, w.receiver)
	header.Set(waitsSubjectHeader, w.subject)
	header.Set(waitsMessageHeader, w.message())
	header.Set(waitsIDHeader, w.msgID)
	return header
}

func messageHeader(header nats.Header) nats.Header {
	own := nats.Header{}
	maps.Copy(own, header)
	maps.DeleteFunc(own, func(name string, _ []string) bool {
		name = strings.ToLower(name)
		return strings.HasPrefix(name, "nats-") || strings.HasPrefix(name, "envoy-waits-")
	})
	return own
}

func heldWaitingItem(held bus.WaitingItem) (waitingItem, error) {
	seq, nanos, found := strings.Cut(held.Header.Get(waitsMessageHeader), ".")
	sequence, seqErr := strconv.ParseUint(seq, 10, 64)
	at, atErr := strconv.ParseInt(nanos, 10, 64)
	item := waitingItem{receiver: held.Header.Get(waitsForHeader), subject: held.Header.Get(waitsSubjectHeader), msgID: held.Header.Get(waitsIDHeader),
		seq: sequence, at: time.Unix(0, at), header: messageHeader(held.Header), data: held.Data}
	if err := errors.Join(seqErr, atErr); err != nil || !found {
		return waitingItem{}, errors.New("a waiting item does not say which message it is")
	}
	if item.key() != held.Key {
		return waitingItem{}, errors.New("a waiting item's key is of another item")
	}
	return item, nil
}

func (w waitingItem) again(held bus.WaitingItem, now time.Time) (subject string, header nats.Header, msgID string) {
	header = messageHeader(w.header)
	header.Set(bus.KeptSinceHeader, strconv.FormatInt(now.UnixMilli(), 10))
	sessionID, toSession := strings.CutPrefix(w.receiver, waitsForSession)
	if !toSession {
		return w.subject, header, bus.WaitedKeptMsgID(w.msgID, held.Nonce())
	}
	if form, _, lane := native.ParseLaneMessageID(w.msgID); lane && bus.KeepOf(w.subject, w.header).Origin != w.subject {
		return w.subject, header, string(form) + "." + held.Nonce()
	}
	own := contracts.LegacyAgentSubject(sessionID)
	if w.subject != own {
		header.Set(native.HeaderOriginSubject, w.subject)
	}
	return own, header, "envoy.waited." + held.Nonce()
}

type waitingItems struct {
	keep        func(ctx context.Context, item waitingItem) error
	store       *bus.WaitingItems
	moves       *metrics.Counter
	unreachable *metrics.Gauge
	logger      *logging.Logger
	resumes     atomic.Int64
}

func newWaitingItems(met *metrics.Registry, logger *logging.Logger) *waitingItems {
	moves := met.NewCounter("envoy_waiting_items_moves_total",
		"Items that wait because an answer is missing, by receiver (session or role) and result: kept, taken past its age limit or out of a role's lane; keep_failed, not stored, so that the item stays where it was and is tried again; handed_out, given back to the stream after the answer returned")
	for _, receiver := range []string{"session", "role"} {
		for _, result := range []string{"kept", "keep_failed", "handed_out"} {
			moves.Declare([2]string{"receiver", receiver}, [2]string{"result", result})
		}
	}
	return &waitingItems{logger: logger, moves: moves,
		unreachable: met.NewGauge("envoy_waiting_items_unreachable",
			"1 while this listener could not read every item of the store of the items that wait because an answer is missing at its last try, so an item can wait there after its answer returned; 0 otherwise, and on a listener that hands none out: an edge or a host's listener, or a standby")}
}

func (w *waitingItems) keepIn(store *bus.WaitingItems) {
	w.store = store
	w.keep = func(ctx context.Context, item waitingItem) error {
		return store.Hold(ctx, item.key(), item.heldHeader(), item.data)
	}
}

func (w *waitingItems) keepThrough(client *bus.Client, machineID string) {
	w.keep = func(ctx context.Context, item waitingItem) error {
		sessionID, _ := strings.CutPrefix(item.receiver, waitsForSession)
		return bus.AskEdgeWaiting(ctx, client, machineID, bus.EdgeWaitingRequest{Session: sessionID, StreamID: item.streamID, Sequence: item.seq})
	}
}

func (w *waitingItems) stores() bool { return w != nil && w.store != nil }

func (w *waitingItems) ready(clk clock.Clock) bool {
	return w != nil && w.keep != nil && clk.Now().UnixNano() >= w.resumes.Load()
}

func (w *waitingItems) move(ctx context.Context, clk clock.Clock, item waitingItem) bool {
	if !w.ready(clk) {
		return false
	}
	ctx, cancel := clock.WithShownTimeout(clk, ctx, waitingMoveTimeout)
	defer cancel()
	started := clk.Now()
	err := w.keep(ctx, item)
	if err != nil && clk.Now().Sub(started) >= waitingSlowMove {
		w.resumes.Store(clk.Now().Add(waitingSlowPause).UnixNano())
	}
	attrs := []slog.Attr{slog.String("receiver", item.receiver), slog.String("subject", item.subject), slog.Uint64("stream_seq", item.seq)}
	if err != nil {
		w.count(item, "keep_failed")
		w.logger.Warn("listener could not keep an item that waits for a missing answer; the item stays where it is and is tried again",
			append(attrs, slog.String("error", err.Error()))...)
		return false
	}
	w.count(item, "kept")
	w.logger.Info("listener keeps an item that waits for a missing answer past its age limit", attrs...)
	return true
}

func (w *waitingItems) count(item waitingItem, result string) {
	receiver, _, _ := strings.Cut(item.receiver, ":")
	w.moves.Inc([2]string{"receiver", receiver}, [2]string{"result", result})
}

func (m *sessionRelays) keepFrame(ctx context.Context, sessionID, streamID string, msg bus.SessionMessage) bool {
	if !m.cfg.waiting.ready(m.clk()) || m.cfg.now().Sub(msg.StoredAt) < waitingSessionAge ||
		!m.cfg.waiting.move(ctx, m.clk(), sessionWaitingItem(sessionID, streamID, msg)) {
		return false
	}
	m.settleWithheld(sessionID, streamID, msg.StreamSeq)
	if err := msg.Ack(); err != nil {
		m.logger.Warn("listener could not acknowledge a frame that it keeps for a missing answer; the consumer delivers it again, and the store holds it once",
			slog.String("session_id", sessionID), slog.String("subject", msg.Subject), slog.String("error", err.Error()))
		return true
	}
	m.endRefusal(sessionID, streamID, msg.StreamSeq, relayRefusalEndWaits)
	return true
}

func (m *sessionRelays) frameUnanswered(ctx context.Context, sessionID string, msg bus.SessionMessage) bool {
	return m.privateWithholds(sessionID, msg).unanswered || m.recipientWithholds(ctx, sessionID, msg).unanswered
}

func (cfg listenerDeliveryHandlerConfig) copyUnanswered(ctx context.Context, role, holder string, item contracts.Envelope, origin string) bool {
	if holder == "" {
		if cfg.private == nil {
			return false
		}
		claim, _ := contracts.RoleClaimOf(role)
		_, err := (&privateHold{source: cfg.private, acts: true}).refuses(claim.Project)
		return errors.Is(err, bus.ErrAuthorizationAnswerMissing)
	}
	_, err := cfg.keptRecipientAllows(ctx, holder, item, origin)
	return errors.Is(err, bus.ErrAuthorizationAnswerMissing)
}

func (cfg listenerDeliveryHandlerConfig) keptCopyWaits(ctx context.Context, role, holder string, stored bus.StoredMessage, claim keptCopyClaim, judged keptCopyVerdict, now time.Time) bool {
	if cfg.waiting == nil || now.Add(waitingRoleMargin).Before(keptCopyDeadline(stored)) {
		return false
	}
	switch {
	case judged.step == keptCopyForward, judged.step == keptCopyWait:
	case judged.drop.Reason == rolenotice.Expired && claim.kind != keptCopyExpiryClaimed:
	default:
		return false
	}
	return cfg.copyUnanswered(ctx, role, holder, judged.item, stored.Keep.Origin)
}

func (cfg listenerDeliveryHandlerConfig) keepForEdge(ctx context.Context, machine string, request bus.EdgeWaitingRequest) error {
	entry, found, err := cfg.sessions.StoredByWriter(ctx, request.Session)
	if err != nil {
		return err
	}
	if !found || entry.MachineID == "" || bus.ListenerSpelling(entry.MachineID) != machine {
		return errors.New("the session is not registered on the machine that asks")
	}
	stored, err := cfg.client.StoredMessageAt(ctx, request.Sequence)
	if err != nil {
		return fmt.Errorf("read the item: %w", err)
	}
	streamID, err := cfg.client.StreamID(ctx)
	if err != nil {
		return fmt.Errorf("read the stream's identity: %w", err)
	}
	if streamID != request.StreamID {
		return errors.New("the item is of another stream")
	}
	if cfg.now().Sub(stored.Time) < waitingSessionAge {
		return errors.New("the item is not about to run out")
	}
	if reason := bus.LaneMessageRefusal(stored); reason != "" {
		return fmt.Errorf("the item is refused on its lane: %s", reason)
	}
	var envelope contracts.Envelope
	if err := decodeStoredEnvelope(stored.Data, &envelope); err != nil {
		return fmt.Errorf("read the item: %w", err)
	}
	if envelope.Source != "dispatch" {
		return errors.New("the item is not one that Dispatch judges")
	}
	addressed, err := cfg.reaches(ctx, request.Session, stored.Subject)
	if err != nil {
		return err
	}
	if !addressed {
		return errors.New("the item goes to another session")
	}
	if !cfg.waiting.move(ctx, cfg.clk(), storedWaitingItem(waitsForSession+request.Session, stored)) {
		return errors.New("the item was not stored")
	}
	return nil
}

func (cfg listenerDeliveryHandlerConfig) reaches(ctx context.Context, sessionID, subject string) (bool, error) {
	if len(store.MatchingTopics(bus.SessionOwnSubjects(sessionID), subject)) != 0 {
		return true, nil
	}
	interest, err := cfg.registry.ReadInterestFromLeader(ctx, sessionID)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the session's topics: %w", err)
	}
	return len(store.MatchingTopics(interest.Topics, subject)) != 0, nil
}

type waitingHandOut struct {
	cfg         listenerDeliveryHandlerConfig
	relays      *sessionRelays
	from        uint64
	failing     bool
	refusedTill time.Time
}

func startWaitingHandOut(ctx context.Context, cfg listenerDeliveryHandlerConfig, relays *sessionRelays) <-chan struct{} {
	handOut := &waitingHandOut{cfg: cfg, relays: relays}
	swept := startSweep(ctx, cfg.clk(), waitingHandOutInterval, sweepPhase(sweepPhaseSeed("waiting items"), waitingHandOutInterval), handOut.pass)
	done := make(chan struct{})
	go func() {
		defer close(done)
		<-swept
		cfg.waiting.unreachable.Set(0)
	}()
	return done
}

func (h *waitingHandOut) pass(ctx context.Context) {
	if h.cfg.privacy.current() == "" || h.cfg.now().Before(h.refusedTill) {
		return
	}
	next, misses := h.from, 0
	h.from = 0
	for ctx.Err() == nil {
		held, err := h.cfg.waiting.store.Next(ctx, next)
		if ctx.Err() != nil {
			return
		}
		h.reached(err)
		if err != nil {
			return
		}
		next = held.Revision + 1
		if h.handOut(ctx, held) {
			continue
		}
		if misses++; misses == waitingHandOutMisses {
			h.from = next
			return
		}
	}
}

func (h *waitingHandOut) reached(err error) {
	if err == nil || errors.Is(err, nats.ErrMsgNotFound) {
		if h.failing {
			h.cfg.logger.Info("listener reads the items that wait for a missing answer again", slog.String("bucket", bus.WaitingItemsBucket))
		}
		h.failing = false
		h.cfg.waiting.unreachable.Set(0)
		return
	}
	if errors.Is(err, bus.ErrPublishDenied) {
		h.refusedTill = h.cfg.now().Add(bus.PrivateProjectsNoGrantBackoff)
	}
	if !h.failing {
		h.cfg.logger.Warn("listener could not read every item that waits for a missing answer, so an item can wait on after its answer returned",
			slog.String("bucket", bus.WaitingItemsBucket), slog.String("error", err.Error()))
	}
	h.failing = true
	h.cfg.waiting.unreachable.Set(1)
}

func (h *waitingHandOut) handOut(ctx context.Context, held bus.WaitingItem) bool {
	item, err := heldWaitingItem(held)
	if err != nil {
		h.cfg.logger.Error("listener leaves an item in the store of waiting items that it cannot hand out",
			slog.String("key", held.Key), slog.Uint64("revision", held.Revision), slog.String("error", err.Error()))
		return false
	}
	role, toRole := strings.CutPrefix(item.receiver, waitsForRole)
	if h.waitsOn(ctx, item, role) || ctx.Err() != nil {
		return false
	}
	subject, header, msgID := item.again(held, h.cfg.now())
	attrs := []slog.Attr{slog.String("receiver", item.receiver), slog.String("subject", item.subject), slog.Uint64("stream_seq", item.seq)}
	if err := h.cfg.waiting.store.HandOut(ctx, held, subject, header, msgID); err != nil {
		h.cfg.logger.Warn("listener could not give a waiting item back to the stream and take it out of its store; it tries again",
			append(attrs, slog.String("error", err.Error()))...)
		return false
	}
	h.cfg.waiting.count(item, "handed_out")
	h.cfg.logger.Info("listener gave back an item that waited for a missing answer", attrs...)
	if toRole {
		startHandover(h.cfg, role, runKeptRoleDrain)
	}
	return true
}

func (h *waitingHandOut) waitsOn(ctx context.Context, item waitingItem, role string) bool {
	if sessionID, toSession := strings.CutPrefix(item.receiver, waitsForSession); toSession {
		return h.relays.frameUnanswered(ctx, sessionID, bus.SessionMessage{Subject: item.subject, Header: item.header, Data: item.data, StreamSeq: item.seq, StoredAt: item.at})
	}
	var envelope contracts.Envelope
	if err := decodeStoredEnvelope(item.data, &envelope); err != nil {
		return false
	}
	readCtx, cancel := clock.WithShownTimeout(h.cfg.clk(), ctx, roleKeepHolderBound())
	defer cancel()
	resolved, err := roles.ResolveHolder(readCtx, leaderRoleClaims{h.cfg.registry}, cachedThenLeaderHolderSessions{h.cfg.sessions, h.cfg.clk()}, role)
	if err != nil {
		return true
	}
	holder := ""
	if resolved.State == roles.Live {
		holder = resolved.Holder
	}
	return h.cfg.copyUnanswered(ctx, role, holder, envelope, bus.KeepOf(item.subject, item.header).Origin)
}

func warnThatItemsEnd(ctx context.Context, clk clock.Clock, privacy *privacyAnswer, logger *logging.Logger) <-chan struct{} {
	ctx, said := context.WithCancel(ctx)
	return startSweep(ctx, clk, privacyAnswerRefresh, 0, func(context.Context) {
		if privacy.current() != bus.PrivacyAnswerRestricted {
			return
		}
		logger.Error("a project is private or a person is limited, and this host's listener can keep no item that waits for a missing answer: such an item ends after 72 hours. Run a listener with a NATS user of its own in its place",
			slog.String("setting", bus.ListenerRoleEnvVar+"="+bus.ListenerRoleHost))
		said()
	})
}
