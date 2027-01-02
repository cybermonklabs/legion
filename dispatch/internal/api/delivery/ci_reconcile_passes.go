package delivery

import (
	"cmp"

	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/processes"
)

func (s *Server) CiPassLiveWindow() time.Duration {
	return cmp.Or(s.ProcessLiveWindow, processes.LiveWindow)
}
