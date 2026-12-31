package conversationkit

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// refuseOwnerBeforeResolving answers, from the pool and locking nothing, the refusal that the locked
// check would give, before a comment's mentions are resolved or an upload's file is stored. The
// locked check still decides, since the owner can close in between.
func (s *Server) RefuseOwnerBeforeResolving(ctx context.Context, owner core.Owner, write core.ClosedWrite) error {
	pool, err := s.ReadyPool()
	if err != nil {
		return err
	}
	return core.OpenOwnerRefusal(ctx, pool, owner, write)
}
