package core

import "net/http"

type ServerRouteState struct {
	ResultsRefusal   string              `json:"-" dispatch:"private"`
	DeploysRefusal   string              `json:"-" dispatch:"private"`
	ApproveRefusal   string              `json:"-" dispatch:"private"`
	ReadOnlyRefusal  string              `json:"-" dispatch:"private"`
	PublisherRefusal string              `json:"-" dispatch:"private"`
	BrokerRoutes     map[string]bool     `json:"-" dispatch:"private"`
	RouteIndex       []RouteIndexEntry   `json:"-" dispatch:"private"`
	RouteIndexV2     []RouteIndexV2Entry `json:"-" dispatch:"private"`

	V2Routes         []ApiRoute       `json:"-" dispatch:"private"`
	OpenAPIV2Handler http.HandlerFunc `json:"-" dispatch:"private"`

	OpenAPIInternalHandler http.HandlerFunc `json:"-" dispatch:"private"`
	ReferenceReads         *http.ServeMux   `json:"-" dispatch:"private"`
	EndedRoutes            map[string]bool  `json:"-" dispatch:"private"`
	RouteRegistries        RouteRegistries  `json:"-" dispatch:"private"`
}
