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
		if usecases.KeyedMethod(route) && !requestkit.SightReadsPathRow(route.Sight) && usecases.KeptAnswerOf(route) == routing.KeptUnstated {
			refused = append(refused, route.Method+" "+route.Pattern)
		}
	}
	return refused
}

func (s *server) rowRulesNotStated() (leftOut, statedByNone []string) {
	if len(s.operations) == 0 {
		return nil, nil
	}
	for _, row := range s.tableRoutes() {
		name := row.Method + " " + row.Pattern
		operation, replaced := s.operations[name]
		if !replaced {
			continue
		}
		recovery := operation.Hooks.Recovery
		for _, rule := range []struct {
			field  string
			stated bool
		}{
			{"Recovery", row.Recovery.Handler != nil && recovery == nil},
			{"Recovery.Refuse", row.Recovery.Keyed.Refuse != nil && recovery != nil && recovery.Refuse == nil},
			{"Resumes", row.Keyed().Resumes && !operation.Resumes},
		} {
			if rule.stated {
				leftOut = append(leftOut, name+" ("+rule.field+")")
			}
		}
		for _, rule := range []struct {
			field  string
			stated bool
		}{
			{"Recovery.BeforeClaim", row.Recovery.Keyed.ReplayBeforeClaim != nil},
			{"KeyedFor", row.KeyedFor != nil},
			{"Reread", row.Reread != nil},
			{"WithholdsStoredSuccess", row.WithholdsStoredSuccess != nil},
			{"AuthorizeBeforeRun", row.AuthorizeBeforeRun != nil},
		} {
			if rule.stated {
				statedByNone = append(statedByNone, name+" ("+rule.field+")")
			}
		}
	}
	return leftOut, statedByNone
}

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
