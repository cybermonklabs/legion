package issues

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

const resultRolesNamedMetric = "envoy_dispatch_result_roles_named_total"

const resultRoleNamedMessage = "dispatch: a result write named its role"

func RegisterResultRolesNamed(registry *metrics.Registry) *metrics.Counter {
	if registry == nil {
		return nil
	}
	return registry.NewCounter(resultRolesNamedMetric,
		"Result writes whose body named a role, by whether the named role is the role Dispatch stored: yes, or no (another role, or no role, stored). A later release of dispatch://INFRA-3994 refuses a named role once this stays at 0.")
}

func (s *Server) noteResultRoleNamed(issue, session string, held bool) {
	answer := "no"
	if held {
		answer = "yes"
	}
	s.ResultRolesNamed.Inc([2]string{"held", answer})
	s.Log().Info(resultRoleNamedMessage, "issue", issue, "session", session, "held", answer)
}
