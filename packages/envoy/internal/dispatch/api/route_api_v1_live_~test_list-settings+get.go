package api

import "net/http"

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/live/_test/list-settings",
	Auth:        authAny,
	Description: "Test hook: {events: string[]} of decimal event IDs actually handed to reader's logical list views of kind on this process since the last list-settings DELETE, in delivery order, before matching row sets. Shared tabs add no copy; duplicate handoffs remain visible.",
	Handler:     (*server).getListMarkLog,
	TestHook:    true,
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: listMarkLogResponse{}, Params: listMarkLogQuery{}},
})
