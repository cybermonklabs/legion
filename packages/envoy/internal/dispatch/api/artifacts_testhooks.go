//go:build testhooks

package api

import "net/http"

// quiesceDocuments closes every live document on every process, flushing each through the store,
// and waits for the settlements in flight. Test-only: mounted by routes() only when
// Deps.TestHooks.Enabled is set, so a browser-test harness can truncate its database between
// scenarios with no document the previous scenario had open still writing to it. It answers only
// once every process has closed its documents (runTestHookEverywhere): a room still open on
// another process would write to the tables the harness truncates next. It stops the settlements
// still armed on a timer rather than running them (docs.Service.Quiesce), so a document that owed
// one still owes it afterwards, and a test that needs the document settled loads its room, whose
// load arms the settlement again.
func (s *server) quiesceDocuments(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	s.runTestHookEverywhere(w, r, testHookCall{Hook: hookQuiesceDocuments})
}
