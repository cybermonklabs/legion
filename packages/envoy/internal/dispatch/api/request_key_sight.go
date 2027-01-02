package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func unstatedKeptAnswers(routes []core.ApiRoute) []string {
	var refused []string
	for _, route := range routes {
		unjudged := !requestkit.SightReadsPathRow(route.Sight) && usecases.KeptAnswerOf(route) == routing.KeptUnstated
		if usecases.KeyedMethod(route) && (unjudged || usecases.LeavesOutRowsKeptAnswer(route)) {
			refused = append(refused, route.Method+" "+route.Pattern)
		}
	}
	return refused
}

func (s *server) rowRulesNoOperationStates() []string {
	if len(s.operations) == 0 {
		return nil
	}
	var refused []string
	for _, row := range s.tableRoutes() {
		name := row.Method + " " + row.Pattern
		if _, replaced := s.operations[name]; !replaced {
			continue
		}
		for _, rule := range []struct {
			field  string
			stated bool
		}{
			{"Recovery", row.Recovery.Handler != nil},
			{"KeyedFor", row.KeyedFor != nil},
			{"Reread", row.Reread != nil},
			{"WithholdsStoredSuccess", row.WithholdsStoredSuccess != nil},
			{"AuthorizeBeforeRun", row.AuthorizeBeforeRun != nil},
		} {
			if rule.stated {
				refused = append(refused, name+" ("+rule.field+")")
			}
		}
	}
	return refused
}

// A lost answer of a write that names an issue or a project passes the rule, since it has no words. A write that answers
// from a record of its own would say them after all.
func recoveredNamingWrites(routes []core.ApiRoute) []string {
	var refused []string
	for _, route := range routes {
		if !usecases.KeyedMethod(route) {
			continue
		}
		switch usecases.KeptAnswerOf(route) {
		case routing.KeptIssue, routing.KeptProject, routing.KeptQuestion, routing.KeptCheck, routing.KeptRun:
			if route.Recovery.Keyed.Replay != nil || route.Resumes || route.KeyedFor != nil {
				refused = append(refused, route.Method+" "+route.Pattern)
			}
		}
	}
	return refused
}
