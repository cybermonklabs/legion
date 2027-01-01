package core

import "github.com/sjawhar/envoy/internal/dispatch/platform/routing"

type RouteIndexV2Entry struct {
	Method       string                      `json:"method"`
	Path         string                      `json:"path"`
	Auth         string                      `json:"auth"`
	Scopes       []string                    `json:"scopes"`
	Description  string                      `json:"description"`
	Resource     string                      `json:"resource"`
	Kind         string                      `json:"kind"`
	Key          string                      `json:"key"`
	TimeFields   []string                    `json:"time_fields"`
	Position     *routing.RouteIndexPosition `json:"position"`
	List         *RouteIndexList             `json:"list"`
	CrossProject bool                        `json:"cross_project"`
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

// RouteIndexListOf are the bounds of the page that route serves, or nil where it serves none. Of a
// route with cases they are the largest limit that a case takes, and the default that the cases
// share, if they do.
func RouteIndexListOf(route ApiRoute) *RouteIndexList {
	var list *RouteIndexList
	for answering := range AnsweringRoutes([]ApiRoute{route}) {
		query, err := CompileV2Query(answering.Query)
		if err != nil {
			continue
		}
		if _, pages := query.Field("limit"); !pages {
			continue
		}
		least, fallback, most := answering.List.Limits()
		switch {
		case list == nil && answering.List.Whole:
			list = &RouteIndexList{MinLimit: least}
		case list == nil:
			list = &RouteIndexList{DefaultLimit: &fallback, MaxLimit: &most, MinLimit: least}
		case list.MaxLimit != nil:
			*list.MaxLimit = max(*list.MaxLimit, most)
			if list.DefaultLimit != nil && *list.DefaultLimit != fallback {
				list.DefaultLimit = nil
			}
		}
	}
	return list
}
