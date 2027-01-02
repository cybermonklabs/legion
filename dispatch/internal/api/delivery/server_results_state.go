package delivery

import (
	apicore "github.com/cybermonklabs/legion/dispatch/internal/api/core"
)

func RegisterCheckStatesState(s *apicore.Server) {
	s.CheckStatesSchedule = CheckStatesProduction
}
