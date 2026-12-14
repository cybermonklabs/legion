package catchup

import "context"

func AwaitHeadLandingForTest(ctx context.Context, s *Service, sid, cid string) (uint64, bool, error) {
	h, err := s.readHead(ctx, sid, cid)
	if err != nil {
		return 0, false, err
	}
	landed, err := s.awaitLanding(ctx, h)
	return landed.seq, landed.stale, err
}
