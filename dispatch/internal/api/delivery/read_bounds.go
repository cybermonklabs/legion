package delivery

import (
	"cmp"

	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/httpanswer"
	"github.com/cybermonklabs/legion/dispatch/internal/mergewindow/conflicts"
)

const (
	mergeBotShadowReadBound = 130 * time.Second
)

func (s *Server) forwardMergeBound() time.Duration {
	return cmp.Or(s.ForwardMergeReadBound, conflicts.ClientTimeout+httpanswer.OwnBoundMargin)
}
