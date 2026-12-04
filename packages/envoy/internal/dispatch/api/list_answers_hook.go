package api

import "net/http"

// forgetListAnswers is POST /api/v1/artifacts/_test/list-answers/forget and POST
// /api/v2/_test/artifacts/list-answers/forget: it drops every comment list and activity feed answer
// each process keeps (listAnswers, list_answers.go), and answers once every process has
// (runTestHookEverywhere), or 504 TEST_HOOK_TIMEOUT after testHookTimeout. Test-only: mounted by
// routes() only when Deps.TestHooksEnabled is set.
//
// The browser harness calls it after it puts a seeded corpus back by SQL
// (packages/dispatch/e2e/corpus-snapshot.ts). Each restore repeats the created_at and the last_seq
// of every issue the corpus holds, which are what an activity feed's validator hashes
// (eventFeedETag): two rows that each add events to one restored issue reach the same sequence,
// and the second row's read would be written the bytes the first row's read kept. A process keeps
// what it answered, so every process forgets, whichever one the call reached; a process that
// answered nothing of the corpus forgets nothing it needed. `_test/quiesce` forgets nothing, so a
// test that quiesces mid-test keeps the answers it read before.
func (s *server) forgetListAnswers(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	s.runTestHookEverywhere(w, r, testHookCall{Hook: hookForgetListAnswers})
}
