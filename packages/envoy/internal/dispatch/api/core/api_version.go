package core

import (
	"context"
	"net/http"
)

type ApiVersion int

const (
	ApiV1 ApiVersion = 1
	ApiV2 ApiVersion = 2
)

type MountKey struct{}

type Mount struct {
	Version ApiVersion   `json:"-" dispatch:"private"`
	Route   *ApiRoute    `json:"-" dispatch:"private"`
	Name    string       `json:"-" dispatch:"private"`
	LoneCRs LoneCRWarner `json:"-" dispatch:"private"`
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
