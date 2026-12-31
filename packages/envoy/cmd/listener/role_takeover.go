package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/internal/store"
)

const takeoverRecordLife = roleKeepWindow

const (
	relayUnacknowledgedLine = "listener session relay could not acknowledge a role message whose copy it sent to the role's kept lane, or that it ended"
	relayCopiedLine         = "listener session relay copied a role message to the role's kept lane: another session holds the role, or none does"
	relayNotCopiedLine      = "listener session relay stored no copy of a role message, since the stream already had a message under the copy's id: another session holds the role, or none does"
)

const takeoverRecordWindow = time.Second

var errTakeoverUnrecorded = errors.New("the takeover record of this claim did not store, so the claim was not written; claim again")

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

func takeoverRefusalText(err error, role string) string {
	if !errors.Is(err, errTakeoverUnrecorded) {
		return err.Error()
	}
	message := fmt.Sprintf("%s (role %s)", errTakeoverUnrecorded, role)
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

func takenFrameDedupeKey(dedupeKey, source string, seq uint64) string {
	return bus.TakenFrameDedupeKey(dedupeKey, source, seq)
}

func takenFrameOriginal(item contracts.Envelope, stored bus.StoredMessage, role string) contracts.Envelope {
	key, _, ok := bus.KeptFrameOriginal(stored, item, role)
	if !ok || key == "" {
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
	keptCursorAnswered  func(role string)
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
	record := bus.TakeoverRecord{Role: role, Previous: previous, ClaimedAt: cfg.now().UnixMilli()}
	if err := writeTakeoverClaim(ctx, cfg, bus.TakeoverSubject(role, previous, id.New()), record); err != nil {
		return fmt.Errorf("record role %s's takeover from %s: %w", role, previous, err)
	}
	return nil
}

func writeTakeoverClaim(ctx context.Context, cfg listenerDeliveryHandlerConfig, subject string, record bus.TakeoverRecord) error {
	writeCtx, cancel := clock.WithShownTimeout(cfg.clk(), ctx, sendRequestBound(takeoverRecordWindow))
	defer cancel()
	return cfg.client.WriteTakeoverRecord(writeCtx, subject, record)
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
	endKeptRoleDrain(cfg, role, handOverTakenRole(ctx, cfg, role))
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
	_, err := handOverKeptRole(ctx, cfg, role, cfg.now, guard)
	return err
}

func runTakenRolePasses(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string) error {
	for {
		records, err := passRecords(ctx, cfg, role)
		if lostConnection(err) == nil {
			if err != nil && ctx.Err() == nil {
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

const takeoverPlaceAge = 10 * time.Minute

const takeoverPlaceWindow = 10 * time.Second

const takeoverPlaceUnreadLine = "listener takeover copy could not search for the place to save; its record keeps the place that the pass reached"

func (m *mailList) settledPlace(ctx context.Context, cfg listenerDeliveryHandlerConfig, record bus.TakeoverRecord) uint64 {
	ctx, cancel := clock.WithShownTimeout(cfg.clk(), ctx, takeoverPlaceWindow)
	defer cancel()
	first, err := cfg.client.FirstSequenceSince(ctx, m.lastStored.Add(-cmp.Or(cfg.placeAge, takeoverPlaceAge)))
	if err != nil {
		if !errors.Is(err, nats.ErrMsgNotFound) {
			cfg.logger.Warn(takeoverPlaceUnreadLine,
				slog.String("role", record.Role),
				slog.String("previous_session_id", record.Previous),
				slog.String("error", err.Error()))
		}
		return 0
	}
	return min(first, m.last+1)
}

type takeoverPassResult struct {
	record        bus.StoredTakeoverRecord
	done          bool
	mayHaveCopied bool
}

func runTakeoverPass(ctx context.Context, cfg listenerDeliveryHandlerConfig, stored bus.StoredTakeoverRecord) (takeoverPassResult, error) {
	record := stored.Record
	successor, handover := bus.TakeoverSuccessor(stored.Subject)
	started := cfg.now()
	due := started.Sub(stored.Written) >= takeoverRecordRefresh
	life, lifeFrom := takeoverRecordLife, time.UnixMilli(record.ClaimedAt)
	if handover {
		life, lifeFrom = handoverRecordLife, takeoverBase(record)
	}
	lifeOver := started.Sub(lifeFrom) > life
	if lifeOver {
		cfg.mailList = nil
	}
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
	changesRecord := func(record bus.TakeoverRecord) bool { return due || record != stored.Record }
	settle := func(record bus.TakeoverRecord, done bool, err error) (takeoverPassResult, error) {
		if !changesRecord(record) {
			result.done = done && err == nil
			return result, err
		}
		return written(record, done, err)
	}
	reads := bus.WithStreamReach(ctx, stored.Sequence)
	setBack := func(verdict passVerdict, copied, handed int) (takeoverPassResult, error) {
		writes := true
		switch {
		case record.AutomaticNext != 0 && verdict != passWaits:
			writes = !lifeOver && due
		case lifeOver && !(handover && verdict == passWaits):
			record.Finished = true
			record.AutomaticNext, record.ScanFinished = 0, false
		case record.Next != 0 || record.FloorMissed:
			record.Next, record.AutomaticNext, record.FloorMissed = 0, 0, false
			record.ScanFinished = false
		default:
			writes = due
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
		if verdict == passPending && !lifeOver {
			pending = handoverPending(reads, cfg, record, successor, started, lifeFrom.Add(life))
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
	bounded := lifeOver && !handover && !record.ScanFinished
	var last uint64
	if bounded {
		var err error
		last, err = lastTakenSequence(reads, cfg.client, record.Previous)
		if err != nil {
			return result, err
		}
		if (last == 0 || last < record.Next) && record.AutomaticNext == 0 {
			record.Finished = true
			return settle(record, true, nil)
		}
		reads = bus.WithStreamReach(reads, last)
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
	if handover && lifeOver && !record.ScanFinished {
		newest, err := lastTakenSequence(reads, cfg.client, record.Previous)
		if err != nil && !errors.Is(err, bus.ErrUnreadableSubject) {
			return result, err
		}
		reads = bus.WithStreamReach(reads, newest)
	}
	base := takeoverBase(record)
	next := record.Next
	scan := newTakenSubjectScan(cfg.client, record.Previous, last, cfg.mailList)
	if next == 0 {
		start, missed, err := takeoverStart(reads, cfg, scan, record, base.Add(-maxRoleKeepWindow), handover)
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
	copied, handed, reachedEnd := 0, 0, record.ScanFinished
	retryAutomatic := record.AutomaticNext != 0
	var others []string
	defer func() {
		for _, role := range others {
			startHandover(cfg, role, runKeptRoleDrain)
		}
	}()
	stop := func(err error) (takeoverPassResult, error) {
		if errors.Is(err, bus.ErrStreamWentBack) {
			return result, err
		}
		record.Next = next
		return settle(record, false, err)
	}
	beforeCopy := func(seq uint64) (passVerdict, error) {
		if hook := cfg.takeoverFaults.faults().beforeCopy; hook != nil {
			if err := hook(record.Role, record.Previous, seq); err != nil {
				return passCopies, err
			}
		}
		if fence != nil {
			return fence.judge(ctx)
		}
		return passCopies, nil
	}
	attemptCopy := func(frame copyrules.StoredFrame, kind takenKind, item contracts.Envelope, message bus.StoredMessage) error {
		if kind == takenDirectCopy {
			err := handOverDirectFrame(ctx, cfg, record.Previous, successor, frame, message)
			if copyTooLarge(err) {
				ended := endedOriginCopy{path: originCopyHandover, replaced: record.Previous, origin: message.Keep.Origin, addressed: addressedSubject(message, item), sequence: message.Sequence, item: item, refusal: err}
				return ended.end(ctx, cfg)
			}
			if err == nil {
				handed++
			}
			return err
		}
		result.mayHaveCopied = result.mayHaveCopied || frame.Role() == record.Role
		accepted, err := controllerFeedAccepted(ctx, cfg.client, item)
		if err != nil || accepted {
			return err
		}
		keep := takenFrameKeep(message.Keep, item, message.Time)
		_, err = keepTakenRoleFrame(ctx, cfg, originCopyTakeover, frame.Role(), item, message.Sequence, keep)
		if copyTooLarge(err) && !errors.Is(err, errControllerFeedManifestUnstored) || errors.Is(err, bus.ErrInvalidKeptIdentity) {
			ended := endedOriginCopy{path: originCopyTakeover, role: frame.Role(), origin: keep.Origin, sequence: message.Sequence, item: item, refusal: err}
			return ended.end(ctx, cfg)
		}
		if err != nil {
			return err
		}
		copied++
		if frame.Role() != record.Role && !slices.Contains(others, frame.Role()) {
			others = append(others, frame.Role())
		}
		return nil
	}
	reportDeferred := func(item contracts.Envelope, seq uint64, err error) {
		cfg.logger.LogEvent(slog.LevelDebug, "listener takeover kept a copy owed on the previous session",
			slog.String("role", record.Role),
			slog.String("previous_session_id", record.Previous),
			slog.String("session_id", successor),
			slog.String("event_id", item.EventID),
			slog.Uint64("sequence", seq),
			slog.String("error", err.Error()))
	}
	retainRefusedDirect := func(item contracts.Envelope, seq uint64, err error) {
		if record.RefusedDirectFrom == 0 || seq < record.RefusedDirectFrom {
			record.RefusedDirectFrom = seq
		}
		reportDeferred(item, seq, err)
	}
	takeHistoricalCustody := func(message bus.StoredMessage) (bool, passVerdict, error) {
		if !handover {
			return false, passCopies, nil
		}
		if session, direct := bus.HistoricalDirectMailboxSession(message.Subject); !direct || session != record.Previous {
			return false, passCopies, nil
		}
		mail, historical := historicalStoredDirectMail(message)
		if !historical || mail.Deliberate || judgeSource(cfg, message.Subject, message.Keep.Origin, message.Data).reason != "" {
			return false, passCopies, nil
		}
		verdict, err := beforeCopy(message.Sequence)
		if err == nil && verdict == passCopies {
			answer, custodyErr := recordHistoricalStoredMail(ctx, cfg.client, bus.ControllerHistoricalMailRequest{
				SessionID: record.Previous, Sequence: message.Sequence,
			})
			err = custodyErr
			if err == nil && !historicalCustodySettlesOriginal(answer) {
				retainRefusedDirect(mail.Envelope, message.Sequence, errors.New("the original's delivery position could not be confirmed"))
			}
		}
		if err != nil {
			cfg.logger.Warn("listener kept an unclassified historical Dispatch copy owed because takeover custody or its position could not be confirmed",
				slog.String("previous_session_id", record.Previous), slog.Uint64("sequence", message.Sequence), slog.Any("error", err))
		}
		return true, verdict, err
	}
	for i, scanBound := 0, cfg.keptScanBound(); !reachedEnd && i < scanBound && (!bounded || next <= last); i++ {
		message, err := scan.next(reads, next)
		if errors.Is(err, nats.ErrMsgNotFound) {
			reachedEnd = true
			break
		}
		if err != nil {
			return stop(fmt.Errorf("read %s's own subjects after %d: %w", record.Previous, next, err))
		}
		if historical, verdict, err := takeHistoricalCustody(message); historical {
			if err != nil {
				return stop(err)
			}
			if verdict != passCopies {
				return setBack(verdict, copied, handed)
			}
			next = message.Sequence + 1
			continue
		}
		if reason := copyrules.LaneMessageRefusal(message.Subject, message.HeaderBlock); reason != "" {
			refuseLaneMessage(cfg.laneRefused, cfg.logger, laneRefusedHandover, record.Previous, message.Subject, reason)
			next = message.Sequence + 1
			continue
		}
		if judged := judgeSource(cfg, message.Subject, message.Keep.Origin, message.Data); judged.reason != "" {
			path := originCopyTakeover
			if handover {
				path = originCopyHandover
			}
			cfg.reportSourceRefusal(path, record.Previous, record.Role, message.Subject, message.MsgID, "", message.Sequence, judged)
			next = message.Sequence + 1
			continue
		}
		frame, kind := takenMessage(message, record, handover, base)
		if kind == takenForged {
			refuseStoredFrame(cfg, message.Subject, message.Data, copyrules.ForgedTopic)
		}
		if kind == takenNone || kind == takenForged {
			next = message.Sequence + 1
			continue
		}
		verdict, err := beforeCopy(message.Sequence)
		if err != nil {
			return stop(err)
		}
		if verdict != passCopies {
			return setBack(verdict, copied, handed)
		}
		item := frame.Envelope()
		automatic, refused := takeoverCopyRetry(frame, kind, item, message)
		switch {
		case refused != nil:
			retainRefusedDirect(item, message.Sequence, refused)
		case !automatic || record.AutomaticNext == 0:
			if err := attemptCopy(frame, kind, item, message); err != nil {
				if !automatic {
					return stop(err)
				}
				record.AutomaticNext = message.Sequence
				reportDeferred(item, message.Sequence, err)
			}
		}
		next = message.Sequence + 1
	}
	if retryAutomatic && record.AutomaticNext < next {
		retry := newTakenSubjectScan(cfg.client, record.Previous, next-1, scan.mail)
		for i, bound := 0, cfg.keptScanBound(); i < bound && record.AutomaticNext < next; i++ {
			message, err := retry.next(reads, record.AutomaticNext)
			if errors.Is(err, nats.ErrMsgNotFound) {
				record.AutomaticNext = next
				break
			}
			if err != nil {
				return stop(fmt.Errorf("read %s's deferred takeover copies from %d: %w", record.Previous, record.AutomaticNext, err))
			}
			if historical, verdict, err := takeHistoricalCustody(message); historical {
				if err != nil {
					return stop(err)
				}
				if verdict != passCopies {
					return setBack(verdict, copied, handed)
				}
				record.AutomaticNext = message.Sequence + 1
				continue
			}
			frame, kind := takenMessage(message, record, handover, base)
			if kind != takenNone && kind != takenForged && copyrules.LaneMessageRefusal(message.Subject, message.HeaderBlock) == "" &&
				judgeSource(cfg, message.Subject, message.Keep.Origin, message.Data).reason == "" {
				item := frame.Envelope()
				automatic, refused := takeoverCopyRetry(frame, kind, item, message)
				if refused != nil {
					retainRefusedDirect(item, message.Sequence, refused)
				} else if automatic {
					record.AutomaticNext = message.Sequence
					verdict, err := beforeCopy(message.Sequence)
					if err != nil {
						return stop(err)
					}
					if verdict != passCopies {
						return setBack(verdict, copied, handed)
					}
					if err := attemptCopy(frame, kind, item, message); err != nil {
						reportDeferred(item, message.Sequence, err)
						break
					}
				}
			}
			record.AutomaticNext = message.Sequence + 1
		}
		if record.AutomaticNext == next {
			record.AutomaticNext = 0
		}
	}
	reachedEnd = reachedEnd || (bounded && next > last)
	record.Next = next
	if reachedEnd && (lifeOver || record.ScanFinished) {
		record.Finished = record.AutomaticNext == 0
		record.ScanFinished = !record.Finished
	}
	if reachedEnd && !record.ScanFinished && !lifeOver && changesRecord(record) {
		record.Next = max(next, scan.mail.settledPlace(ctx, cfg, record))
	}
	switch {
	case handover && (copied > 0 || handed > 0 || record.Finished):
		cfg.logger.Info("listener handover pass copied the replaced session's unread messages to the session that replaced it and to the kept lanes of their roles",
			slog.String("role", record.Role),
			slog.String("previous_session_id", record.Previous),
			slog.String("session_id", successor),
			slog.Int("copied", copied),
			slog.Int("handed_over", handed),
			slog.Uint64("next", record.Next),
			slog.Bool("finished", record.Finished))
	case copied > 0 || record.Finished:
		cfg.logger.Info("listener takeover copy pass copied the previous holder's role messages to the role's kept lane",
			slog.String("role", record.Role),
			slog.String("previous_session_id", record.Previous),
			slog.Int("copied", copied),
			slog.Uint64("next", record.Next),
			slog.Bool("finished", record.Finished))
	}
	return settle(record, reachedEnd, nil)
}

func takeoverCopyRetry(frame copyrules.StoredFrame, kind takenKind, item contracts.Envelope, message bus.StoredMessage) (automatic bool, refused error) {
	if kind == takenDirectCopy {
		return directHandoverRetry(item, message)
	}
	_, feed := bus.ControllerFeedOf(item)
	return feed || ordinaryRoleDelivery(classifyLegacyRoleCopy(item, frame.Role())), nil
}

type passVerdict uint8

const (
	passCopies passVerdict = iota
	passWaits
	passRefused
	passPending
	passToldPending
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

func takeoverStart(ctx context.Context, cfg listenerDeliveryHandlerConfig, scan *takenSubjectScan, record bus.TakeoverRecord, since time.Time, handover bool) (uint64, bool, error) {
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
	_, controller := bus.ControllerNoticeLane(record.Role)
	from := since.UTC().Format(time.RFC3339)
	if handover || controller {
		from = "its first message"
	}
	start, err := scan.start(ctx, func(ctx context.Context, subject string) (bus.StoredMessage, error) {
		if handover || controller {
			return cfg.client.NextStoredMessage(ctx, subject, next)
		}
		return cfg.client.FirstStoredMessageSince(ctx, subject, since)
	})
	if err != nil {
		return 0, false, fmt.Errorf("read %s's own subjects from %s: %w", record.Previous, from, err)
	}
	return start, false, nil
}

func writeTakeoverRecord(ctx context.Context, cfg listenerDeliveryHandlerConfig, stored bus.StoredTakeoverRecord, record bus.TakeoverRecord) (uint64, error) {
	if hook := cfg.takeoverFaults.faults().beforeRecordWrite; hook != nil {
		hook(record.Role, record.Previous, record.Next, record.Finished)
	}
	writeCtx, cancel := clock.WithShownTimeout(cfg.clk(), ctx, takeoverRecordWindow)
	defer cancel()
	return cfg.client.WriteTakeoverRecordAt(writeCtx, stored, record)
}

type takenKind uint8

const (
	takenNone takenKind = iota
	takenRoleCopy
	takenDirectCopy
	takenForged
)

func takeCheckedFrame(frame copyrules.StoredFrame, role, previous string, handover bool) (copyrules.StoredFrame, takenKind) {
	if frame.Refusal() != "" {
		return copyrules.StoredFrame{}, takenForged
	}
	if named, underForm := formSession(frame.Subject()); underForm && named == "" {
		return copyrules.StoredFrame{}, takenNone
	}
	_, err := frame.RoleFrame()
	if err != nil {
		return copyrules.StoredFrame{}, takenNone
	}
	switch {
	case frame.Role() != "" && (frame.Role() == role || handover):
		return frame, takenRoleCopy
	case frame.Role() == "" && handover && messageToSession(frame, previous):
		return frame, takenDirectCopy
	}
	return copyrules.StoredFrame{}, takenNone
}

func takenMessage(message bus.StoredMessage, record bus.TakeoverRecord, handover bool, base time.Time) (copyrules.StoredFrame, takenKind) {
	frame, refusal := copyrules.ReadStoredFrame(message.Subject, message.Data)
	if refusal != "" {
		return copyrules.StoredFrame{}, takenForged
	}
	frame, kind := takeCheckedFrame(frame, record.Role, record.Previous, handover)
	if kind == takenDirectCopy && isHandoverPendingNotice(record.Previous, message.Subject, message.MsgID, frame.Envelope()) {
		return copyrules.StoredFrame{}, takenNone
	}
	if kind == takenRoleCopy && message.Time.Before(base.Add(-keptCopyWindow(message))) {
		if _, controller := bus.ControllerNoticeLane(frame.Role()); controller {
			item := frame.Envelope()
			if _, feed, _ := contracts.DispatchControllerFeedManifest(item); feed &&
				item.SourceEventID != "" && item.EventID == "dispatch-"+item.SourceEventID {
				return frame, kind
			}
		}
		return copyrules.StoredFrame{}, takenNone
	}
	return frame, kind
}

type takenRolePublication struct {
	subject string
	item    contracts.Envelope
	keep    bus.Keep
}

func takenCopyIdentity(role, key string, seq uint64) *bus.KeptCopyIdentity {
	return &bus.KeptCopyIdentity{Key: key, Role: role, Frame: seq, Attempt: 1}
}

func buildTakenRoleCopy(role string, item contracts.Envelope, seq uint64, keep bus.Keep) takenRolePublication {
	key := strings.TrimPrefix(item.DedupeKey, contracts.RoleForwardDedupePrefix)
	kept := item
	kept.DedupeKey = takenFrameDedupeKey(key, item.Source, seq)
	kept.HolderEpoch = nil
	keep.WriterCopy = takenCopyIdentity(role, key, seq)
	if keep.Since.IsZero() && item.KeptAt != nil {
		keep.Since = time.UnixMilli(*item.KeptAt)
	}
	keep.Receipt = bus.KeptReceipt{}
	return takenRolePublication{subject: (keptLane{role: role, keepFor: keep.For}).subject(), item: kept, keep: keep}
}

func roleCopyAdmissionTooLarge(client *bus.Client, role string, item contracts.Envelope, keep bus.Keep) error {
	if !client.UsesKeyedMessageIDs() {
		return nil
	}
	if keep.Origin == "" {
		keep.Origin = item.Topic
	}
	if keep.For == 0 {
		keep.Key = strings.TrimPrefix(item.DedupeKey, contracts.RoleForwardDedupePrefix)
	}
	keep.For = bus.KeptRoleWindowMax - time.Minute
	keep = takenFrameKeep(keep, item, time.UnixMilli(math.MaxInt64))
	copy := buildTakenRoleCopy(role, item, math.MaxUint64, keep)
	fits := func(kept contracts.Envelope) error {
		return client.KeyedKeptCopyTooLarge(copy.subject, kept, copy.keep.WriterCopy.LogicalID(), copy.keep)
	}
	err := fits(copy.item)
	if !copyTooLarge(err) {
		return err
	}
	if manifest, feed, manifestErr := contracts.DispatchControllerFeedManifest(copy.item); feed && manifestErr == nil && fits(manifest) == nil {
		return nil
	}
	return err
}

func keptRoleAdmissionTooLarge(client *bus.Client, role string, item contracts.Envelope, keep bus.Keep) error {
	if !client.UsesKeyedMessageIDs() {
		return nil
	}
	forward := (roleForward{item: item}).forwarded()
	at := int64(math.MaxInt64)
	if !keep.Since.IsZero() {
		at = keep.Since.UnixMilli()
	} else if item.KeptAt != nil {
		at = *item.KeptAt
	}
	forward.KeptAt = &at
	return roleCopyAdmissionTooLarge(client, role, forward, keep)
}

func keepTakenRoleFrame(ctx context.Context, cfg listenerDeliveryHandlerConfig, path, role string, item contracts.Envelope, seq uint64, keep bus.Keep) (bus.StoredAck, error) {
	return keepTakenRoleFrameUnless(ctx, cfg, path, role, item, seq, keep, func(kept uint64) (bool, error) {
		_, stands, err := keptMarkAt(ctx, cfg, role, kept)
		if errors.Is(err, nats.ErrMsgNotFound) {
			return true, nil
		}
		return stands, err
	})
}

func keepTakenRoleFrameUnless(ctx context.Context, cfg listenerDeliveryHandlerConfig, path, role string, item contracts.Envelope, seq uint64, keep bus.Keep, stands func(kept uint64) (bool, error)) (bus.StoredAck, error) {
	copy := buildTakenRoleCopy(role, item, seq, keep)
	copy.keep.OriginDropped = originDropReport(cfg, path, copy.keep.Origin)
	ack, err := bus.StoreKeptCopy(*copy.keep.WriterCopy, func(identity bus.KeptCopyIdentity) (bus.StoredAck, error) {
		copy.keep.WriterCopy = &identity
		return publishPastInProcess(ctx, cfg.clk(), func() (bus.StoredAck, error) {
			return publishRoleCopyWithFeedManifest(copy.item, func(kept contracts.Envelope) (bus.StoredAck, error) {
				return cfg.keepPublish(ctx, copy.subject, kept, identity.LogicalID(), copy.keep)
			})
		})
	}, stands)
	if err != nil {
		return ack, fmt.Errorf("copy role %s's message %s to its kept lane: %w", role, item.EventID, err)
	}
	return ack, nil
}

var errControllerFeedManifestUnstored = errors.New("the controller feed manifest did not store")

func publishRoleCopyWithFeedManifest(item contracts.Envelope, publish func(contracts.Envelope) (bus.StoredAck, error)) (bus.StoredAck, error) {
	ack, err := publish(item)
	var tooLarge *bus.MessageTooLargeError
	if !errors.As(err, &tooLarge) {
		return ack, err
	}
	manifest, feed, manifestErr := contracts.DispatchControllerFeedManifest(item)
	if !feed {
		return ack, err
	}
	if manifestErr != nil {
		return ack, manifestErr
	}
	ack, err = publish(manifest)
	var originTooLarge *bus.OriginTooLargeError
	if errors.As(err, &originTooLarge) {
		err = fmt.Errorf("publish the controller feed manifest with its origin %s: %w", originTooLarge.Origin, &originTooLarge.MessageTooLargeError)
	}
	if copyTooLarge(err) {
		return ack, fmt.Errorf("%w: %w", errControllerFeedManifestUnstored, err)
	}
	return ack, err
}

func takenFrameKeep(keep bus.Keep, item contracts.Envelope, storedAt time.Time) bus.Keep {
	if keep.Since.IsZero() && item.KeptAt == nil {
		keep.Since = storedAt
	}
	return keep
}

func withdrawnFrame(forwarded contracts.Envelope, key string, seq uint64) contracts.Envelope {
	mark := forwarded
	mark.DedupeKey = bus.WithdrawnCopyPrefix + takenFrameDedupeKey(key, "", seq)
	mark.Payload = ""
	mark.HolderEpoch = nil
	return mark
}

func isWithdrawnFrame(item contracts.Envelope, stored bus.StoredMessage, role string) bool {
	return bus.WithdrawnKeptFrame(stored, item, role)
}

func withdrawLateForward(ctx context.Context, cfg listenerDeliveryHandlerConfig, role, holder string, forwarded contracts.Envelope, seq uint64, keep bus.Keep) (bool, error) {
	key := strings.TrimPrefix(forwarded.DedupeKey, contracts.RoleForwardDedupePrefix)
	mark := withdrawnFrame(forwarded, key, seq)
	subject := (keptLane{role: role, keepFor: keep.For}).subject()
	keep.Receipt = bus.KeptReceipt{}
	keep.OriginDropped = originDropReport(cfg, originCopyLate, keep.Origin)
	faults := cfg.takeoverFaults.faults()
	if faults.beforeWithdraw != nil {
		faults.beforeWithdraw(role, seq)
	}
	current, _, err := readRoleClaimHolder(context.WithoutCancel(ctx), cfg, role)
	if err != nil {
		return false, fmt.Errorf("read role %s's claim before withdrawing its late forward: %w", role, err)
	}
	if current == holder {
		return false, nil
	}
	if cfg.edge != nil {
		return false, errors.New("an edge listener cannot write a withdrawal mark")
	}
	var failed error
	for range 2 {
		publishCtx, cancel := clock.WithShownTimeout(cfg.clk(), context.WithoutCancel(ctx), roleForwardTimeout)
		marked := false
		ack, err := bus.StoreKeptCopy(*takenCopyIdentity(role, key, seq), func(identity bus.KeptCopyIdentity) (bus.StoredAck, error) {
			keep.WriterCopy = &identity
			return publishPastInProcess(publishCtx, cfg.clk(), func() (bus.StoredAck, error) {
				if faults.withdrawPublish != nil {
					if err := faults.withdrawPublish(role); err != nil {
						return bus.StoredAck{}, err
					}
				}
				return cfg.keepPublish(publishCtx, subject, mark, identity.LogicalID(), keep)
			})
		}, func(kept uint64) (stands bool, err error) {
			if marked, stands, err = lateMarkAt(publishCtx, cfg, role, kept); err != nil {
				return false, fmt.Errorf("read what holds the withdrawal of role %s's forward at %d: %w", role, seq, err)
			}
			return stands, nil
		})
		cancel()
		if err != nil {
			failed = err
			continue
		}
		withdrawn := marked || !ack.Duplicate
		cfg.logger.Info("listener role send's forward was stored past its fence",
			slog.String("role", role),
			slog.String("event_id", forwarded.EventID),
			slog.Uint64("forward_sequence", seq),
			slog.Uint64("kept_sequence", ack.Sequence),
			slog.Bool("withdrawn", withdrawn))
		return withdrawn, nil
	}
	cfg.logger.Warn("listener could not confirm that a role send's forward stored past its fence is withdrawn; the send is answered 503 maybe_stored, and a takeover may still copy it",
		slog.String("role", role),
		slog.String("event_id", forwarded.EventID),
		slog.Uint64("forward_sequence", seq),
		slog.String("error", failed.Error()))
	return false, failed
}

func lateMarkAt(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string, seq uint64) (marked, reaches bool, err error) {
	if hook := cfg.takeoverFaults.faults().lateMarkRead; hook != nil {
		if err := hook(role, seq); err != nil {
			return false, false, err
		}
	}
	return keptMarkAt(ctx, cfg, role, seq)
}

func keptMarkAt(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string, seq uint64) (marked, reaches bool, err error) {
	stored, err := cfg.client.StoredMessageAt(bus.WithStoredReadOwner(ctx, bus.KeptRoleReadOwner, role), bus.KeptFilter(), seq)
	if err != nil {
		return false, false, fmt.Errorf("read role %s's kept copy at %d: %w", role, seq, err)
	}
	item, reaches := readKeptCopy(cfg, stored, role)
	return reaches && isWithdrawnFrame(item, stored, role), reaches, nil
}

type roleFrameResult struct {
	handled  bool
	ended    bool
	nakUntil time.Time
}

func controllerFeedAccepted(ctx context.Context, client *bus.Client, item contracts.Envelope) (bool, error) {
	ids := bus.ControllerFeedReceiptIDs(item)
	if len(ids) == 0 {
		return false, nil
	}
	query, cancel := context.WithTimeout(ctx, relayReceiptPublishBound)
	defer cancel()
	recorded, err := bus.AcceptedControllerFeed(query, client, ids)
	if errors.Is(err, nats.ErrStreamNotFound) {
		return false, nil
	}
	return !recorded.IsZero(), err
}

func (m *sessionRelays) takeOverCheckedFrame(ctx context.Context, sessionID, streamID string, msg bus.SessionMessage, checked copyrules.StoredFrame, reserve func() bool) roleFrameResult {
	if m.cfg.edge != nil {
		return roleFrameResult{}
	}
	frame, err := checked.RoleFrame()
	if err != nil || checked.Role() == "" {
		return roleFrameResult{}
	}
	role := checked.Role()
	eventID, _ := roleframe.FieldText("event_id", frame.EventID)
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
	item := frame.Envelope()
	accepted, err := controllerFeedAccepted(ctx, m.cfg.client, item)
	if accepted || err != nil {
		if reserve != nil && !reserve() {
			return roleFrameResult{}
		}
		if err != nil {
			return giveBack("its controller feed receipt could not be read", err)
		}
		err := msg.Ack()
		if err != nil {
			m.logger.Warn(relayUnacknowledgedLine, slog.String("session_id", sessionID),
				slog.String("role", role), slog.String("event_id", eventID), slog.Any("error", err))
		} else {
			m.takenElsewhere(sessionID, streamID, msg.StreamSeq)
		}
		return roleFrameResult{handled: true, ended: err == nil}
	}
	holder, err := relayClaimHolder(ctx, m.cfg, role)
	if err == nil && holder == sessionID {
		return roleFrameResult{}
	}
	if reserve != nil && !reserve() {
		return roleFrameResult{}
	}
	if err != nil {
		return giveBack("its role's claim could not be read", err)
	}
	uncopied, stored := endsUnlessConcrete(m.cfg, msg.Subject, item), false
	if !uncopied {
		keep := takenFrameKeep(bus.KeepOf(msg.Subject, msg.Header), item, msg.StoredAt)
		stored, err = relayCopyFrame(ctx, m.cfg, role, item, msg.StreamSeq, keep)
		uncopied = retainedCopyRefused(err)
		if uncopied {
			err = endedOriginCopy{path: originCopyRelay, role: role, origin: keep.Origin, sequence: msg.StreamSeq, item: item, refusal: err}.end(ctx, m.cfg)
		}
		if err != nil {
			return giveBack("its copy to the role's kept lane did not store", err)
		}
	}
	m.settleWithheld(sessionID, streamID, msg.StreamSeq)
	ended := true
	if err := msg.Ack(); err != nil {
		ended = false
		m.logger.Warn(relayUnacknowledgedLine,
			slog.Bool("copied", stored),
			slog.String("session_id", sessionID),
			slog.String("role", role),
			slog.String("event_id", eventID),
			slog.String("error", err.Error()))
	} else {
		m.takenElsewhere(sessionID, streamID, msg.StreamSeq)
	}
	if uncopied {
		return roleFrameResult{handled: true, ended: ended}
	}
	line := relayCopiedLine
	if !stored {
		line = relayNotCopiedLine
	}
	m.logger.Info(line,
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

func relayCopyFrame(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string, item contracts.Envelope, seq uint64, keep bus.Keep) (stored bool, err error) {
	if refuse := cfg.takeoverFaults.faults().relayCopy; refuse != nil {
		if err := refuse(role, seq); err != nil {
			return false, err
		}
	}
	copyCtx, cancel := clock.WithShownTimeout(cfg.clk(), ctx, roleKeepPublishWindow)
	defer cancel()
	ack, err := keepTakenRoleFrame(copyCtx, cfg, originCopyRelay, role, item, seq, keep)
	return err == nil && (!ack.Duplicate || ack.Resent), err
}
