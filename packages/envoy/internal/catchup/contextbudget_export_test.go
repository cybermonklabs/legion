package catchup

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func ReadContextBudgetForTest(ctx context.Context, s *Service, sid, cid string) (listenerwire.CatchupContextByteBudget, uint64, error) {
	conn, err := s.finishingPinned()
	if err != nil {
		return listenerwire.CatchupContextByteBudget{}, 0, err
	}
	subject, err := native.ContextBudgetKeySubject(sid, cid)
	if err != nil {
		return listenerwire.CatchupContextByteBudget{}, 0, err
	}
	return s.readContextBudget(ctx, conn, subject)
}

func StartContextRefundForTest(s *Service, sid, cid string, charge int64, answered time.Time) {
	s.startContextRefund(sid, cid, charge, answered)
}

func PendingContextRefundsForTest(s *Service) int {
	s.refunds.mu.Lock()
	defer s.refunds.mu.Unlock()
	return len(s.refunds.pending)
}

func ChargeContextPartForTest(ctx context.Context, s *Service, sid, cid, key string, value []byte) error {
	ctx, request, _ := s.beginContextBudgetRequest(ctx, sid, cid)
	defer func() { request.finish(time.Now()) }()
	ctx = s.headWriteBound(ctx)
	conn, err := s.pinned()
	if err != nil {
		return err
	}
	if err := s.chargeContextStores(ctx, conn, sid, cid, []contextStoreUnit{{keys: []topicKey{{subject: keyPrefix() + key, value: value}}, part: true}}); err != nil {
		return err
	}
	if err := s.ensureKey(ctx, conn, sid, cid, key, value, 0); err != nil {
		return err
	}
	return nil
}

func WriteContextBudgetForTest(ctx context.Context, s *Service, conn *bus.Client, sid, cid string, value listenerwire.CatchupContextByteBudget, revision uint64, refund bool) (uint64, error) {
	subject, err := native.ContextBudgetKeySubject(sid, cid)
	if err != nil {
		return 0, err
	}
	kind := kindBudgetCharge
	if refund {
		kind = kindBudgetRefund
	}
	return s.writeContextBudget(ctx, conn, subject, value, revision, kind, nil)
}
