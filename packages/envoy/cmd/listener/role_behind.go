package main

import (
	"context"
	"errors"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
)

const roleKeptOlderWaits roleKeepReason = "older_waits"

const edgeOlderWait = publishDeliveryWindow / 2

type olderKept struct {
	stored  bus.StoredMessage
	claimed bool
	err     error
}

type olderLook struct {
	older    *olderKept
	searched bus.KeptSearch
	emptied  bool
}

func (l *olderLook) read(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string, item contracts.Envelope) (*olderKept, error) {
	lane := keptLane{role: role}
	head, err := readKeptLaneHead(ctx, cfg.client, lane)
	l.emptied = err == nil && !head.left && len(head.cursor.Gaps) == 0
	if err != nil || l.emptied {
		return nil, err
	}
	if l.older != nil && l.older.err == nil && head.cursor.Standing(l.older.stored.Sequence) == bus.KeptDone {
		l.older = nil
	}
	look := keptLook{cfg: cfg, lane: lane, cursor: head.cursor, last: head.last, searched: l.searched}
	stored, err := look.next(ctx, 0)
	l.searched = look.searched
	claimed := head.cursor.ClaimOutstanding(head.written, cfg.now)
	var awaited *keptWalkAwaited
	if errors.As(err, &awaited) {
		cfg.roleKeepDrains.walks.ask(awaited)
		return &olderKept{claimed: claimed, err: err}, nil
	}
	if errors.Is(err, nats.ErrMsgNotFound) {
		l.emptied = !look.unread
		return nil, nil
	}
	if err != nil {
		return nil, reportedUnread(err)
	}
	if checked, refusal := copyrules.ReadStoredFrame(stored.Subject, stored.Data); refusal == "" && bus.MsgIDKey(checked.Envelope()) == bus.MsgIDKey(item) {
		return nil, nil
	}
	return &olderKept{stored: stored, claimed: claimed}, nil
}

func (s *roleSides) olderMayWait(role string) (place uint64, may bool) {
	if place = s.place(role).Number; place == 0 {
		return 0, false
	}
	emptied, _ := s.emptied.Load(role)
	return place, emptied != place
}

func (s *roleSides) noneWaits(role string, place uint64) {
	if place != 0 {
		s.emptied.Store(role, place)
	}
}

func goesBehind(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string, item contracts.Envelope) bool {
	place, mayWait := cfg.sides.olderMayWait(role)
	if !mayWait || cfg.edge != nil {
		return false
	}
	ctx, cancel := clock.WithShownTimeout(cfg.clk(), ctx, listenerClaimReadTimeout)
	defer cancel()
	var look olderLook
	older, err := look.read(ctx, cfg, role, item)
	if look.emptied {
		cfg.sides.noneWaits(role, place)
	}
	return older != nil || err != nil && !errors.Is(err, bus.ErrUnreadableSubject)
}

func (s *roleSend) goesIntoLane() bool {
	_, mayWait := s.d.sides.olderMayWait(s.role)
	return mayWait && len(s.unsettled) == 0 && s.d.delivery.edge == nil
}

func (s *roleSend) intoLaneBehind() {
	if s.fitsNoLane() {
		return
	}
	kept, err := s.keepForNextHolder()
	if !s.answersKept(kept, err, func() {
		s.record.charge.stored()
		s.delivered(sendDelivered, s.shown, s.holder)
	}) {
		s.keepFailed(err)
	}
}

func (s *roleSend) edgeWaitOver(ctx context.Context) bool {
	deadline, _ := ctx.Deadline()
	return s.d.delivery.edge != nil && !s.d.clk().Now().Before(deadline.Add(-edgeOlderWait))
}
