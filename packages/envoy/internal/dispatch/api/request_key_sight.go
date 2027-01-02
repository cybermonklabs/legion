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

func rereadsBesideUnaskedHooks(routes []core.ApiRoute) []string {
	var refused []string
	for _, route := range routes {
		if route.Hooks.Reread != nil && (route.Hooks.WithholdsStoredSuccess != nil || route.Hooks.Recovery != nil) {
			refused = append(refused, route.Method+" "+route.Pattern)
		}
	}
	return refused
}

// A lost answer of a write that names an issue or a project passes the rule, since it has no words. A write that answers
// from a record of its own would say them after all, and the rule that a row's KeyedFor selects can. An operation's cannot.
func recoveredNamingWrites(routes []core.ApiRoute) []string {
	var refused []string
	for _, route := range routes {
		if !usecases.KeyedMethod(route) {
			continue
		}
		switch usecases.KeptAnswerOf(route) {
		case routing.KeptIssue, routing.KeptProject, routing.KeptQuestion, routing.KeptCheck, routing.KeptRun:
			if route.Recovery.Keyed.Replay != nil || route.Resumes || route.KeyedFor != nil && !route.Ref.NamesOperation() {
				refused = append(refused, route.Method+" "+route.Pattern)
			}
		}
	}
	return refused
}
