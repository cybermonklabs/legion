package core

import "net/http"

type ServerRouteState struct {
	ResultsRefusal string
	DeploysRefusal string
	ApproveRefusal string
	RouteIndex     []RouteIndexEntry
	RouteIndexV2   []RouteIndexV2Entry

	ReferenceReads  *http.ServeMux
	RouteRegistries RouteRegistries
}
