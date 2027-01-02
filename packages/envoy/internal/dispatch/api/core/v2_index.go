package core

import "github.com/sjawhar/envoy/internal/dispatch/platform/routing"

func RouteIndexPositionOf(route ApiRoute) *routing.RouteIndexPosition {
	if route.Position == (routing.PositionField{}) {
		return nil
	}
	return &routing.RouteIndexPosition{Field: route.Position.Field, Type: string(route.Position.Type)}
}

func RouteIndexListOf(route ApiRoute) *routing.RouteIndexList {
	query, err := route.QuerySchema()
	if err != nil {
		return nil
	}
	if _, pages := query.Field("limit"); !pages {
		return nil
	}
	least, fallback, most := route.List.Limits()
	list := &routing.RouteIndexList{MinLimit: least}
	if !route.List.Whole {
		list.DefaultLimit, list.MaxLimit = &fallback, &most
	}
	return list
}
