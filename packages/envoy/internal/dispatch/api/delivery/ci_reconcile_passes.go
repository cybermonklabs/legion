package delivery

import (
	"cmp"

	"time"

	"github.com/sjawhar/envoy/internal/dispatch/processes"
)

func (s *Server) CiPassLiveWindow() time.Duration {
	return cmp.Or(s.ProcessLiveWindow, processes.LiveWindow)
}
