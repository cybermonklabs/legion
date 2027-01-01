package checks

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
)

func RegisterResultsMetrics(s *core.Server, deps core.Deps) {
	s.ResultRolesNamed = apiissues.RegisterResultRolesNamed(deps.Metrics)
}
