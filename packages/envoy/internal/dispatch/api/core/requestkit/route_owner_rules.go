package requestkit

import (
	"context"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	dispatchgithub "github.com/sjawhar/envoy/internal/dispatch/github"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Server) WithRouteOwnerRules(route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
	declare := ownerRulesOf(route)
	return func(w http.ResponseWriter, r *http.Request) {
		handler(w, r.WithContext(declare(r.Context())))
	}
}

func (*Server) JudgeOwnerRules(ctx context.Context, _ core.Queryer, _ core.RuleCaller, step *core.RuleStep, _ []byte) (LayerJudgement, error) {
	return LayerJudgement{Marked: ownerRulesOf(*step.Route)(ctx)}, nil
}

func ownerRulesOf(route core.ApiRoute) func(context.Context) context.Context {
	name := route.Method + " " + route.Pattern
	rules := append(slices.Clone(everyRouteOwnerRules), route.OwnerRules...)
	if RouteWrites(route) {
		rules = append(rules, store.OwnerMaintainsRequestKeys)
	}
	return func(ctx context.Context) context.Context {
		return store.WithOwnerRules(ctx, name, rules)
	}
}

// everyRouteOwnerRules holds the rules that any route can need. dispatchgithub.OwnerReadsSnippetGenerations and
// dispatchgithub.OwnerStartsComparedGeneration are among them because a writer's comparison of a commit with a branch,
// which many routes make, reads the generation of the repository before it asks GitHub and makes its row where it has
// none (delivery's stored branch answers), and a reader's comparison reads it.
var everyRouteOwnerRules = []ownerrule.Rule{
	store.OwnerReadsAccess, store.OwnerFiltersIssueKeys, store.OwnerRecordsSessionUse, legion.OwnerReadsFence,
	store.OwnerWritesTextReferences, store.OwnerStatesDerivedGraph, store.OwnerJudgesSpecForm,
	store.OwnerPublishesRankOrders, dispatchgithub.OwnerReadsSnippetGenerations, dispatchgithub.OwnerStartsComparedGeneration,
}
