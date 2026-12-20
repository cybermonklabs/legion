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
	landed, err := s.awaitLanding(ctx, s.store, h)
	if err != nil {
		return listenerwire.CatchupContextHead{}, err
	}
	confirmed, err := s.confirm(ctx, s.store, h, landed)
	if err != nil {
		return listenerwire.CatchupContextHead{}, err
	}
	return *confirmed.value, nil
}
