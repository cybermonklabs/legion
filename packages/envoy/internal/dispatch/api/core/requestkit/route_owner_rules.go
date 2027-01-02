package requestkit

import (
	"context"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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

var everyRouteOwnerRules = []ownerrule.Rule{
	store.OwnerReadsAccess, store.OwnerFiltersIssueKeys, store.OwnerRecordsSessionUse, legion.OwnerReadsFence,
<<<<<<< 4ed2100ed8ec8c0fc1821a65c70630d6beea8f14
	store.OwnerWritesTextReferences, store.OwnerStatesDerivedGraph, store.OwnerJudgesSpecForm,
=======
	store.OwnerWritesTextReferences, store.OwnerStatesDerivedGraph, store.OwnerRecordsReachedSession,
	store.OwnerJudgesSpecForm, store.OwnerPublishesRankOrders,
>>>>>>> 7d74987e09d8
}
