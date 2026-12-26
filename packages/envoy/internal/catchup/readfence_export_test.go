package catchup

import (
	"context"
	"errors"
)

// ReadFenceForTest reads context cid of session sid's head key at the leader on s's pinned
// connection and writes the read fence over the head it read (readFence) under cause, a label of
// ReadFencesSeries. It answers the revision of the head it fenced.
func ReadFenceForTest(ctx context.Context, s *Service, sid, cid, cause string) (uint64, error) {
	conn, err := s.pinned()
	if err != nil {
		return 0, err
	}
	h, err := s.readHead(ctx, conn, sid, cid)
	if err != nil {
		return 0, err
	}
	return h.revision, s.readFence(ctx, conn, h, readFenceCause(cause))
}

// ReadFenceRefusedForTest reports whether err is a read fence a later write of its head refused.
func ReadFenceRefusedForTest(err error) bool { return errors.Is(err, errHeadMoved) }
