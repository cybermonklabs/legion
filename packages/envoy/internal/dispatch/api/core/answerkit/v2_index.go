package answerkit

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
