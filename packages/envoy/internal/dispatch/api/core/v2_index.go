package core

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type RouteIndexV2Entry struct {
	Method       string                      `json:"method"`
	Path         string                      `json:"path"`
	Auth         string                      `json:"auth"`
	Scopes       []string                    `json:"scopes"`
	Description  string                      `json:"description"`
	Resource     string                      `json:"resource"`
	Kind         string                      `json:"kind"`
	Key          string                      `json:"key"`
	Query        []string                    `json:"query" description:"The query keys the route reads, in order, session among them where the route takes a session; the route refuses any other key, 400 QUERY_KEY_UNKNOWN."`
	TimeFields   []string                    `json:"time_fields"`
	Position     *routing.RouteIndexPosition `json:"position"`
	List         *RouteIndexList             `json:"list"`
	CrossProject bool                        `json:"cross_project"`
}

// RouteIndexQueryOf lists the query keys that the route's decoder reads, in order: every key its
// query declares, and session unless the route takes none (NoSession).
func RouteIndexQueryOf(route ApiRoute) []string {
	query, err := CompileV2Query(route.Query)
	if err != nil {
		return []string{}
	}
	keys := query.Declared()
	if route.NoSession {
		keys = slices.DeleteFunc(keys, func(key string) bool { return key == "session" })
	}
	return keys
}

type RouteIndexList struct {
	DefaultLimit *int `json:"default_limit"`
	MaxLimit     *int `json:"max_limit"`
	MinLimit     int  `json:"min_limit"`
}

func RouteIndexPositionOf(route ApiRoute) *routing.RouteIndexPosition {
	if route.Position == (routing.PositionField{}) {
		return nil
	}
	return &routing.RouteIndexPosition{Field: route.Position.Field, Type: string(route.Position.Type)}
}

func RouteIndexListOf(route ApiRoute) *RouteIndexList {
	query, err := CompileV2Query(route.Query)
	if err != nil {
		return nil
	}
	if _, pages := query.Field("limit"); !pages {
		return nil
	}
	least, fallback, most := route.List.Limits()
	list := &RouteIndexList{MinLimit: least}
	if !route.List.Whole {
		list.DefaultLimit, list.MaxLimit = &fallback, &most
	}
	return list
}
