package catchup

import "context"

func AwaitHeadLandingForTest(ctx context.Context, s *Service, sid, cid string) (uint64, bool, error) {
	h, err := s.readHead(ctx, s.store, sid, cid)
	if err != nil {
		return 0, false, err
	}
	landed, err := s.awaitLanding(ctx, s.store, h, landingStep2)
	return landed.seq, landed.stale, err
}
