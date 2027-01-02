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

// A lost answer of a write that names an issue or a project passes the rule, since it has no words. A write that answers
// from a record of its own would say them after all.
func recoveredNamingWrites(routes []core.ApiRoute) []string {
	var refused []string
	for _, route := range routes {
		if !usecases.KeyedMethod(route) {
			continue
		}
		switch usecases.KeptAnswerOf(route) {
		case routing.KeptIssue, routing.KeptProject, routing.KeptQuestion, routing.KeptCheck, routing.KeptRun, routing.KeptJudged:
			if route.Recovery.Keyed.Replay != nil || route.Resumes || route.KeyedFor != nil {
				refused = append(refused, route.Method+" "+route.Pattern)
			}
		}
	}
	return refused
}

func unjudgedRepeats(routes []core.ApiRoute) []string {
	var refused []string
	for _, route := range routes {
		if usecases.KeptAnswerOf(route) == routing.KeptJudged && route.AuthorizeStoredSuccess == nil {
			refused = append(refused, route.Method+" "+route.Pattern)
		}
	}
	return refused
}
