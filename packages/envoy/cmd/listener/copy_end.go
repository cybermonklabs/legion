package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

type copyTarget struct {
	role, session string
}

func (t copyTarget) key() string {
	if t.session != "" {
		return "session." + t.session
	}
	return t.role
}

func (t copyTarget) attr() slog.Attr {
	if t.session != "" {
		return slog.String("target_session", t.session)
	}
	return slog.String("role", t.role)
}

type copyIdentity struct {
	key      string
	msgID    string
	sequence uint64
	keep     bus.Keep
	keptAt   time.Time
}

func storedIdentity(stored bus.StoredMessage) copyIdentity {
	return copyIdentity{key: strconv.FormatUint(stored.Sequence, 10), msgID: stored.MsgID, sequence: stored.Sequence, keep: stored.Keep, keptAt: keptCopyStart(stored)}
}

func takenIdentity(seq uint64, msgID string, keep bus.Keep) copyIdentity {
	return copyIdentity{key: strconv.FormatUint(seq, 10), msgID: msgID, sequence: seq, keep: keep, keptAt: keep.Since}
}

func unstoredIdentity(msgID string, keep bus.Keep) copyIdentity {
	return copyIdentity{key: keyedEventID(msgID), msgID: msgID, keep: keep}
}

type endingCopy struct {
	target    copyTarget
	id        copyIdentity
	item      contracts.Envelope
	held      bool
	forwarded bool
}

func copyTooLargeReason(err error) (deadLetterReason, bool) {
	var refusal *bus.CopyTooLargeError
	switch {
	case !errors.As(err, &refusal):
		return "", false
	case refusal.OriginTooLarge():
		return deadLetterOriginTooLarge, true
	}
	return deadLetterTooLarge, true
}

func (c endingCopy) tooLarge(cfg *listenerDeliveryHandlerConfig, at time.Time, err error) (keptCopyVerdict, bool) {
	reason, refused := copyTooLargeReason(err)
	if !refused {
		return keptCopyVerdict{}, false
	}
	return keptEndVerdict(cfg, c, at, reason), true
}

func keptCopyEnding(cfg listenerDeliveryHandlerConfig, target copyTarget, id copyIdentity, judged keptCopyVerdict) (end keptCopyPublish, refusal error, publishes bool) {
	switch judged.step {
	case keptCopyDeadLetter:
		end, refusal = keptCopyDeadLetterEnd(cfg, target, id, judged)
		return end, refusal, true
	case keptCopyExpiryNotice:
		return keptCopyExpiryEnd(cfg, target.role, id, judged), nil, true
	}
	return keptCopyPublish{}, nil, false
}

func endUnkeptCopy(ctx context.Context, cfg listenerDeliveryHandlerConfig, c endingCopy, judged keptCopyVerdict) error {
	end, refusal, publishes := keptCopyEnding(cfg, c.target, c.id, judged)
	switch {
	case !publishes:
		if judged.report != nil {
			judged.report(nil)
		}
		return nil
	case refusal != nil:
		reportKeptCopyEnd(cfg, judged, end.report, refusal)
		return nil
	}
	published := end.publish(ctx)
	if published != nil && !forwardRefused(published) {
		return fmt.Errorf("%s: %w", end.what, published)
	}
	reportKeptCopyEnd(cfg, judged, end.report, published)
	return nil
}

func endCopyTooLarge(ctx context.Context, cfg listenerDeliveryHandlerConfig, c endingCopy, err error) (bool, error) {
	if _, refused := copyTooLargeReason(err); !refused {
		return false, nil
	}
	judged, _ := c.tooLarge(&cfg, cfg.now(), err)
	return true, endUnkeptCopy(ctx, cfg, c, judged)
}

func markTooLargeFrame(ctx context.Context, cfg listenerDeliveryHandlerConfig, taken endingCopy, holding takenHolding, err error) (bus.StoredAck, takenHolding, bool, error) {
	if _, refused := copyTooLargeReason(err); !refused {
		return bus.StoredAck{}, holding, false, nil
	}
	role := taken.target.role
	if testerCtrl("new-letter-no-mark") && holding == takenHeldByEnd {
		return bus.StoredAck{}, holding, true, nil
	}
	ack, err := storeTakenCopy(ctx, cfg, role, takenFrameMark(taken.item, holding), taken.id.msgID, taken.id.keep)
	if err == nil && ack.Duplicate {
		holding, err = takenHoldingAt(ctx, cfg, role, ack.Sequence)
	}
	return ack, holding, true, err
}

func endLaneCopyTooLarge(cfg listenerDeliveryHandlerConfig, c endingCopy, err error) bool {
	if _, refused := copyTooLargeReason(err); !refused {
		return false
	}
	judged, _ := c.tooLarge(&cfg, cfg.now(), err)
	ctx, cancel := clock.WithShownTimeout(cfg.clk(), cfg.roleForwards.endsUntilStop(), laneEndBound)
	defer cancel()
	var pause time.Duration
	for {
		attempt, cancelAttempt := clock.WithShownTimeout(cfg.clk(), ctx, laneEndAttemptBound)
		failure := endUnkeptCopy(attempt, cfg, c, judged)
		cancelAttempt()
		if failure == nil {
			return true
		}
		pause = roleKeepDrainBackoff(pause)
		if ctx.Err() == nil && cfg.clk().Sleep(ctx, pause) == nil {
			continue
		}
		keptEndReport(&cfg, c, judged.drop.reason, keptCopyUntold{}, bus.KeptCopyUntoldEndUnsent)(failure)
		return true
	}
}

const (
	laneEndAttemptBound = 5 * time.Second
	laneEndBound        = 2*laneEndAttemptBound + roleKeepDrainRetryPause
	laneEndStopBound    = roleForwardTimeout / 2
)

const roleKeptCopySupersededLine = "listener ended a too-large copy of a kept role message without a dead letter: its current copy carries the message"

type supersededCopies []supersededCopy

type supersededCopy struct {
	sequence uint64
	report   func()
}

func (s *supersededCopies) take(cfg listenerDeliveryHandlerConfig, c endingCopy, err error) bool {
	reason, refused := copyTooLargeReason(err)
	if !refused {
		return false
	}
	if slices.ContainsFunc(*s, func(taken supersededCopy) bool { return taken.sequence == c.id.sequence }) {
		return true
	}
	if testerCtrl("new-superseded-at-take") {
		cfg.roleKeptCopySuperseded.Inc([2]string{"reason", string(reason)})
	}
	*s = append(*s, supersededCopy{sequence: c.id.sequence, report: func() {
		cfg.roleKeptCopySuperseded.Inc([2]string{"reason", string(reason)})
		item := c.item
		cfg.logger.DeliveryLog(slog.LevelWarn, roleKeptCopySupersededLine, "", item.Topic, item.EventID, "superseded",
			c.target.attr(),
			slog.String("source_session", item.SourceSession),
			slog.String("source_event_id", item.SourceEventID),
			slog.String("dedupe_key", item.DedupeKey),
			slog.Uint64("sequence", c.id.sequence),
			slog.String("reason", string(reason)))
	}})
	return true
}

func (s *supersededCopies) report() {
	for _, taken := range *s {
		taken.report()
	}
	*s = nil
}

func keptEndVerdict(cfg *listenerDeliveryHandlerConfig, c endingCopy, at time.Time, reason deadLetterReason) keptCopyVerdict {
	kind := bus.ClassifyKeptCopyFor(c.item, c.id.keep.For)
	step := keptDropStep(kind)
	untold := unaccountedKeptCopy(kind, c.forwarded)
	if step == keptCopyExpiryNotice && !c.held {
		step, untold = keptCopyEnd, keptCopyUntold{untold: true, kind: bus.KeptCopyUntoldDispatchNoNotice, forwarded: c.forwarded}
	}
	return keptCopyVerdict{
		step:   step,
		item:   c.item,
		at:     at,
		drop:   keptRoleDrop{reason: reason, forwarded: c.forwarded},
		report: keptEndReport(cfg, c, reason, untold, bus.KeptCopyUntoldLetterRefused),
	}
}

func keptEndReport(cfg *listenerDeliveryHandlerConfig, c endingCopy, reason deadLetterReason, untold keptCopyUntold, refusedKind string) func(refusal error) {
	item := c.item
	return func(refusal error) {
		ended := untold
		if refusal != nil && !testerCtrl("new-refused-letter-told") {
			ended = keptCopyUntold{untold: true, kind: refusedKind, forwarded: c.forwarded}
		}
		cfg.messagesDelivered.Inc([2]string{"delivery_status", "failed"})
		ended.count(*cfg, reason)
		attrs := append([]slog.Attr{
			c.target.attr(),
			slog.String("source_session", item.SourceSession),
			slog.String("source_event_id", item.SourceEventID),
			slog.String("dedupe_key", item.DedupeKey),
			slog.Uint64("sequence", c.id.sequence),
			slog.String(bus.KeptCopyReasonKey, string(reason)),
		}, ended.attrs()...)
		if refusal != nil {
			attrs = append(attrs, slog.String("error", refusal.Error()))
		}
		cfg.logger.DeliveryLog(ended.level(slog.LevelWarn), bus.KeptCopyEndedLine, "", item.Topic, item.EventID, "failed", attrs...)
	}
}
