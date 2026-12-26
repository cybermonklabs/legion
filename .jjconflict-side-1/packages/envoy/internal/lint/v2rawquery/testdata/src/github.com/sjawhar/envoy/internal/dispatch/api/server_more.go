package api

import "net/http"

// readFormsV2 is a /api/v2 handler that parses the form, and asks for the session through a
// reader the rows' census lists.
func (s *server) readFormsV2(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	_ = readSession(r)
}

// readSession is a reader the rows' census lists, whose read is in a function literal.
func readSession(r *http.Request) string {
	return func() string { return r.URL.Query().Get("session") }()
}

// queryWriter is a writer the rows' census does not name: a /api/v2 handler's w.WriteHeader
// reaches its WriteHeader through http.ResponseWriter.
type queryWriter struct {
	http.ResponseWriter
	request *http.Request
}

func (w *queryWriter) WriteHeader(status int) {
	_ = w.request.URL.RawQuery
	w.ResponseWriter.WriteHeader(status)
}
