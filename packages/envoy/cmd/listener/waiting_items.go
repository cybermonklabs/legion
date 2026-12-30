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
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// waiting_items.go keeps an item past the age at which it would end, while the item waits only because an answer is missing
// (bus.ErrAuthorizationAnswerMissing). What waits stands in bus.WaitingItemsBucket and in no listener's memory, so a restart
// loses none of it and any listener of the cluster hands it out. A refusal, and an error about one item, are answers: such an
// item stays where it is and ends as it did before.

// waitingSessionAge is how old a session's item is when it moves: the hour that is left lets the consumer deliver the item
// again many times, so a store that refuses one try gets others.
const waitingSessionAge = bus.NotificationsMaxAge - time.Hour

var waitingSessionAgeBuild string

var listenerWaitingSessionAge = listenerBuildDuration("waitingSessionAgeBuild", waitingSessionAgeBuild, waitingSessionAge)

// waitingRoleMargin is how long before the end of its window a role's copy moves: two passes of the sweep that walks the
// lanes, so that a copy which one pass leaves is not past its window at the next.
const waitingRoleMargin = 2 * roleWakeInterval

const waitingHandOutInterval = 30 * time.Second

var waitingHandOutIntervalBuild string

var listenerWaitingHandOutInterval = listenerBuildDuration("waitingHandOutIntervalBuild", waitingHandOutIntervalBuild, waitingHandOutInterval)

// waitingHandOutMisses is how many items one pass may find still without an answer before it ends. The next pass goes on
// after the last of them, so items that nobody can judge hold up no other item.
const waitingHandOutMisses = 16

const (
	waitingMoveTimeout = 20 * time.Second
	waitingSlowMove    = time.Second
	waitingSlowPause   = 10 * time.Second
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

// waitingItem is a stored message together with the one receiver that it waits for.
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

// storedWaitingItem has no header where the block cannot be read, as every other reader of the message has none.
func storedWaitingItem(receiver string, stored bus.StoredMessage) waitingItem {
	header, _ := nats.DecodeHeadersMsg(stored.HeaderBlock)
	return waitingItem{receiver: receiver, subject: stored.Subject, msgID: stored.MsgID, seq: stored.Sequence, at: stored.Time, header: header, data: stored.Data}
}

// key is the same for every listener that moves this message for this receiver, and names neither.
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

// messageHeader leaves out what belongs to one store of a message: the server's headers and those of heldHeader.
func messageHeader(header nats.Header) nats.Header {
	own := nats.Header{}
	maps.Copy(own, header)
	maps.DeleteFunc(own, func(name string, _ []string) bool {
		name = strings.ToLower(name)
		return strings.HasPrefix(name, "nats-") || strings.HasPrefix(name, "envoy-waits-")
	})
	return own
}

// heldWaitingItem reads an item back. It refuses one whose key is not its own, since whatever the bucket holds goes out on
// the subject that the item names.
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

// again is how the item goes back to the stream. It goes under an id of its own, since the stream drops an id that it has
// seen for as long as it keeps messages, and with a window that starts now. A role's copy goes back to its lane. A session's
// item goes on the session's own subject, and names the subject that it came by as its origin, so its relay judges it by that
// one too, and no other session that follows the subject gets it a second time.
func (w waitingItem) again(held bus.WaitingItem, now time.Time) (subject string, header nats.Header, msgID string) {
	header = messageHeader(w.header)
	header.Set(bus.KeptSinceHeader, strconv.FormatInt(now.UnixMilli(), 10))
	sessionID, toSession := strings.CutPrefix(w.receiver, waitsForSession)
	if !toSession {
		return w.subject, header, bus.WaitedKeptMsgID(w.msgID, held.Nonce())
	}
	// The notice lane trusts an origin of its own, so its frame keeps both subjects only by going back to the lane, which
	// takes no id but its writers'.
	if form, _, lane := native.ParseLaneMessageID(w.msgID); lane && bus.KeepOf(w.subject, w.header).Origin != w.subject {
		return w.subject, header, string(form) + "." + held.Nonce()
	}
	own := contracts.LegacyAgentSubject(sessionID)
	if w.subject != own {
		header.Set(native.HeaderOriginSubject, w.subject)
	}
	return own, header, "envoy.waited." + held.Nonce()
}

// waitingItems is what a listener does with an item that waits past its age. keep is nil on a listener that can keep none.
type waitingItems struct {
	keep        func(ctx context.Context, item waitingItem) error
	store       *bus.WaitingItems
	moves       *metrics.Counter
	unreachable *metrics.Gauge
	logger      *logging.Logger
	resumes     atomic.Int64
}

func newWaitingItems(met *metrics.Registry, logger *logging.Logger) *waitingItems {
	return &waitingItems{logger: logger,
		moves: met.NewCounter("envoy_waiting_items_moves_total",
			"Items that wait because an answer is missing, by receiver (session or role) and result: kept, taken past its age limit or out of a role's lane; keep_failed, not stored, so that the item stays where it was and is tried again; handed_out, given back to the stream after the answer returned"),
		unreachable: met.NewGauge("envoy_waiting_items_unreachable",
			"1 while this listener could not read the store of the items that wait because an answer is missing at its last try, so it hands none out; 0 otherwise, and on an edge or a host's listener, which hands none out")}
}

// keepIn stores what waits in the bucket, as a listener whose own grant reaches it does.
func (w *waitingItems) keepIn(store *bus.WaitingItems) {
	w.store = store
	w.keep = func(ctx context.Context, item waitingItem) error {
		return store.Hold(ctx, item.key(), item.heldHeader(), item.data)
	}
}

// keepThrough has a listener of the cluster store what waits, as an edge listener does: its grant reaches no waiting item.
func (w *waitingItems) keepThrough(client *bus.Client, machineID string) {
	w.keep = func(ctx context.Context, item waitingItem) error {
		sessionID, _ := strings.CutPrefix(item.receiver, waitsForSession)
		return bus.AskEdgeWaiting(ctx, client, machineID, bus.EdgeWaitingRequest{Session: sessionID, StreamID: item.streamID, Sequence: item.seq})
	}
}

// ready is whether a move can be tried now. A walk asks it before it claims a copy, since a claim keeps every other walk from
// the lane, that of a listener that can store the copy included.
func (w *waitingItems) ready(clk clock.Clock) bool {
	return w != nil && w.keep != nil && clk.Now().UnixNano() >= w.resumes.Load()
}

// move answers whether item is stored, and only then may its caller give up its own copy.
func (w *waitingItems) move(ctx context.Context, clk clock.Clock, item waitingItem) bool {
	if !w.ready(clk) {
		return false
	}
	ctx, cancel := clock.WithShownTimeout(clk, ctx, waitingMoveTimeout)
	defer cancel()
	started := clk.Now()
	err := w.keep(ctx, item)
	// A caller waits here in place of its other items, so a store that does not answer is left alone for a while.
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

// keepFrame moves a frame that its session's relay cannot judge, once the stream would drop the frame soon.
func (m *sessionRelays) keepFrame(ctx context.Context, sessionID, streamID string, msg bus.SessionMessage) bool {
	if m.cfg.now().Sub(msg.StoredAt) < listenerWaitingSessionAge || !m.cfg.waiting.move(ctx, m.clk(), sessionWaitingItem(sessionID, streamID, msg)) {
		return false
	}
	if err := msg.Ack(); err != nil {
		m.logger.Warn("listener could not acknowledge a frame that it keeps for a missing answer; the consumer delivers it again, and the store holds it once",
			slog.String("session_id", sessionID), slog.String("subject", msg.Subject), slog.String("error", err.Error()))
	}
	return true
}

// frameUnanswered is whether an answer is missing for msg now, so that nobody can say whether sessionID may have it.
func (m *sessionRelays) frameUnanswered(ctx context.Context, sessionID string, msg bus.SessionMessage) bool {
	return m.privateWithholds(sessionID, msg).unanswered || m.recipientWithholds(ctx, sessionID, msg).unanswered
}

// copyUnanswered is whether an answer is missing for a role's copy now. A vacant role has nobody to judge. Its copy waits for
// an answer only where the same answer keeps sessions from claiming the role.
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

// keptCopyWaits is whether a copy that is at the end of its window, or past it, waits only for a missing answer. A copy whose
// end was already claimed can have been reported ended, so it ends.
func (cfg listenerDeliveryHandlerConfig) keptCopyWaits(ctx context.Context, role, holder string, stored bus.StoredMessage, claim keptCopyClaim, judged keptCopyVerdict, now time.Time) bool {
	if cfg.waiting == nil || now.Add(waitingRoleMargin).Before(keptCopyDeadline(stored)) {
		return false
	}
	switch {
	case judged.step == keptCopyForward, judged.step == keptCopyWait:
	case judged.drop.reason == deadLetterExpired && claim.kind != keptCopyExpiryClaimed:
	default:
		return false
	}
	return cfg.copyUnanswered(ctx, role, holder, judged.item, stored.Keep.Origin)
}

// keepForEdge stores an item for the edge listener of machine. The edge can be broken into, so nothing that it says is taken:
// the item is read from the stream, and stored only where it is old enough to run out and goes to a session that is
// registered on that machine. Only what waits for Dispatch's answer waits on an edge.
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
	// The identity is read after the item, so an item of a stream that was made anew in between is refused.
	streamID, err := cfg.client.StreamID(ctx)
	if err != nil {
		return fmt.Errorf("read the stream's identity: %w", err)
	}
	if streamID != request.StreamID {
		return errors.New("the item is of another stream")
	}
	if cfg.now().Sub(stored.Time) < listenerWaitingSessionAge {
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

// waitingHandOut gives the items back once their answer has returned. from is only where the next pass starts: no pass
// depends on it, or on what an earlier one saw.
type waitingHandOut struct {
	cfg         listenerDeliveryHandlerConfig
	relays      *sessionRelays
	from        uint64
	failing     bool
	refusedTill time.Time
}

func startWaitingHandOut(ctx context.Context, cfg listenerDeliveryHandlerConfig, relays *sessionRelays) <-chan struct{} {
	handOut := &waitingHandOut{cfg: cfg, relays: relays}
	return startSweep(ctx, cfg.clk(), listenerWaitingHandOutInterval, sweepPhase(sweepPhaseSeed("waiting items"), listenerWaitingHandOutInterval), handOut.pass)
}

func (h *waitingHandOut) pass(ctx context.Context) {
	if h.cfg.privacy.current() == "" || h.cfg.now().Before(h.refusedTill) {
		return
	}
	next, misses := h.from, 0
	h.from = 0
	for ctx.Err() == nil {
		held, err := h.cfg.waiting.store.Next(ctx, next)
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
		h.cfg.logger.Warn("listener could not read the items that wait for a missing answer, so it hands none out",
			slog.String("bucket", bus.WaitingItemsBucket), slog.String("error", err.Error()))
	}
	h.failing = true
	h.cfg.waiting.unreachable.Set(1)
}

// handOut answers false where the item has to wait on. It decides nothing about the receiver but that an answer exists: the
// relay or the lane's walk judges the item anew when it delivers it.
func (h *waitingHandOut) handOut(ctx context.Context, held bus.WaitingItem) bool {
	item, err := heldWaitingItem(held)
	if err != nil {
		h.cfg.logger.Error("listener leaves an item in the store of waiting items that it cannot hand out",
			slog.String("key", held.Key), slog.Uint64("revision", held.Revision), slog.String("error", err.Error()))
		return false
	}
	role, toRole := strings.CutPrefix(item.receiver, waitsForRole)
	if h.waitsOn(ctx, item, role) {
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

// warnThatItemsEnd says once, on a listener that can keep no waiting item, that items end at their age after all. While
// everything is public no item waits for an answer, so it says nothing then.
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
