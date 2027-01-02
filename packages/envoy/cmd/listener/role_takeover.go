package main

import (
	"cmp"
	"context"
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
	"errors"
	"fmt"
	"log/slog"
	"math"
=======
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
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
	"github.com/sjawhar/envoy/listenerwire/native"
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
	claimHandoverWindow time.Duration
	laneBusyPause       time.Duration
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

func narrowFormerHolder(ctx context.Context, d *listenerDeps, logger *logging.Logger, role, claimant, former string) {
	recordFollowedTopics(ctx, d, former, sentSeries(d.checkCounters.RecordWrites, "term", "role_claim"), true, logger)
	lane, controller := bus.ControllerNoticeLane(role)
	if !controller {
		return
	}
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
	faults := cfg.takeoverFaults.faults()
	if skip := faults.skipClaimHandover; skip != nil && skip(role) {
		return
	}
	var cancel context.CancelFunc
	if faults.claimHandoverWindow > 0 {
		ctx, cancel = context.WithTimeout(ctx, faults.claimHandoverWindow)
	} else {
		ctx, cancel = clock.WithShownTimeout(cfg.clk(), ctx, roleKeepHandoverWindow)
	}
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
			if errors.Is(err, errTakeoverTermOver) {
				cfg.logger.Info("listener takeover copy passes stopped: "+errTakeoverTermOver.Error()+"; the sweep of the pod holding the lease next goes on from each record",
					slog.String("role", stored.Record.Role),
					slog.String("previous_session_id", stored.Record.Previous),
					slog.String("record", stored.Subject))
				return mayHaveCopied, nil
			}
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
	side := cfg.sides.of(record.Role)
	switch {
	case side.service() && !handover:
		return setBack(passWaits, 0, 0)
	case !side.service() && !side.listener():
		return result, fmt.Errorf("read role %s's claim: %w", record.Role, cfg.sides.away(record.Role, side.away))
	}
	previousHolds, err := takenRoleHeldBy(ctx, cfg, side, record.Role, record.Previous)
	if err != nil {
		return result, fmt.Errorf("read role %s's claim: %w", record.Role, err)
	}
	var fence *handoverFence
	if handover {
		fence = &handoverFence{cfg: cfg, previous: record.Previous, successor: successor}
	}
	verdict := passCopies
	switch {
	case previousHolds:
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
		copyCtx, stopCopy, err := takeoverWriteContext(ctx, cfg)
		if err != nil {
			return err
		}
		defer stopCopy()
		switch kind {
		case takenRoleCopy:
			if side := cfg.sides.of(frame.Role()); side.service() {
				break
			} else if !side.listener() {
				return cfg.sides.away(frame.Role(), side.away)
			}
			result.mayHaveCopied = result.mayHaveCopied || frame.Role() == record.Role
			var accepted bool
			if accepted, err = controllerFeedAccepted(ctx, cfg.client, item); err != nil || accepted {
				break
			}
			keep := takenFrameKeep(message.Keep, item, message.Time)
			_, err = keepTakenRoleFrame(copyCtx, cfg, originCopyTakeover, frame.Role(), item, message.Sequence, keep)
			if copyTooLarge(err) && !errors.Is(err, errControllerFeedManifestUnstored) || errors.Is(err, bus.ErrInvalidKeptIdentity) {
				ended := endedOriginCopy{path: originCopyTakeover, role: frame.Role(), origin: keep.Origin, subject: message.Subject, sequence: message.Sequence, item: item, refusal: err}
				err = ended.end(copyCtx, cfg)
				break
			}
			if err == nil {
				copied++
				if frame.Role() != record.Role && !slices.Contains(others, frame.Role()) {
					others = append(others, frame.Role())
				}
			}
		case takenDirectCopy:
			err = handOverDirectFrame(copyCtx, cfg, record.Previous, successor, frame, message)
			if copyTooLarge(err) {
				ended := endedOriginCopy{path: originCopyHandover, replaced: record.Previous, origin: message.Keep.Origin, subject: message.Subject, addressed: addressedSubject(message, item), sequence: message.Sequence, item: item, refusal: err}
				err = ended.end(copyCtx, cfg)
				break
			}
			if err == nil {
				handed++
			}
		}
		if cutByTerm(err, copyCtx, ctx) {
			return errTakeoverTermOver
		}
		return err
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
				if errors.Is(err, errTakeoverTermOver) {
					return result, err
				}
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
						if errors.Is(err, errTakeoverTermOver) {
							return result, err
						}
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

func takenRoleHeldBy(ctx context.Context, cfg listenerDeliveryHandlerConfig, side roleSide, role, sessionID string) (bool, error) {
	if side.service() {
		return cfg.sides.namesHolder(ctx, role, sessionID)
	}
	holder, _, err := readRoleClaimHolder(ctx, cfg, role)
	return holder == sessionID, err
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
	termCtx, stop, err := takeoverWriteContext(ctx, cfg)
	if err != nil {
		return 0, err
	}
	defer stop()
	if hook := cfg.takeoverFaults.faults().beforeRecordWrite; hook != nil {
		hook(record.Role, record.Previous, record.Next, record.Finished)
	}
	writeCtx, cancel := clock.WithShownTimeout(cfg.clk(), termCtx, takeoverRecordWindow)
	defer cancel()
	sequence, err := cfg.client.WriteTakeoverRecordAt(writeCtx, stored, record)
	if cutByTerm(err, termCtx, ctx) {
		return 0, errTakeoverTermOver
	}
	return sequence, err
}

var errTakeoverTermOver = errors.New("this pod's receive term is over, or another pod may hold the machine's lease")

func takeoverWriteContext(ctx context.Context, cfg listenerDeliveryHandlerConfig) (context.Context, context.CancelFunc, error) {
	bounded, stop, current := cfg.takeoverTerm.hold(ctx)
	if !current {
		return nil, nil, errTakeoverTermOver
	}
	return bounded, stop, nil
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

<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
func takenMessage(message bus.StoredMessage, record bus.TakeoverRecord, handover bool, base time.Time) (copyrules.StoredFrame, takenKind) {
	frame, refusal := copyrules.ReadStoredFrame(message.Subject, message.Data)
	if refusal != "" {
		return copyrules.StoredFrame{}, takenForged
=======
func takenMessage(message bus.StoredMessage, record bus.TakeoverRecord, handover bool, base time.Time) (roleframe.Frame, takenKind) {
	frame, kind := takenFrame(message.Subject, message.Data, record.Role, record.Previous, handover)
	switch kind {
	case takenRoleCopy:
		if message.Keep.Receipts && retiredControllerNotice(frame.Envelope(), frame.Role, message.MsgID) {
			return roleframe.Frame{}, takenNone
		}
	case takenDirectCopy:
		item := frame.Envelope()
		if isHandoverPendingNotice(record.Previous, message.Subject, message.MsgID, item) ||
			((message.SessionOnly || strings.HasPrefix(message.Subject, native.BrokerWakePrefix)) && brokerReceipt(item)) {
			return roleframe.Frame{}, takenNone
		}
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
	}
	frame, kind := takeCheckedFrame(frame, record.Role, record.Previous, handover)
	if kind == takenDirectCopy && isHandoverPendingNotice(record.Previous, message.Subject, message.MsgID, frame.Envelope()) {
		return copyrules.StoredFrame{}, takenNone
	}
	if kind == takenRoleCopy && message.Time.Before(base.Add(-bus.KeptCopyWindow(message, listenerRoleKeepWindow))) {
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

<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
type takenRolePublication struct {
	subject string
	item    contracts.Envelope
	keep    bus.Keep
}

func takenCopyIdentity(role, key string, seq uint64) *bus.KeptCopyIdentity {
	return &bus.KeptCopyIdentity{Key: key, Role: role, Frame: seq, Attempt: 1}
}

func buildTakenRoleCopy(role string, item contracts.Envelope, seq uint64, keep bus.Keep) takenRolePublication {
=======
func brokerReceipt(item contracts.Envelope) bool {
	if item.Source != "envoy" || item.SourceSession != "" {
		return false
	}
	var payload struct {
		Type      string `json:"type"`
		RequestID string `json:"request_id"`
		State     string `json:"state"`
	}
	if json.Unmarshal([]byte(item.Payload), &payload) != nil {
		return false
	}
	return payload.Type == "secret-request" && payload.RequestID != "" &&
		(payload.State == "expired" || payload.State == "denied") &&
		item.PayloadSummary == "secret request "+payload.State
}

var oldControllerOutboxKey = regexp.MustCompile(`^legion-outbox:[1-9][0-9]*(:[1-9][0-9]*)?(:r[1-9][0-9]*)?$`)

func retiredControllerNotice(item contracts.Envelope, role, msgID string) bool {
	lane, controller := bus.ControllerNoticeLane(role)
	topicRole, roleTopic := roleframe.RoleOfTopic(item.Topic)
	if !controller || item.Source != "agent" || (!roleTopic || topicRole != role) && item.Topic != lane {
		return false
	}
	project := strings.TrimSuffix(strings.TrimPrefix(lane, contracts.LegionNoticeTopicPrefix), contracts.ControllerNoticeSuffix)
	sourceProject, daemon := strings.CutPrefix(item.SourceSession, contracts.LegionDaemonSessionPrefix)
	if !daemon || !strings.EqualFold(project, sourceProject) {
		return false
	}
	original := takenFrameOriginal(item, msgID, role)
	key := strings.TrimPrefix(strings.TrimPrefix(original.DedupeKey, contracts.RoleForwardDedupePrefix), bus.PublishDedupePrefix)
	if !oldControllerOutboxKey.MatchString(key) {
		return false
	}
	var payload struct {
		Kind   string `json:"kind"`
		Origin string `json:"origin"`
		Class  string `json:"class"`
		Key    string `json:"key"`
	}
	if json.Unmarshal([]byte(item.Payload), &payload) != nil {
		return false
	}
	kind, issue, hasIssue := strings.Cut(item.PayloadSummary, " on ")
	if !hasIssue || issue == "" || kind == "" || payload.Kind != kind {
		return false
	}
	if payload.Origin == "" && payload.Class == "" && payload.Key == "" {
		return legacyControllerClass(kind) != ""
	}
	return payload.Origin == "daemon" && payload.Key == key && payload.Class != "" &&
		payload.Class == legacyControllerClass(kind)
}

// legacyControllerClasses holds the kinds an older daemon sent its controller and the class it
// marked each with. The pi-envoy plugin settles the same notices unseen from its own copy;
// packages/contracts/fixtures/retired-controller-notice-kinds.json holds the map both packages'
// tests compare their copy with.
var legacyControllerClasses = map[string]string{
	"held":                       "escalation",
	"architect-escalation":       "escalation",
	"triage":                     "wake",
	"slot-free":                  "wake",
	"todo":                       "wake",
	"tick":                       "wake",
	"parked-decision":            "wake",
	"project-paused":             "wake",
	"project-resumed":            "wake",
	"pod-wait-held":              "wake",
	"architect-stalled":          "wake",
	"intake-gave-up":             "wake",
	"core-obligation-controller": "wake",
	"worker-died":                "wake",
	"update-stalled":             "wake",
	"agent-question":             "wake",
	"agent-decision":             "wake",
	"memory-guard-kill":          "wake",
	"production-check-held":      "wake",
	"merge-unread":               "wake",
}

func legacyControllerClass(kind string) string { return legacyControllerClasses[kind] }

func keepTakenRoleFrame(ctx context.Context, cfg listenerDeliveryHandlerConfig, path, role string, item contracts.Envelope, seq uint64, keep bus.Keep) (bus.StoredAck, error) {
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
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
	kept, err := cfg.client.KeptCopyAt(ctx, role, seq)
	if err != nil {
		return false, false, err
	}
	reaches = keptCopyReaches(cfg, kept)
	return reaches && isWithdrawnFrame(kept.Item, kept.Stored, role), reaches, nil
}

type roleFrameResult struct {
	handled  bool
	ended    bool
	left     bool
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

<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
func (m *sessionRelays) takeOverCheckedFrame(ctx context.Context, sessionID, streamID string, msg bus.SessionMessage, checked copyrules.StoredFrame, reserve func() bool) roleFrameResult {
	if m.cfg.edge != nil {
=======
func (m *sessionRelays) takeOverFrame(ctx context.Context, sessionID, streamID string, msg bus.SessionMessage, frame roleframe.Frame, reserve func() bool) roleFrameResult {
	if len(frame.Data) == 0 {
		return roleFrameResult{}
	}
	role := frame.Role
	if role == "" {
		role, _ = bus.ControllerNoticeRole(msg.Subject)
	}
	if role == "" {
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
		return roleFrameResult{}
	}
	frame, err := checked.RoleFrame()
	if err != nil || checked.Role() == "" {
		return roleFrameResult{}
	}
	role := checked.Role()
	eventID, _ := roleframe.FieldText("event_id", frame.EventID)
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
	leave := func() roleFrameResult {
		m.logger.Info("listener session relay left a role message to the session's next relay: this pod's receive term is over, or another pod may hold the machine's lease",
			slog.String("session_id", sessionID),
			slog.String("role", role),
			slog.String("event_id", eventID),
			slog.Uint64("stream_seq", msg.StreamSeq))
		return roleFrameResult{handled: true, left: true}
	}
	_, fence, _ := m.fencedTerm()
	termCtx, stopTerm, current := m.termContext(ctx)
	if !current {
		return leave()
	}
	defer stopTerm()
	termOver := func() bool {
		_, current, left := m.fencedTerm()
		return left <= 0 || current != fence
	}
	if termOver() {
		return leave()
=======
	if bus.KeepOf(msg.Subject, msg.Header).Receipts && retiredControllerNotice(frame.Envelope(), role, msg.Header.Get(nats.MsgIdHdr)) {
		if reserve != nil && !reserve() {
			return roleFrameResult{}
		}
		err := msg.Ack()
		if err != nil {
			m.logger.Warn("listener could not acknowledge a retired Legion controller notice",
				slog.String("role", role), slog.String("event_id", eventID), slog.String("error", err.Error()))
		}
		return roleFrameResult{handled: true, ended: err == nil}
	}
	if m.cfg.edge != nil || frame.Role == "" {
		return roleFrameResult{}
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
	}
	giveBack := func(why string, err error) roleFrameResult {
		if termOver() {
			return leave()
		}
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
	accepted, err := controllerFeedAccepted(termCtx, m.cfg.client, item)
	if termOver() {
		return leave()
	}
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
	side := m.cfg.sides.of(role)
	if side.service() {
		holds, err := m.cfg.sides.namesHolder(termCtx, role, sessionID)
		if termOver() {
			return leave()
		}
		switch {
		case err == nil && holds:
			return roleFrameResult{}
		case reserve != nil && !reserve():
			return roleFrameResult{}
		case err == nil:
			err = errors.New("another session, or nobody, holds it there")
		}
		return giveBack("the role service serves its role and does not name this session as its holder", err)
	}
	holder, err := relayClaimHolder(termCtx, m.cfg, role)
	if termOver() {
		return leave()
	}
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
		stored, err = relayCopyFrame(termCtx, m.cfg, role, item, msg.StreamSeq, keep)
		uncopied = retainedCopyRefused(err)
		if uncopied {
			err = endedOriginCopy{path: originCopyRelay, role: role, origin: keep.Origin, subject: msg.Subject, sequence: msg.StreamSeq, delivered: msg.Delivered, item: item, refusal: err}.end(termCtx, m.cfg)
		}
		if err != nil {
			return giveBack("its copy to the role's kept lane did not store", err)
		}
	}
	if termOver() {
		return leave()
	}
	ended := m.settleWithheld(sessionID, streamID, msg)
	if ended {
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
