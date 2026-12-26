package api

import "net/http"

// unreadHandler, unreadShape and unreadBody are values the route reader cannot read: no method of
// package api, no routeShape literal, no requestBody literal.
var (
	unreadHandler http.HandlerFunc = func(w http.ResponseWriter, r *http.Request) {}
	unreadShape                    = routeShape{Params: peopleQuery{}}
	unreadBody                     = requestBody{Kind: bodyUpload, Type: uploadInput{}}
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method:  http.MethodGet,
		Pattern: "/unread",
		Handler: unreadHandler, // want `^querykeys: a route declaration whose handler or parameters the rule cannot read: a Handler that is no method of package api`
	}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method:  http.MethodGet,
		Pattern: "/unread/shape",
		Handler: s.listPeople,
		Shape:   unreadShape, // want `^querykeys: a route declaration whose handler or parameters the rule cannot read: a Shape that is no routeShape literal`
	}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method:  http.MethodPost,
		Pattern: "/unread/body",
		Handler: s.listPeople,
		Body:    unreadBody, // want `^querykeys: a route declaration whose handler or parameters the rule cannot read: a Body that is no requestBody literal`
	}
})
