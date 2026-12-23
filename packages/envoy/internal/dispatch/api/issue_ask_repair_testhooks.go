//go:build testhooks

package api

import "net/http"

// askRepairHookAnswer is what the ask repair's test hook answers: the ids of the asks the repair
// opened again, oldest first, an empty list where it opened none.
type askRepairHookAnswer struct {
	Opened []string `json:"opened"`
}

// repairIssueAsksHook answers POST /api/v1/issues/{key}/_test/ask-repair: it runs the ask repair
// for the issue the path names (repairIssueAsksOf), as the startup pass and each interval's pass
// run it for every candidate issue, and answers the asks it opened again. Test-only: mounted by
// routes() only when Deps.TestHooks.Enabled is set, so a driver can hold the repair to its rules
// for an issue it set up, which no route starts otherwise (RunIssueAskRepair). It runs in this
// process alone: the repair reads and writes only the database, under the issue's owner lock.
func (s *server) repairIssueAsksHook(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	var opened []string
	if _, err := s.repairIssueAsksOf(r.Context(), r.PathValue("key"), &opened); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if opened == nil {
		opened = []string{}
	}
	WriteJSON(w, http.StatusOK, askRepairHookAnswer{Opened: opened})
}
