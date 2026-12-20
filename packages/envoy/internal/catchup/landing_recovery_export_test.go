package catchup

import (
	"context"

	"github.com/sjawhar/envoy/listenerwire"
)

func ConfirmHeadForTest(ctx context.Context, s *Service, sid, cid string) (listenerwire.CatchupContextHead, error) {
	h, err := s.readHead(ctx, s.store, sid, cid)
	if err != nil {
		return listenerwire.CatchupContextHead{}, err
	}
	landed, err := s.awaitLanding(ctx, s.store, h, landingStep2)
	if err != nil {
		return listenerwire.CatchupContextHead{}, err
	}
	confirmed, err := s.confirm(ctx, s.store, h, landed)
	if err != nil {
		return listenerwire.CatchupContextHead{}, err
	}
	return *confirmed.value, nil
}

// WitnessHeadForTest writes pair as the witness of the registration the head of context cid of
// session sid holds, as a reader that resolved it writes its witness record.
func WitnessHeadForTest(ctx context.Context, s *Service, sid, cid string, pair listenerwire.CatchupHeadPair) (listenerwire.CatchupContextHead, error) {
	h, err := s.readHead(ctx, s.store, sid, cid)
	if err != nil {
		return listenerwire.CatchupContextHead{}, err
	}
	witnessed, err := s.writeWitness(ctx, s.store, h, pair)
	if err != nil {
		return listenerwire.CatchupContextHead{}, err
	}
	return *witnessed.value, nil
}
