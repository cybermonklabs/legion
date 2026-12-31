package delivery

import (
	"cmp"

	"time"

	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

const (
	mergeBotShadowReadBound = 101 * time.Second
)

func (s *Server) forwardMergeBound() time.Duration {
	return cmp.Or(s.ForwardMergeReadBound, conflicts.ClientTimeout+httpanswer.OwnBoundMargin)
}
