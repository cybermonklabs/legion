package delivery

import (
	apicore "github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func RegisterCheckStatesState(s *apicore.Server) {
	s.CheckStatesSchedule = CheckStatesProduction
}
