package api

import "net/http"

// listPeople serves GET /api/v1/people, whose query struct names offset, name and role.
func (s *server) listPeople(w http.ResponseWriter, r *http.Request) {
	_ = r.URL.Query().Get("offset") // allowed: named by its route's query struct
	_ = r.FormValue("name")         // allowed: named by its route's query struct, a key FormValue reads from the query
	_ = r.PostFormValue("role")     // allowed: named by its route's query struct, which the rule takes for PostFormValue as for FormValue
}
