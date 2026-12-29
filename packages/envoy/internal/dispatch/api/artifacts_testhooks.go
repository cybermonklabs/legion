//go:build testhooks

package api

import "net/http"

func (s *server) quiesceDocuments(w http.ResponseWriter, r *http.Request) {
	s.runTestHookEverywhere(w, r, testHookCall{Hook: hookQuiesceDocuments})
}
