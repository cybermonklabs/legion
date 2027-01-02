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
// from a record of its own would say them after all. Under KeptUnderParent the rule reads the answer of an operation's
// Recovery too (RefuseRecovered), where that Recovery doesn't resume the write, and the answer of no other record.
func recoveredNamingWrites(routes []core.ApiRoute) []string {
	var refused []string
	for _, route := range routes {
		if !usecases.KeyedMethod(route) {
			continue
		}
		keyed := route.Keyed()
		replays := keyed.Replay != nil
		switch usecases.KeptAnswerOf(route) {
		case routing.KeptUnderParent:
			replays = replays && route.Hooks.Recovery == nil
			fallthrough
		case routing.KeptIssue, routing.KeptProject, routing.KeptQuestion, routing.KeptCheck, routing.KeptRun:
			if replays || keyed.Resumes || route.KeyedFor != nil {
				refused = append(refused, route.Method+" "+route.Pattern)
			}
		}
	}
	return refused
}
