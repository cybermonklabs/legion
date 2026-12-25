package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/store"
)

const takeoverRecordLife = roleKeepWindow

const takeoverRecordWindow = time.Second

var errTakeoverUnrecorded = errors.New("the takeover record of this claim did not store, so the claim was not written")

func takeoverRecordUnanswered(err error) bool {
	var unrecorded takeoverUnrecordedError
	if !errors.As(err, &unrecorded) {
		return false
	}
	cause := unrecorded.err
	return !errors.Is(cause, bus.ErrStreamFull) && !errors.Is(cause, bus.ErrPublishDenied) && !errors.Is(cause, bus.ErrRefused)
}

type takeoverUnrecordedError struct {
	previous string
	err      error
}

func (e takeoverUnrecordedError) Error() string {
	return fmt.Sprintf("%s (previous holder %s): %s", errTakeoverUnrecorded, e.previous, e.err)
}

func (e takeoverUnrecordedError) Is(target error) bool { return target == errTakeoverUnrecorded }

func (e takeoverUnrecordedError) Unwrap() error { return e.err }

func takeoverRefusalText(err error, named bool) string {
	message := err.Error()
	if !errors.Is(err, errTakeoverUnrecorded) {
		return message
	}
	if !named {
		message = errTakeoverUnrecorded.Error()
	}
	if takeoverRecordUnanswered(err) {
		message = fmt.Sprintf("%s: %s", busUnansweredPrefix, message)
	}
	return message
}

var takeoverUnrecordedWarnings = struct {
	mu   sync.Mutex
	last map[string]time.Time
	held map[string]int
}{last: map[string]time.Time{}, held: map[string]int{}}

const takeoverWarningForget = 10 * time.Minute

func warnTakeoverUnrecorded(logger *logging.Logger, now time.Time, role, claimant string, err error) {
	var refused takeoverUnrecordedError
	previous := ""
	if errors.As(err, &refused) {
		previous = refused.previous
	}
	w := &takeoverUnrecordedWarnings
	w.mu.Lock()
	if last, ok := w.last[role]; ok && now.Sub(last) < time.Minute {
		w.held[role]++
		w.mu.Unlock()
		return
	}
	held := w.held[role]
	w.last[role], w.held[role] = now, 0
	for other, at := range w.last {
		if now.Sub(at) >= takeoverWarningForget {
			delete(w.last, other)
			delete(w.held, other)
		}
	}
	w.mu.Unlock()
	logger.Warn("listener role claim refused: the takeover record of the claim did not store, so the role stays with its holder",
		slog.String("role", role),
		slog.String("previous_session_id", previous),
		slog.String("session_id", claimant),
		slog.Int("held_back", held),
		slog.String("error", err.Error()))
}

const keptFrameMark = ":frame:"

func takenFrameMsgID(dedupeKey, role string, seq uint64) string {
	return bus.KeptMsgID(dedupeKey, role) + keptFrameMark + strconv.FormatUint(seq, 10)
}

func takenFrameOf(msgID, role string) (key string, seq uint64, ok bool) {
	suffix := ":" + bus.KeptRoleSubject(role) + keptFrameMark
	at := strings.LastIndex(msgID, suffix)
	if at <= 0 {
		return "", 0, false
	}
	seq, err := strconv.ParseUint(msgID[at+len(suffix):], 10, 64)
	if err != nil {
		return "", 0, false
	}
	return msgID[:at], seq, true
}

func takenFrameDedupeKey(dedupeKey string, seq uint64) string {
	sum := sha256.Sum256([]byte(dedupeKey + keptFrameMark + strconv.FormatUint(seq, 10)))
	prefix := takenFrameKeyPrefix
	if strings.HasPrefix(dedupeKey, bus.PublishDedupePrefix) {
		prefix = bus.PublishDedupePrefix
	}
	return prefix + hex.EncodeToString(sum[:16])
}

const takenFrameKeyPrefix = "agent.takeover."

func takenFrameOriginal(item contracts.Envelope, msgID, role string) contracts.Envelope {
	key, seq, ok := takenFrameOf(msgID, role)
	if !ok || item.DedupeKey != takenFrameDedupeKey(key, seq) {
		return item
	}
	original := item
	original.DedupeKey = key
	return original
}

type takeoverFaultSet struct {
	beforeClaimTry      func(role, previous string) error
	skipClaimHandover   func(role string) bool
	beforeCopy          func(role, previous string, frameSeq uint64) error
	beforeRecordWrite   func(role, previous string, next uint64, finished bool)
	floorRead           func(previous string) error
	mailCheckRead       func(ctx context.Context, previous string) error
	relayClaimRead      func(role string) error
	relayCopy           func(role string, frameSeq uint64) error
	claimRecordWrite    func(role, previous string) error
	handoverRecordWrite func(role, previous, successor string) error
	beforeWithdraw      func(role string, frameSeq uint64)
	withdrawPublish     func(role string) error
	lateCopyPublish     func(role string, frameSeq uint64) error
	lateMarkRead        func(role string, keptSeq uint64) error
	withdrawalRead      func(role string, frameSeq uint64) error
	recoveryHolderLive  func(role, holder string)
}

type takeoverFaultHooks struct {
	set      atomic.Pointer[takeoverFaultSet]
	storedAt atomic.Pointer[func(subject string, seq uint64, at time.Time) time.Time]
}

func (h *takeoverFaultHooks) faults() *takeoverFaultSet {
	if h != nil {
		if set := h.set.Load(); set != nil {
			return set
		}
	}
	return &takeoverFaultSet{}
}

func (h *takeoverFaultHooks) frameStoredAt(subject string, seq uint64, at time.Time) time.Time {
	if h != nil {
		if storedAt := h.storedAt.Load(); storedAt != nil {
			return (*storedAt)(subject, seq, at)
		}
	}
	return at
}

func (h *takeoverFaultHooks) withStoredAt(stored bus.StoredMessage) bus.StoredMessage {
	stored.Time = h.frameStoredAt(stored.Subject, stored.Sequence, stored.Time)
	return stored
}

type takeoverTries struct {
	cfg      listenerDeliveryHandlerConfig
	claimant string
	role     string
	replaced string
}

func (t *takeoverTries) beforeTry(ctx context.Context, read store.RoleClaim) error {
	previous := read.HolderSessionID
	t.replaced = ""
	if previous == "" || previous == t.claimant {
		return nil
	}
	t.replaced = previous
	if err := publishTakeover(ctx, t.cfg, t.role, previous); err != nil {
		return takeoverUnrecordedError{previous: previous, err: err}
	}
	if hook := t.cfg.takeoverFaults.faults().beforeClaimTry; hook != nil {
		return hook(t.role, previous)
	}
	return nil
}

// narrowFormerHolder narrows former, the session a claim of role by claimant has just taken the
// role from (takeoverTries.replaced), when role is a Legion controller role whose notice lane
// former's consumer may filter on (bus.ControllerNoticeLane); a claim of any other role leaves
// former's consumer alone, since no role lane is ever in a consumer filter. Its known-session
// record is written from its stored row (recordFollowedTopics), and its consumer is filtered on
// that row again (storedFilterWrite), as an unsubscribe does: the claim took the role's topic off
// the row, and the filter built from it drops the lane, since the claim, read from the role
// bucket stream's leader, names claimant now (storedRowFilter). The route runs it before it
// answers, so a notice published once the claim is answered reaches the new holder alone.
//
// Both run within ctx's deadline, the claim route's budget (sendRequestBudget): the record
// within ctx itself, and the filter on a context detached from the request, so a client that
// hangs up does not cut the write short, bounded by that same deadline and by
// sessionConsumerCallTimeout, the wait for former's session lock included (storedFilterWrite). So
// the window in which a notice on the lane can still reach former runs from the claim's write to,
// at the latest, the end of the claim route's budget, 3.5 s after the request arrived. Every end
// that may leave the lane on former's consumer - the lock not free in time, the row or the claim
// unread, a consumer call the server refused or did not answer, the fence ending on an older row -
// is logged here at WARN, naming role, lane, former and claimant, since the lane then stays on
// former's consumer until its next registration (a heartbeat, at most 90 s,
// contracts.SessionHeartbeat) or its relay's restart. The filter write does not read former's
// session entry, so a session this listener's cache does not hold is narrowed all the same, and a
// session with no consumer is answered as having none to narrow.
func narrowFormerHolder(ctx context.Context, d *listenerDeps, logger *logging.Logger, role, claimant, former string) {
	lane, controller := bus.ControllerNoticeLane(role)
	if !controller {
		return
	}
	recordFollowedTopics(ctx, d, former, sentSeries(d.checkCounters.RecordWrites, "term", "role_claim"), logger)
	narrowCtx := context.WithoutCancel(ctx)
	if deadline, bounded := ctx.Deadline(); bounded {
		var cancel context.CancelFunc
		narrowCtx, cancel = context.WithDeadline(narrowCtx, deadline)
		defer cancel()
	}
	if err := d.consumers.storedFilterWrite(narrowCtx, d.registry, d.sessions, former, filterAfterTakeover); err != nil {
		logger.Warn("listener role takeover left the former holder's consumer filter unnarrowed; the role's notice lane may reach that session until its next registration or relay restart",
			slog.String("role", role),
			slog.String("lane", lane),
			slog.String("session_id", former),
			slog.String("claimant_session_id", claimant),
			slog.String("error", err.Error()))
	}
}

func publishTakeover(ctx context.Context, cfg listenerDeliveryHandlerConfig, role, previous string) error {
	if cfg.edge != nil {
		return nil
	}
	if _, ok := bus.SessionConsumerName(previous); !ok {
		return nil
	}
	if refuse := cfg.takeoverFaults.faults().claimRecordWrite; refuse != nil {
		if err := refuse(role, previous); err != nil {
			return fmt.Errorf("record role %s's takeover from %s: %w", role, previous, err)
		}
	}
	writeCtx, cancel := clock.WithShownTimeout(cfg.clk(), ctx, sendRequestBound(takeoverRecordWindow))
	defer cancel()
	record := bus.TakeoverRecord{Role: role, Previous: previous, ClaimedAt: cfg.now().UnixMilli()}
	if err := cfg.client.WriteTakeoverRecord(writeCtx, bus.TakeoverSubject(role, previous, id.New()), record); err != nil {
		return fmt.Errorf("record role %s's takeover from %s: %w", role, previous, err)
	}
	return nil
}

func runTakenRoleDrain(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string) {
	if cfg.edge != nil {
		return
	}
	if skip := cfg.takeoverFaults.faults().skipClaimHandover; skip != nil && skip(role) {
		return
	}
	ctx, cancel := clock.WithShownTimeout(cfg.clk(), ctx, roleKeepHandoverWindow)
	defer cancel()
	reportKeptRoleDrain(cfg, role, handOverTakenRole(ctx, cfg, role))
}

func handOverTakenRole(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string) error {
	if err := runTakenRolePasses(ctx, cfg, role); err != nil {
		return err
	}
	guard := &keptRoleGuard{take: func(ctx context.Context) (func(), bool) { return cfg.roleKeepDrains.hold(ctx, role) }}
	if !guard.retake(ctx) {
		return ctx.Err()
	}
	defer guard.letGo()
	return handOverKeptRole(ctx, cfg, role, cfg.now, guard)
}

func runTakenRolePasses(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string) error {
	for {
		records, err := passRecords(ctx, cfg, role)
		if lostConnection(err) == nil {
			if err != nil {
				cfg.logger.Warn("listener takeover copy could not read the role's takeover records",
					slog.String("role", role),
					slog.String("error", err.Error()))
			}
			if _, err = runTakeoverPasses(ctx, cfg, records); err == nil {
				return nil
			}
		}
		if !bus.Reconnected(ctx, err) {
			return err
		}
	}
}

func passRecords(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string) ([]bus.StoredTakeoverRecord, error) {
	if holds, err := cfg.holdsConsumerGrant(ctx); err != nil || !holds {
		return nil, err
	}
	return cfg.client.TakeoverRecords(ctx, role)
}

func runTakeoverPasses(ctx context.Context, cfg listenerDeliveryHandlerConfig, records []bus.StoredTakeoverRecord) (bool, error) {
	var mayHaveCopied bool
	for _, stored := range records {
		for !stored.Record.Finished && ctx.Err() == nil {
			result, err := runTakeoverPass(ctx, cfg, stored)
			mayHaveCopied = mayHaveCopied || result.mayHaveCopied
			if lostConnection(err) != nil {
				return mayHaveCopied, err
			}
			if err != nil {
				refused := errors.Is(err, bus.ErrConsumerNotGranted)
				level := slog.LevelWarn
				if refused || errors.Is(err, bus.ErrTakeoverRecordMoved) {
					level = slog.LevelDebug
				}
				cfg.logger.LogEvent(level, "listener takeover copy pass failed; the next pass goes on from its record",
					slog.String("role", stored.Record.Role),
					slog.String("previous_session_id", stored.Record.Previous),
					slog.String("record", stored.Subject),
					slog.String("error", err.Error()))
				if refused {
					return mayHaveCopied, nil
				}
				break
			}
			stored = result.record
			if result.done {
				break
			}
		}
	}
	return mayHaveCopied, nil
}

const takeoverRecordRefresh = 15 * time.Minute

type takeoverPassResult struct {
	record        bus.StoredTakeoverRecord
	done          bool
	mayHaveCopied bool
}

func runTakeoverPass(ctx context.Context, cfg listenerDeliveryHandlerConfig, stored bus.StoredTakeoverRecord) (takeoverPassResult, error) {
	record := stored.Record
	successor, handover := bus.TakeoverSuccessor(stored.Subject)
	started := cfg.now()
	life, lifeFrom := takeoverRecordLife, time.UnixMilli(record.ClaimedAt)
	if handover {
		life, lifeFrom = handoverRecordLife, takeoverBase(record)
	}
	lifeOver := started.Sub(lifeFrom) > life
	result := takeoverPassResult{record: stored}
	written := func(record bus.TakeoverRecord, done bool, err error) (takeoverPassResult, error) {
		sequence, writeErr := writeTakeoverRecord(ctx, cfg, stored, record)
		if err := errors.Join(err, writeErr); err != nil {
			return result, err
		}
		result.record = bus.StoredTakeoverRecord{Subject: stored.Subject, Sequence: sequence, Record: record, Written: started}
		result.done = done
		return result, nil
	}
	settle := func(record bus.TakeoverRecord, done bool, err error) (takeoverPassResult, error) {
		if record == stored.Record && started.Sub(stored.Written) < takeoverRecordRefresh {
			result.done = done && err == nil
			return result, err
		}
		return written(record, done, err)
	}
	setBack := func(verdict passVerdict, copied, handed int) (takeoverPassResult, error) {
		writes := true
		switch {
		case lifeOver && !(handover && verdict == passWaits):
			record.Finished = true
		case record.Next != 0 || record.FloorMissed:
			record.Next, record.FloorMissed = 0, false
		default:
			writes = started.Sub(stored.Written) >= takeoverRecordRefresh
		}
		if handover && (copied+handed > 0 || (writes && verdict == passRefused)) {
			why := "the replaced session is live, so what it has not read stays its own"
			switch verdict {
			case passRefused:
				why = "the replaced session and the session that replaced it do not last register as one principal, so nothing more of the replaced session's is copied"
			case passPending:
				why = "the replaced session has no known-session record, so nothing more of the replaced session's is copied until a record shows both sessions register as one principal"
			}
			cfg.logger.Info("listener handover pass copied nothing more: "+why,
				slog.String("role", record.Role),
				slog.String("previous_session_id", record.Previous),
				slog.String("session_id", successor),
				slog.Int("copied", copied),
				slog.Int("handed_over", handed),
				slog.Bool("finished", record.Finished))
		}
		var pending error
		if verdict == passPending && !record.Finished {
			pending = handoverPending(ctx, cfg, record, successor, started, lifeFrom.Add(life))
		}
		if !writes {
			result.done = pending == nil
			return result, pending
		}
		if verdict == passWaits {
			record.HolderSeenAt = started.UnixMilli()
		}
		return written(record, true, pending)
	}
	agent := contracts.LegacyAgentSubject(record.Previous)
	bounded := lifeOver && !handover
	var last uint64
	if bounded {
		var err error
		last, err = cfg.client.LastStoredSequence(ctx, agent)
		if err != nil {
			return result, fmt.Errorf("read the end of %s: %w", agent, err)
		}
		if last == 0 || last < record.Next {
			record.Finished = true
			return settle(record, true, nil)
		}
	}
	holder, _, err := readRoleClaimHolder(ctx, cfg, record.Role)
	if err != nil {
		return result, fmt.Errorf("read role %s's claim: %w", record.Role, err)
	}
	var fence *handoverFence
	if handover {
		fence = &handoverFence{cfg: cfg, previous: record.Previous, successor: successor}
	}
	verdict := passCopies
	switch {
	case holder == record.Previous:
		verdict = passWaits
	case fence != nil:
		if verdict, err = fence.judge(ctx); err != nil {
			return result, err
		}
	}
	if verdict != passCopies {
		return setBack(verdict, 0, 0)
	}
	base := takeoverBase(record)
	next := record.Next
	if next == 0 {
		start, missed, err := takeoverStart(ctx, cfg, record, agent, base.Add(-maxRoleKeepWindow), handover)
		if err != nil {
			return result, err
		}
		if missed {
			record.FloorMissed = true
			return settle(record, true, nil)
		}
		if start == 0 {
			record.Finished = lifeOver
			return settle(record, true, nil)
		}
		next = start
	}
	copied, handed, reachedEnd := 0, 0, false
	var others []string
	defer func() {
		for _, role := range others {
			startHandover(cfg, role, runKeptRoleDrain)
		}
	}()
	stop := func(err error) (takeoverPassResult, error) {
		record.Next = next
		return settle(record, false, err)
	}
	beforeCopy := func(seq uint64) error {
		if hook := cfg.takeoverFaults.faults().beforeCopy; hook != nil {
			return hook(record.Role, record.Previous, seq)
		}
		return nil
	}
	for i, scanBound := 0, cfg.keptScanBound(); i < scanBound && (!bounded || next <= last); i++ {
		message, err := nextStoredThrough(ctx, cfg.client, agent, next, last)
		if errors.Is(err, nats.ErrMsgNotFound) {
			reachedEnd = true
			break
		}
		if err != nil {
			return stop(fmt.Errorf("read %s after %d: %w", agent, next, err))
		}
		frame, kind := takenMessage(message, record, handover, base)
		if kind == takenNone {
			next = message.Sequence + 1
			continue
		}
		if err := beforeCopy(message.Sequence); err != nil {
			return stop(err)
		}
		if fence != nil {
			verdict, err := fence.judge(ctx)
			if err != nil {
				return stop(err)
			}
			if verdict != passCopies {
				return setBack(verdict, copied, handed)
			}
		}
		switch kind {
		case takenRoleCopy:
			result.mayHaveCopied = result.mayHaveCopied || frame.role == record.Role
			item := frame.envelope()
			message = cfg.takeoverFaults.withStoredAt(message)
			original := roleStoredFrame{frame: item, stored: message}
			if _, recovered, err := settleRoleStoredCopy(ctx, cfg, original, frame.role, ""); err != nil {
				return stop(err)
			} else if recovered {
				copied++
				break
			}
			ack, err := keepTakenRoleFrame(ctx, cfg, frame.role, item, message.Sequence, takenFrameKeep(message.Keep, item, message.Time))
			if err != nil {
				return stop(err)
			}
			if err := takenRoleFrameOutcome(ctx, cfg, frame.role, original, ack); err != nil {
				return stop(err)
			}
			copied++
			if frame.role != record.Role && !slices.Contains(others, frame.role) {
				others = append(others, frame.role)
			}
		case takenDirectCopy:
			if err := handOverDirectFrame(ctx, cfg, record.Previous, successor, frame, message.Sequence); err != nil {
				return stop(err)
			}
			handed++
		}
		next = message.Sequence + 1
	}
	reachedEnd = reachedEnd || (bounded && next > last)
	record.Next = next
	record.Finished = reachedEnd && lifeOver
	switch {
	case handover && (copied > 0 || handed > 0 || record.Finished):
		cfg.logger.Info("listener handover pass copied the replaced session's unread messages to the session that replaced it and to the kept lanes of their roles",
			slog.String("role", record.Role),
			slog.String("previous_session_id", record.Previous),
			slog.String("session_id", successor),
			slog.Int("copied", copied),
			slog.Int("handed_over", handed),
			slog.Uint64("next", next),
			slog.Bool("finished", record.Finished))
	case copied > 0 || record.Finished:
		cfg.logger.Info("listener takeover copy pass copied the previous holder's role messages to the role's kept lane",
			slog.String("role", record.Role),
			slog.String("previous_session_id", record.Previous),
			slog.Int("copied", copied),
			slog.Uint64("next", next),
			slog.Bool("finished", record.Finished))
	}
	return settle(record, reachedEnd, nil)
}

type passVerdict uint8

const (
	passCopies passVerdict = iota
	passWaits
	passRefused
	passPending
)

func takeoverBase(record bus.TakeoverRecord) time.Time {
	return time.UnixMilli(max(record.ClaimedAt, record.HolderSeenAt))
}

func floorStart(ctx context.Context, cfg listenerDeliveryHandlerConfig, previous string) (uint64, bool, error) {
	floor, known, err := cfg.client.SessionReadFloor(ctx, previous)
	switch {
	case err != nil:
		return 0, false, fmt.Errorf("read the floor of %s's session consumer: %w", previous, err)
	case !known:
		return 1, false, nil
	}
	return floor + 1, true, nil
}

func takeoverStart(ctx context.Context, cfg listenerDeliveryHandlerConfig, record bus.TakeoverRecord, agent string, since time.Time, handover bool) (uint64, bool, error) {
	if refuse := cfg.takeoverFaults.faults().floorRead; refuse != nil {
		if err := refuse(record.Previous); err != nil {
			return 0, false, err
		}
	}
	next, known, err := floorStart(ctx, cfg, record.Previous)
	switch {
	case err != nil:
		return 0, false, err
	case known:
		return next, false, nil
	case !record.FloorMissed:
		return 0, true, nil
	}
	var first bus.StoredMessage
	from := since.UTC().Format(time.RFC3339)
	if handover {
		from = "its first message"
		first, err = cfg.client.NextStoredMessage(ctx, agent, next)
	} else {
		first, err = cfg.client.FirstStoredMessageSince(ctx, agent, since)
	}
	if errors.Is(err, nats.ErrMsgNotFound) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("read %s from %s: %w", agent, from, err)
	}
	return first.Sequence, false, nil
}

func writeTakeoverRecord(ctx context.Context, cfg listenerDeliveryHandlerConfig, stored bus.StoredTakeoverRecord, record bus.TakeoverRecord) (uint64, error) {
	if hook := cfg.takeoverFaults.faults().beforeRecordWrite; hook != nil {
		hook(record.Role, record.Previous, record.Next, record.Finished)
	}
	writeCtx, cancel := clock.WithShownTimeout(cfg.clk(), ctx, takeoverRecordWindow)
	defer cancel()
	return cfg.client.WriteTakeoverRecordAt(writeCtx, stored, record)
}

func roleOfLaneTopic(topic string) (string, bool) {
	token, ok := strings.CutPrefix(topic, contracts.RoleTopicPrefix)
	if !ok || token == "" {
		return "", false
	}
	role := store.RoleClaimKeyOf(token)
	return role, role != ""
}

type takenKind uint8

const (
	takenNone takenKind = iota
	takenRoleCopy
	takenDirectCopy
)

func takenFrame(data []byte, role, previous string, handover bool) (roleFrame, takenKind) {
	frame, err := readRoleFrame(data)
	switch {
	case err != nil:
		return roleFrame{}, takenNone
	case frame.role != "" && (frame.role == role || handover):
		return frame, takenRoleCopy
	case frame.role == "" && handover && messageToSession(frame, previous):
		return frame, takenDirectCopy
	}
	return roleFrame{}, takenNone
}

func takenMessage(message bus.StoredMessage, record bus.TakeoverRecord, handover bool, base time.Time) (roleFrame, takenKind) {
	frame, kind := takenFrame(message.Data, record.Role, record.Previous, handover)
	if kind == takenRoleCopy && message.Time.Before(base.Add(-keptCopyWindow(message))) {
		return roleFrame{}, takenNone
	}
	return frame, kind
}

func keepTakenRoleFrame(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string, item contracts.Envelope, seq uint64, keep bus.Keep) (bus.StoredAck, error) {
	key := strings.TrimPrefix(item.DedupeKey, contracts.RoleForwardDedupePrefix)
	kept := item
	kept.DedupeKey = takenFrameDedupeKey(key, seq)
	kept.HolderEpoch = nil
	msgID := takenFrameMsgID(key, role, seq)
	subject := (keptLane{role: role, keepFor: keep.For}).subject()
	if keep.Since.IsZero() && item.KeptAt != nil {
		keep.Since = time.UnixMilli(*item.KeptAt)
	}
	keep.Receipt = bus.KeptReceipt{}
	ack, err := publishPastInProcess(ctx, cfg.clk(), func() (bus.StoredAck, error) {
		return cfg.keepPublish(ctx, subject, kept, msgID, keep)
	})
	if err != nil {
		return ack, fmt.Errorf("copy role %s's message %s to its kept lane: %w", role, item.EventID, err)
	}
	return ack, nil
}

func takenFrameKeep(keep bus.Keep, item contracts.Envelope, storedAt time.Time) bus.Keep {
	if keep.Since.IsZero() && item.KeptAt == nil {
		keep.Since = storedAt
	}
	return keep
}

const withdrawnFrameKeyPrefix = "withdrawn."

func withdrawnFrame(forwarded contracts.Envelope, key string, seq uint64) contracts.Envelope {
	mark := forwarded
	mark.DedupeKey = withdrawnFrameKeyPrefix + takenFrameDedupeKey(key, seq)
	mark.Payload = ""
	mark.HolderEpoch = nil
	return mark
}

func isWithdrawnFrame(dedupeKey, msgID, role string) bool {
	if !strings.HasPrefix(dedupeKey, withdrawnFrameKeyPrefix) {
		return false
	}
	key, seq, ok := takenFrameOf(msgID, role)
	return ok && dedupeKey == withdrawnFrameKeyPrefix+takenFrameDedupeKey(key, seq)
}

func withdrawLateForward(ctx context.Context, cfg listenerDeliveryHandlerConfig, role, holder string, forwarded contracts.Envelope, seq uint64, keep bus.Keep) (bool, error) {
	receipt, err := settleLateForwardWithdrawal(ctx, cfg, role, holder, forwarded, seq, keep)
	// Keep the HTTP path's conservative answer when a duplicate's record cannot be read.
	return receipt.withdrawn || receipt.readErr != nil, err
}

// lateForwardWithdrawal separates a duplicate record's unreadable result from a failed claim
// read or publish. Recovery must not accept either; the HTTP path treats the former as a mark.
type lateForwardWithdrawal struct {
	withdrawn bool
	readErr   error
}

// settleLateForwardWithdrawal shares the legacy claim check, mark publish and duplicate read.
// Its read error is returned separately so recovery never mistakes an unreadable receipt for a
// withdrawal that authorizes another replacement.
func settleLateForwardWithdrawal(ctx context.Context, cfg listenerDeliveryHandlerConfig, role, holder string, forwarded contracts.Envelope, seq uint64, keep bus.Keep) (lateForwardWithdrawal, error) {
	key := strings.TrimPrefix(forwarded.DedupeKey, contracts.RoleForwardDedupePrefix)
	mark := withdrawnFrame(forwarded, key, seq)
	subject := (keptLane{role: role, keepFor: keep.For}).subject()
	msgID := takenFrameMsgID(key, role, seq)
	faults := cfg.takeoverFaults.faults()
	if faults.beforeWithdraw != nil {
		faults.beforeWithdraw(role, seq)
	}
	current, _, err := readRoleClaimHolder(context.WithoutCancel(ctx), cfg, role)
	if err != nil {
		return lateForwardWithdrawal{}, fmt.Errorf("read role %s's claim before withdrawing its late forward: %w", role, err)
	}
	if current == holder {
		return lateForwardWithdrawal{}, nil
	}
	if cfg.edge != nil {
		return lateForwardWithdrawal{}, errors.New("an edge listener cannot write a withdrawal mark")
	}
	var failed error
	for range 2 {
		publishCtx, cancel := clock.WithShownTimeout(cfg.clk(), context.WithoutCancel(ctx), roleForwardTimeout)
		ack, err := publishPastInProcess(publishCtx, cfg.clk(), func() (bus.StoredAck, error) {
			if faults.withdrawPublish != nil {
				if err := faults.withdrawPublish(role); err != nil {
					return bus.StoredAck{}, err
				}
			}
			return cfg.keepPublish(publishCtx, subject, mark, msgID, keep)
		})
		if err != nil {
			cancel()
			failed = err
			continue
		}
		receipt := lateForwardWithdrawal{withdrawn: !ack.Duplicate}
		if ack.Duplicate {
			receipt.withdrawn, receipt.readErr = keptMarkAt(publishCtx, cfg, role, ack.Sequence)
		}
		cancel()
		cfg.logger.Info("listener role send's forward was stored past its fence",
			slog.String("role", role),
			slog.String("event_id", forwarded.EventID),
			slog.Uint64("forward_sequence", seq),
			slog.Uint64("kept_sequence", ack.Sequence),
			slog.Bool("withdrawn", receipt.readErr != nil || receipt.withdrawn))
		return receipt, nil
	}
	cfg.logger.Warn("listener could not withdraw a role send's forward stored past its fence; the send is answered 503 maybe_stored, and a takeover may still copy it",
		slog.String("role", role),
		slog.String("event_id", forwarded.EventID),
		slog.Uint64("forward_sequence", seq),
		slog.String("error", failed.Error()))
	return lateForwardWithdrawal{}, failed
}

func keptMarkAt(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string, seq uint64) (bool, error) {
	stored, _, err := readKeptRoleAt(ctx, cfg.client, role, seq)
	if err != nil {
		return false, err
	}
	frame, err := readRoleFrame(stored.Data)
	if err != nil {
		return true, nil
	}
	var rawKey []byte
	_ = eachTopLevelField(frame.data, func(key, value []byte) {
		if keyNames(key, "dedupe_key") {
			rawKey = value
		}
	})
	dedupeKey, err := fieldText("dedupe_key", rawKey)
	return err == nil && isWithdrawnFrame(dedupeKey, stored.MsgID, role), nil
}

type roleFrameResult struct {
	handled  bool
	ended    bool
	nakUntil time.Time
	// lateOwn is set for a frame left to the relay for its own holder that the stream stored late
	// (frameStoredLate), judged on the store time takeOverFrame already holds, so the relay logs
	// its send once the send succeeds with no further read (lateOwnFrame.sent).
	lateOwn lateOwnFrame
}

// lateOwnFrame names a late frame a session relay sends its own holder. Its line, joined by event
// id with recovery's and the kept walk's, tells how often a late replacement reached its holder
// more than once, since recovery's copy check can accept or go past a replacement the relay
// already sent.
type lateOwnFrame struct {
	late      bool
	role      string
	eventID   string
	streamSeq uint64
}

// sent logs the relay's send of f to sessionID, its own holder, for a frame takeOverFrame judged
// late; it logs nothing for any other frame.
func (f lateOwnFrame) sent(logger *logging.Logger, sessionID string) {
	if !f.late {
		return
	}
	logger.Info("listener session relay sent a late role message to its own holder",
		slog.String("session_id", sessionID),
		slog.String("role", f.role),
		slog.String("event_id", f.eventID),
		slog.Uint64("stream_seq", f.streamSeq))
}

func (m *sessionRelays) takeOverFrame(ctx context.Context, sessionID string, msg bus.SessionMessage, reserve func() bool) roleFrameResult {
	frame, err := readRoleFrame(msg.Data)
	if err != nil || frame.role == "" {
		return roleFrameResult{}
	}
	role := frame.role
	eventID, _ := fieldText("event_id", frame.eventID)
	giveBack := func(why string, err error) roleFrameResult {
		delay := relayNakDelayFor(m.nakDelay, msg.Delivered)
		nakErr := msg.NakWithDelay(delay)
		until := m.clk().Now().Add(delay)
		m.logger.Warn("listener session relay gave a role message back to the server: "+why,
			slog.String("session_id", sessionID),
			slog.String("role", role),
			slog.String("event_id", eventID),
			slog.Uint64("stream_seq", msg.StreamSeq),
			slog.String("error", errors.Join(err, nakErr).Error()))
		return roleFrameResult{handled: true, nakUntil: until}
	}
	stored := m.cfg.takeoverFaults.withStoredAt(bus.StoredMessage{Sequence: msg.StreamSeq, Subject: msg.Subject, Data: msg.Data,
		Time: msg.StoredAt, MsgID: msg.Header.Get(nats.MsgIdHdr), Keep: bus.KeepOf(msg.Header)})
	original, withdrawn, err := promptRelayWithdrawal(ctx, m.cfg, frame, stored)
	if (err != nil || withdrawn) && reserve != nil && !reserve() {
		return roleFrameResult{}
	}
	if err != nil {
		return giveBack("its withdrawal state did not confirm delivery", err)
	}
	if withdrawn {
		if _, err := recoverRoleStoredFrame(ctx, m.cfg, original, role, ""); err != nil {
			return giveBack("its withdrawn original has no validated replacement", err)
		}
		if err := msg.Ack(); err != nil {
			m.logger.Warn("listener session relay could not acknowledge a recovered role frame",
				slog.String("event_id", eventID), slog.String("error", err.Error()))
			return roleFrameResult{handled: true}
		}
		return roleFrameResult{handled: true, ended: true}
	}
	if m.cfg.edge != nil {
		return roleFrameResult{}
	}
	holder, err := relayClaimHolder(ctx, m.cfg, role)
	if err == nil && holder == sessionID {
		if !frameStoredLate(frame.eligibility(), stored.Time) {
			return roleFrameResult{}
		}
		return roleFrameResult{lateOwn: lateOwnFrame{late: true, role: role, eventID: eventID, streamSeq: msg.StreamSeq}}
	}
	if reserve != nil && !reserve() {
		return roleFrameResult{}
	}
	if err != nil {
		return giveBack("its role's claim could not be read", err)
	}
	original = roleStoredFrame{frame: frame.envelope(), stored: stored}
	if err := relayCopyFrame(ctx, m.cfg, role, original); err != nil {
		return giveBack("its copy to the role's kept lane did not store", err)
	}
	ended := true
	if err := msg.Ack(); err != nil {
		ended = false
		m.logger.Warn("listener session relay could not acknowledge a role message it copied to the role's kept lane",
			slog.String("session_id", sessionID),
			slog.String("role", role),
			slog.String("event_id", eventID),
			slog.String("error", err.Error()))
	}
	m.logger.Info("listener session relay copied a role message to the role's kept lane: another session holds the role, or none does",
		slog.String("session_id", sessionID),
		slog.String("role", role),
		slog.String("holder", holder),
		slog.String("event_id", eventID),
		slog.Uint64("stream_seq", msg.StreamSeq))
	startHandover(m.cfg, role, runKeptRoleDrain)
	return roleFrameResult{handled: true, ended: ended}
}

func relayClaimHolder(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string) (string, error) {
	if refuse := cfg.takeoverFaults.faults().relayClaimRead; refuse != nil {
		if err := refuse(role); err != nil {
			return "", err
		}
	}
	holder, _, err := readRoleClaimHolder(ctx, cfg, role)
	return holder, err
}

func relayCopyFrame(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string, original roleStoredFrame) error {
	if refuse := cfg.takeoverFaults.faults().relayCopy; refuse != nil {
		if err := refuse(role, original.stored.Sequence); err != nil {
			return err
		}
	}
	copyCtx, cancel := clock.WithShownTimeout(cfg.clk(), ctx, roleKeepPublishWindow)
	defer cancel()
	ack, err := keepTakenRoleFrame(copyCtx, cfg, role, original.frame, original.stored.Sequence, takenFrameKeep(original.stored.Keep, original.frame, original.stored.Time))
	if err != nil {
		return err
	}
	return takenRoleFrameOutcome(copyCtx, cfg, role, original, ack)
}
