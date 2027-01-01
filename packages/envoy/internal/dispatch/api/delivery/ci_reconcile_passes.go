package delivery

import (
	"cmp"

	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/processes"
)

func (s *Server) CiPassLiveWindow() time.Duration {
	return cmp.Or(s.ProcessLiveWindow, processes.LiveWindow)
}
