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

func (s *server) rowRulesNotStated() (statingWhatNoneCan, leavingOut []string) {
	if len(s.operations) == 0 {
		return nil, nil
	}
	for _, row := range s.tableRoutes() {
		name := row.Method + " " + row.Pattern
		operation, replaced := s.operations[name]
		if !replaced {
			continue
		}
		if row.WithholdsStoredSuccess != nil && operation.Hooks.WithholdsStoredSuccess == nil {
			leavingOut = append(leavingOut, name+" (WithholdsStoredSuccess)")
		}
		if row.KeyedFor != nil && operation.Hooks.KeyedFor == nil {
			leavingOut = append(leavingOut, name+" (KeyedFor)")
		}
		if row.Reread != nil && operation.Hooks.Reread == nil {
			leavingOut = append(leavingOut, name+" (Reread)")
		}
		if row.Keyed().Resumes && !operation.Resumes {
			leavingOut = append(leavingOut, name+" (Resumes)")
		}
		for _, rule := range []struct {
			field  string
			stated bool
		}{
			{"Recovery", row.Recovery.Handler != nil},
			{"BeforeClaim", row.Recovery.Keyed.ReplayBeforeClaim != nil},
			{"AuthorizeBeforeRun", row.AuthorizeBeforeRun != nil},
			{"KeepsDecision", row.KeepsDecision != nil},
		} {
			if rule.stated {
				statingWhatNoneCan = append(statingWhatNoneCan, name+" ("+rule.field+")")
			}
		}
	}
	return statingWhatNoneCan, leavingOut
}

func rereadPastJudge(routes []core.ApiRoute) []string {
	var refused []string
	for _, route := range routes {
		if route.Hooks.Reread != nil && (route.Hooks.AuthorizeStoredSuccess != nil || route.Hooks.WithholdsStoredSuccess != nil) {
			refused = append(refused, route.Method+" "+route.Pattern)
		}
	}
	return refused
}

// A lost answer of a write that names an issue or a project passes the rule, since it has no words. A write that answers
// from a record of its own would say them after all. A row's KeyedFor can select such an answer. An operation's cannot,
// since a routing.KeyedRule says only whether the request takes a key.
func recoveredNamingWrites(routes []core.ApiRoute) []string {
	var refused []string
	for _, route := range routes {
		if !usecases.KeyedMethod(route) {
			continue
		}
		switch usecases.KeptAnswerOf(route) {
		case routing.KeptIssue, routing.KeptProject, routing.KeptQuestion, routing.KeptCheck, routing.KeptRun:
			if route.Recovery.Keyed.Replay != nil || route.Resumes || route.KeyedFor != nil && route.Hooks.KeyedFor == nil {
				refused = append(refused, route.Method+" "+route.Pattern)
			}
		}
	}
	return refused
}
