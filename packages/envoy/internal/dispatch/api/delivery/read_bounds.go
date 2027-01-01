package delivery

import (
	"cmp"

	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/httpanswer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/conflicts"
)

const (
	mergeBotShadowReadBound = 130 * time.Second
)

func (s *Server) forwardMergeBound() time.Duration {
	return cmp.Or(s.ForwardMergeReadBound, conflicts.ClientTimeout+httpanswer.OwnBoundMargin)
}
