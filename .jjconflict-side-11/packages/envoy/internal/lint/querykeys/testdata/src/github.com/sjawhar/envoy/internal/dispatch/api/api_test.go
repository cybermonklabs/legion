package api

import "net/http"

func readInATest(r *http.Request) {
	_ = r.URL.Query().Get("test_only") // allowed: a test file, which the rule does not read
}
