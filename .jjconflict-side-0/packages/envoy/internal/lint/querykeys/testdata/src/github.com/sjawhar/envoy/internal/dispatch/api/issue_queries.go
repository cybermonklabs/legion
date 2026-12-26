package api

import "net/http"

// listIssues serves GET /api/v1/issues, whose query struct names status and limit.
func (s *server) listIssues(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	_ = query.Get("status")           // allowed: named by its route's query struct
	_ = query.Has("limit")            // allowed: a tag's name, its options left out
	_ = query.Get("session")          // allowed: querykeys.Exceptions names it
	_ = r.Header.Get("Authorization") // allowed: a header, no query read
	_ = query.Get("undeclared_key")   // want `^querykeys: issue_queries\.go reads the query key "undeclared_key", which no parameters struct of routes_shapes\.go names: add it to that route's query struct, or to querykeys\.Exceptions with the reason it is not a parameter of the route$`
	_ = query.Get("offset")           // want `^querykeys: issue_queries\.go reads the query key "offset"`
	_ = query.Get("undeclared_key")   // allowed: the same key, reported at its first read
	_ = query.Get("-")                // want `^querykeys: issue_queries\.go reads the query key "-"`
}
