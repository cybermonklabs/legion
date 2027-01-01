package delivery

import (
	apicore "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func RegisterCheckStatesState(s *apicore.Server) {
	s.CheckStatesSchedule = CheckStatesProduction
}
