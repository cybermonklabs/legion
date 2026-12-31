package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
)

type keptRoleWalk struct {
	cfg         listenerDeliveryHandlerConfig
	lane        keptLane
	holder      string
	holderEpoch uint64
	entry       session.SessionEntry
	head        keptLaneHead
	now         func() time.Time
	owe         func(report func())
	cursor      *roleKeepLaneCursor
	scanned     int
	silent      error
	cut         bool
	result      roleKeepDrainResult
}

func walkKeptRole(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, holder string, entry session.SessionEntry, head keptLaneHead, now func() time.Time, owe func(report func())) (roleKeepDrainResult, error) {
	ctx, cancel := context.WithTimeout(ctx, roleKeepDrainWindow)
	defer cancel()
	if head.cursor.ClaimOutstanding(head.written, now) {
		cfg.logger.LogEvent(slog.LevelDebug, "listener kept role drain left the lane to the drain holding a claim",
			slog.String("role", lane.role),
			slog.String("session_id", holder),
			slog.Uint64("claiming", head.cursor.Claiming))
		return roleKeepDrainResult{end: roleKeepLaneBusy, searched: head.searched}, nil
	}
	if head.looked == nil {
		head.looked = make(map[uint64]bool)
	}
	walk := &keptRoleWalk{
		cfg: cfg, lane: lane, holder: holder, entry: entry, head: head, now: now, owe: owe,
		cursor: newRoleKeepLaneCursor(cfg, lane, holder, head),
		result: roleKeepDrainResult{searched: head.searched},
	}
	err := walk.run(ctx)
	for _, passed := range walk.cursor.at.Passed {
		walk.result.passed = append(walk.result.passed, passed.Sequence)
	}
	return walk.result, err
}

func (w *keptRoleWalk) run(ctx context.Context) error {
	if w.head.cursor.DeadLetter != "" {
		over, err := w.stepLane(ctx)
		if err != nil || over && w.result.end != roleKeepLaneDrained && w.result.end != roleKeepCopyWaits {
			return err
		}
	}
	if over, err := w.stepPassed(ctx); over || err != nil {
		return err
	}
	for {
		if over, err := w.stepLane(ctx); over || err != nil {
			return err
		}
	}
}

func (w *keptRoleWalk) stepPassed(ctx context.Context) (over bool, err error) {
	order := slices.Clone(w.cursor.at.Passed)
	claimed := w.head.cursor.Claiming
	if i := w.head.cursor.PassedAt(claimed); i >= 0 {
		order = slices.Insert(slices.Delete(order, i, i+1), 0, w.head.cursor.Passed[i])
	}
	clk := w.cfg.clk()
	started := clk.Now()
	for _, passed := range order {
		seq := passed.Sequence
		if w.head.looked[seq] && seq != claimed {
			continue
		}
		if clk.Now().Sub(started) >= roleKeepPassedWindow {
			w.cut = true
			return false, nil
		}
		if over, err := w.begin(ctx); over || err != nil {
			return true, err
		}
		stored, err := readPassedKeptCopy(ctx, w.cfg, w.lane, seq)
		left := keptCopyPassed
		switch {
		case errors.Is(err, errKeptCopyLeftStream):
			if err := w.cursor.write(ctx, w.cursor.settled(seq)); err != nil {
				return true, w.writeFailed(err)
			}
		case errors.Is(err, nats.ErrMsgNotFound):
			w.cfg.logger.Warn("listener kept role drain could not read a passed copy that the stream should hold; the copy stays listed",
				slog.String("role", w.lane.role),
				slog.Uint64("sequence", seq))
		case err != nil:
			w.result.end = roleKeepDrainFailed
			return true, err
		default:
			if left, err = w.take(ctx, stored); err != nil || left == keptCopyStopped {
				return true, err
			}
		}
		if left != keptCopyGone {
			w.head.looked[seq] = true
			w.result.looked++
		}
	}
	return false, nil
}

var errKeptCopyLeftStream = errors.New("the kept copy left the stream")

func readPassedKeptCopy(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, seq uint64) (bus.StoredMessage, error) {
	ctx = bus.WithStoredReadOwner(ctx, bus.KeptRoleReadOwner, lane.role)
	stored, err := cfg.client.StoredCopyAt(ctx, seq)
	switch {
	case errors.Is(err, nats.ErrMsgNotFound):
		first, firstErr := cfg.client.FirstStoredSequence(ctx)
		if firstErr == nil && first > seq {
			err = errKeptCopyLeftStream
		}
		err = cmp.Or(firstErr, err)
	case err == nil && stored.Subject != lane.subject():
		err = errKeptCopyLeftStream
	}
	if err != nil {
		return bus.StoredMessage{}, fmt.Errorf("read role %s's passed kept copy at %d: %w", lane.role, seq, err)
	}
	return stored, nil
}

func (w *keptRoleWalk) stepLane(ctx context.Context) (over bool, err error) {
	if over, err := w.begin(ctx); over || err != nil {
		return true, err
	}
	kept := w.cursor.at.Kept
	stored, searched, err := nextKeptCopyOn(ctx, w.cfg, w.lane, kept, w.result.searched)
	w.result.searched = searched
	if errors.Is(err, nats.ErrMsgNotFound) {
		w.finish(roleKeepLaneDrained)
		return true, nil
	}
	if err != nil {
		w.result.end = roleKeepDrainFailed
		return true, fmt.Errorf("read role %s's kept lane after %d: %w", w.lane.role, kept, err)
	}
	left, err := w.take(ctx, stored)
	if err != nil || left == keptCopyStopped {
		return true, err
	}
	switch left {
	case keptCopyPassed:
		w.head.looked[stored.Sequence] = true
		w.result.looked++
	case keptCopyStays:
		w.result.waiting = stored.Sequence
		w.finish(roleKeepCopyWaits)
		return true, nil
	case keptCopyGone, keptCopyStopped:
	}
	return false, nil
}

func (w *keptRoleWalk) begin(ctx context.Context) (over bool, err error) {
	if w.scanned >= w.cfg.keptScanBound() || w.result.forwarded >= w.cfg.keptDrainBound() {
		w.result.end = roleKeepWorkLeft
		return true, nil
	}
	w.scanned++
	if w.holder == "" {
		return false, nil
	}
	held, epoch, err := roleKeepDrainHolds(ctx, w.cfg, w.lane.role, w.holder)
	if err != nil {
		w.result.end = roleKeepDrainFailed
		return true, fmt.Errorf("read role %s's claim before its kept lane after %d: %w", w.lane.role, w.cursor.at.Kept, err)
	}
	if !held {
		w.cfg.logger.LogEvent(slog.LevelInfo, "listener kept role drain left the lane: the role's claim no longer names its holder",
			slog.String("role", w.lane.role),
			slog.String("session_id", w.holder))
		w.result.end = roleKeepHolderMoved
		return true, nil
	}
	w.holderEpoch = epoch
	return false, nil
}

func (w *keptRoleWalk) finish(end roleKeepDrainEnd) {
	switch {
	case w.cut:
		end = roleKeepWorkLeft
	case len(w.cursor.at.Passed) != 0:
		end = roleKeepCopyWaits
	}
	w.result.end = end
}

func (w *keptRoleWalk) writeFailed(err error) error {
	w.result.end, err = roleKeepWriteFailed(err)
	return err
}

type keptCopyLeft uint8

const (
	keptCopyGone keptCopyLeft = iota
	keptCopyPassed
	keptCopyStays
	keptCopyStopped
)

func (w *keptRoleWalk) take(ctx context.Context, stored bus.StoredMessage) (keptCopyLeft, error) {
	seen := func(key bus.MsgKey, recipient string) bool {
		return w.cfg.dedupeCache.Seen(key, recipient) || w.cfg.attemptCache.Seen(key, recipient)
	}
	claim := keptCopyClaimOf(w.head.cursor, stored.Sequence)
	claim.unconfirmed = claim.unconfirmed || stored.Keep.Unconfirmed
	at := w.now()
	judged := judgeKeptRoleCopy(w.cfg, w.lane.role, w.holder, w.entry, stored, claim, func() time.Time { return at }, seen)
	endsSoon := w.cfg.keptCopyEndsSoon(stored, claim, judged, at)
	outcome, unanswered := recipientUndecided, false
	if judged.step == keptCopyForward || endsSoon {
		var err error
		if outcome, unanswered, err = w.judgeHolder(ctx, stored, judged); err != nil {
			return keptCopyStopped, err
		}
	}
	if endsSoon && unanswered {
		return w.move(ctx, stored, claim)
	}
	if judged.publishes {
		report := judged.report
		judged.report = func() { w.owe(report) }
	}
	switch judged.step {
	case keptCopyWait:
		return keptCopyStays, nil
	case keptCopyEnd, keptCopyDeadLetter, keptCopyExpiryNotice:
		return w.end(ctx, stored, judged)
	}
	switch outcome {
	case recipientAllowed:
		return w.forward(ctx, stored, judged, claim)
	case recipientUndecided:
		return w.leaveUndecided(ctx, stored.Sequence, claim.forwardUnconfirmed())
	}
	return w.passOver(ctx, stored.Sequence, claim.forwardUnconfirmed())
}

func (w *keptRoleWalk) judgeHolder(ctx context.Context, stored bus.StoredMessage, judged keptCopyVerdict) (outcome recipientOutcome, unanswered bool, err error) {
	item, forwards := judged.item, judged.step == keptCopyForward
	missing := func(err error) bool { return errors.Is(err, bus.ErrAuthorizationAnswerMissing) }
	switch {
	case w.holder == "":
		return recipientUndecided, w.cfg.copyUnanswered(ctx, w.lane.role, "", item, stored.Keep.Origin), nil
	case w.silent != nil && (forwards || missing(w.silent)) && w.cfg.recipientAccess().asks(item.Source):
		return recipientUndecided, missing(w.silent), nil
	}
	outcome, cause := w.cfg.judgeKeptRecipient(ctx, w.holder, item, stored.Keep.Origin)
	if outcome != recipientUndecided || cause == nil {
		return outcome, false, nil
	}
	if ctx.Err() != nil {
		w.result.end = roleKeepDrainFailed
		return outcome, false, fmt.Errorf("ask whether %s may take role %s's kept message %s: %w", w.holder, w.lane.role, item.EventID, cause)
	}
	logRecipientUnread(w.cfg, w.lane.role, w.holder, item, cause)
	ofThisCopy := errors.Is(cause, bus.ErrItemUndecided) || errors.Is(cause, errPrivateProjectsUnknown) || errors.Is(cause, errProjectCheckStale)
	if !ofThisCopy && (forwards || missing(cause)) {
		w.silent = cause
	}
	return outcome, missing(cause), nil
}

func (w *keptRoleWalk) move(ctx context.Context, stored bus.StoredMessage, claim keptCopyClaim) (keptCopyLeft, error) {
	seq, unconfirmed := stored.Sequence, claim.forwardUnconfirmed()
	if !w.cfg.waiting.ready(w.cfg.clk()) {
		return w.leaveUndecided(ctx, seq, unconfirmed)
	}
	item := storedWaitingItem(waitsForRole+w.lane.role, stored)
	if unconfirmed {
		item.header = messageHeader(item.header)
		item.header.Set(bus.KeptUnconfirmedHeader, "true")
	}
	if err := w.cursor.write(ctx, w.cursor.claiming(seq, "", bus.NoticeIdentity{})); err != nil {
		return keptCopyStopped, w.writeFailed(err)
	}
	if !w.cfg.waiting.move(ctx, w.cfg.clk(), item) {
		return w.leaveClaimed(ctx, seq, unconfirmed)
	}
	landed, err := w.cursor.confirm(ctx, w.cursor.settled(seq))
	if landed {
		w.result.ended++
	}
	if err != nil {
		return keptCopyStopped, w.writeFailed(err)
	}
	return keptCopyGone, nil
}

func (w *keptRoleWalk) leaveUndecided(ctx context.Context, seq uint64, forwardUnconfirmed bool) (keptCopyLeft, error) {
	if w.cfg.privacy.olderListenersMayRun() {
		return keptCopyStays, nil
	}
	return w.passOver(ctx, seq, forwardUnconfirmed)
}

func (w *keptRoleWalk) passOver(ctx context.Context, seq uint64, forwardUnconfirmed bool) (keptCopyLeft, error) {
	if w.cursor.at.PassedAt(seq) >= 0 {
		return keptCopyPassed, nil
	}
	if !w.mayPass(seq) {
		return keptCopyStays, nil
	}
	if err := w.cursor.write(ctx, w.cursor.passed(seq, forwardUnconfirmed)); err != nil {
		return keptCopyStopped, w.writeFailed(err)
	}
	return keptCopyPassed, nil
}

func (w *keptRoleWalk) mayPass(seq uint64) bool {
	at := w.cursor.at
	if len(at.Passed) < roleKeepPassedMax {
		return true
	}
	w.cfg.logger.Warn("listener kept role drain stopped at a copy its holder cannot be given: the lane's list of passed copies is full",
		slog.String("role", w.lane.role),
		slog.String("session_id", w.holder),
		slog.Uint64("sequence", seq),
		slog.Int("passed", len(at.Passed)))
	return false
}

func (w *keptRoleWalk) end(ctx context.Context, stored bus.StoredMessage, judged keptCopyVerdict) (keptCopyLeft, error) {
	if judged.step == keptCopyEnd {
		report := func() {
			if judged.report != nil {
				judged.report()
			}
		}
		if err := w.cursor.end(ctx, stored.Sequence); err != nil {
			var unsettled *unsettledConfirm
			if errors.As(err, &unsettled) {
				unsettled.report = report
			}
			return keptCopyStopped, w.writeFailed(err)
		}
		w.result.ended++
		report()
		return keptCopyGone, nil
	}
	end := endKeptCopyWithDeadLetter
	if judged.step == keptCopyExpiryNotice {
		end = endKeptCopyWithExpiryNotice
	}
	ended, unconfirmed, err := end(ctx, w.cursor, stored, judged)
	if ended {
		w.result.ended++
	}
	if err != nil {
		w.result.unconfirmed = unconfirmed
		return keptCopyStopped, w.writeFailed(err)
	}
	return keptCopyGone, nil
}

func (w *keptRoleWalk) forward(ctx context.Context, stored bus.StoredMessage, judged keptCopyVerdict, claim keptCopyClaim) (keptCopyLeft, error) {
	cfg, role, holder, item := w.cfg, w.lane.role, w.holder, judged.item
	if err := w.cursor.write(ctx, w.cursor.claiming(stored.Sequence, "", bus.NoticeIdentity{})); err != nil {
		return keptCopyStopped, w.writeFailed(err)
	}
	subject := contracts.LegacyAgentSubject(holder)
	handed := roleForward{item: item, sessionID: holder, holderEpoch: w.holderEpoch}
	forward := handed.forwarded()
	keptAt := keptCopyStart(stored).UnixMilli()
	forward.KeptAt = &keptAt
	key := bus.MsgIDKey(item)
	cfg.attemptCache.Record(key, holder)
	msgID := handed.msgID(subject)
	keep := stored.Keep
	keep.Since = keptCopyStart(stored)
	keep.Receipt = keptCopyReceipt(role, msgID, stored, item)
	keep.OriginDropped = originDropReport(cfg, originCopyDrain, keep.Origin)
	ack, forwarded := cfg.forwardAndWait(ctx, subject, forward, msgID, roleForwardBound(), keep)
	duplicate := forwarded == nil && ack.Duplicate
	if duplicate {
		forwarded = forwardPastLateFrame(ctx, cfg, role, subject, keep, forward, msgID, ack.Sequence)
	}
	if forwarded != nil {
		cfg.attemptCache.Clear(key, holder)
	}
	switch known := duplicate || claim.forwardUnconfirmed(); {
	case errors.Is(forwarded, errLateFrameKeyConflict):
		return w.end(ctx, stored, keptKeyConflictVerdict(&cfg, role, stored, item, judged.at, claim.forwardUnconfirmed()))
	case copyTooLarge(forwarded):
		return w.end(ctx, stored, keptTooLargeVerdict(&cfg, role, stored, item, judged.at, known, slog.String("error", forwarded.Error())))
	case forwarded != nil:
		w.result.unconfirmed = known || mayHaveStored(forwarded)
		w.result.end = roleKeepDrainFailed
		return keptCopyStopped, w.cursor.release(ctx, stored.Sequence, known || forwardUnsettled(forwarded),
			fmt.Errorf("forward role %s's kept message %s to %s: %w", role, item.EventID, holder, forwarded))
	}
	landed, err := w.cursor.confirm(ctx, w.cursor.settled(stored.Sequence))
	report := func() {
		finishRoleForward(cfg, handed, forwarded,
			slog.String("role", role),
			slog.String("source_session", item.SourceSession),
			slog.String("dedupe_key", forward.DedupeKey),
			slog.Int64("kept_at", keptAt))
	}
	if !landed {
		reportWhenSettled(err, report)
		w.result.unconfirmed = true
		return keptCopyStopped, w.writeFailed(err)
	}
	w.result.forwarded++
	report()
	if err != nil {
		return keptCopyStopped, w.writeFailed(err)
	}
	return keptCopyGone, nil
}

func (w *keptRoleWalk) leaveClaimed(ctx context.Context, seq uint64, forwardUnconfirmed bool) (keptCopyLeft, error) {
	left, next := keptCopyStays, w.cursor.released(seq, forwardUnconfirmed)
	if w.cursor.at.PassedAt(seq) < 0 && !w.cfg.privacy.olderListenersMayRun() && w.mayPass(seq) {
		left, next = keptCopyPassed, w.cursor.passed(seq, forwardUnconfirmed)
	}
	err := w.cursor.write(ctx, next)
	if bus.RequestUnsent(err) {
		w.result.end = roleKeepDrainFailed
		return keptCopyStopped, &unsentCursorWrite{lane: w.cursor, cursor: next, err: err}
	}
	if err != nil {
		return keptCopyStopped, w.writeFailed(err)
	}
	return left, nil
}

func forwardPastLateFrame(ctx context.Context, cfg listenerDeliveryHandlerConfig, role, subject string, walked bus.Keep, forward contracts.Envelope, msgID string, seq uint64) error {
	for {
		frame, stored, err := readStoredFrame(ctx, cfg.client, cfg.takeoverFaults, subject, forward, seq)
		if err != nil {
			return err
		}
		withdrawn, err := lateFrameWithdrawn(ctx, cfg, frame, stored, role)
		if err != nil || !withdrawn {
			return err
		}
		frame.HolderEpoch, frame.IssuedAt = forward.HolderEpoch, cfg.now().UnixMilli()
		forward, msgID = frame, withdrawnForwardMsgID(msgID, seq)
		walked = keepPastWithdrawn(cfg, originCopyDrain, walked, stored)
		ack, err := cfg.forwardAndWait(ctx, subject, forward, msgID, roleForwardBound(), walked)
		if err != nil || !ack.Duplicate {
			return err
		}
		seq = ack.Sequence
	}
}

func roleKeepDrainHolds(ctx context.Context, cfg listenerDeliveryHandlerConfig, role, holder string) (bool, uint64, error) {
	claimed, epoch, err := readRoleClaimHolder(ctx, cfg, role)
	if err != nil {
		return false, 0, err
	}
	return claimed == holder, epoch, nil
}
