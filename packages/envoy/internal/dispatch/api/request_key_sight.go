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

func (s *server) rowRulesNotStated() (leavingOutRecovery, statingWhatNoneCan []string) {
	if len(s.operations) == 0 {
		return nil, nil
	}
	for _, row := range s.tableRoutes() {
		name := row.Method + " " + row.Pattern
		operation, replaced := s.operations[name]
		if !replaced {
			continue
		}
		if row.Recovery.Handler != nil && operation.Hooks.Recovery == nil {
			leavingOutRecovery = append(leavingOutRecovery, name)
		}
		for _, rule := range []struct {
			field  string
			stated bool
		}{
			{"Recovery.Resumes", row.Recovery.Keyed.Resumes},
			{"Recovery.Refuse", row.Recovery.Keyed.Refuse != nil},
			{"Recovery.BeforeClaim", row.Recovery.Keyed.ReplayBeforeClaim != nil},
			{"KeyedFor", row.KeyedFor != nil},
			{"Reread", row.Reread != nil},
			{"WithholdsStoredSuccess", row.WithholdsStoredSuccess != nil},
			{"AuthorizeBeforeRun", row.AuthorizeBeforeRun != nil},
		} {
			if rule.stated {
				statingWhatNoneCan = append(statingWhatNoneCan, name+" ("+rule.field+")")
			}
		}
	}
	return leavingOutRecovery, statingWhatNoneCan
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
