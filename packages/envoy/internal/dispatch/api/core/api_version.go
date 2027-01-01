package core

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

type ApiVersion int

const (
	ApiV1 ApiVersion = 1
	ApiV2 ApiVersion = 2
)

type MountKey struct{}

type Mount struct {
	Version   ApiVersion              `json:"-" dispatch:"private"`
	Route     *ApiRoute               `json:"-" dispatch:"private"`
	Name      string                  `json:"-" dispatch:"private"`
	LoneCRs   LoneCRWarner            `json:"-" dispatch:"private"`
	Policy    *apirefusal.RoutePolicy `json:"-" dispatch:"private"`
	PlanWrite *apirefusal.RoutePolicy `json:"-" dispatch:"private"`
}

func RequestAPIVersion(r *http.Request) ApiVersion {
	if r == nil {
		return ApiV1
	}
	return ContextAPIVersion(r.Context())
}

func ContextAPIVersion(ctx context.Context) ApiVersion {
	if served, ok := ctx.Value(MountKey{}).(*Mount); ok {
		return served.Version
	}
	return ApiV1
}

func (version ApiVersion) refusalForm() apirefusal.Form {
	if version == ApiV2 {
		return apirefusal.V2
	}
	return apirefusal.V1
}

func (route ApiRoute) RefusalFormForAPI() apirefusal.Form {
	if route.Version == ApiV2 && route.RefusalForm == RefusalProblem {
		return apirefusal.V2Problem
	}
	return route.Version.refusalForm()
}

func RequestRefusalForm(r *http.Request) apirefusal.Form {
	if r == nil {
		return apirefusal.V1
	}
	served, ok := r.Context().Value(MountKey{}).(*Mount)
	switch {
	case !ok:
		return apirefusal.V1
	case served.Route != nil:
		return served.Route.RefusalFormForAPI()
	}
	return served.Version.refusalForm()
}

func MountedRoute(ctx context.Context) (*ApiRoute, bool) {
	served, ok := ctx.Value(MountKey{}).(*Mount)
	if !ok || served.Route == nil {
		return nil, false
	}
	return served.Route, true
}

func RouteName(ctx context.Context) string {
	if served, ok := ctx.Value(MountKey{}).(*Mount); ok {
		return served.Name
	}
	return ""
}

var mountedRoute = MountedRoute
