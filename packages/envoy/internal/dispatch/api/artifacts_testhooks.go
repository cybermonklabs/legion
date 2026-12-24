//go:build testhooks

package api

import "net/http"

func (s *server) quiesceDocuments(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	s.runTestHookEverywhere(w, r, testHookCall{Hook: hookQuiesceDocuments})
}
