package api

import (
	"container/list"
	"net/http"
	"time"
)

// forgetDatabase is POST /api/v1/database/_test/forget and POST /api/v2/_test/database/forget:
// every process serving the database forgets what it kept from it (forgetDatabaseReads), and
// keeps its pools and their connections. The browser harness calls it after each restore of a
// block's seeded state (e2e/reset.ts), which writes back the same ids, timestamps and sequence
// values in place, so a key under which a process kept an answer during the last row would find
// that answer again. It answers once every process has run it (runTestHookEverywhere). Test-only:
// mounted only under Deps.TestHooksEnabled.
func (s *server) forgetDatabase(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	s.runTestHookEverywhere(w, r, testHookCall{Hook: hookForgetDatabase})
}

// forgetDatabaseReads drops every answer this process keeps from what it read of the database
// where the key that finds the answer is an id or a count the database keeps: the list answers
// (by their validators, which the question-map revisions and the rows' versions make), the
// comment lists (each built forward from its stamp), the parsed question blocks (by document and
// version), the routes' roster (by the stored answer's sent_at) and the documents' cold readings
// (by version and row, docs.Service.ForgetColdReads). The harness restores a block's seeded rows
// in place between rows, and the restore holds those ids and counts again for other content, so a
// kept answer would be served for the restored rows. What the process keeps by the content it
// read (display trees, footnote parses, spec files), from GitHub (snippets, check runs, responses,
// tokens), for a resident room (which the harness's quiesce closes first) or for the GitHub
// intakes' routing (the delivery settings, which no page reads) stays. It opens and closes no
// connection.
func (s *server) forgetDatabaseReads() {
	if s.listAnswers != nil {
		s.listAnswers.DeleteFunc(func(listAnswerKey) bool { return true })
	}
	if lists := s.commentLists; lists != nil {
		lists.mu.Lock()
		lists.items = map[commentListKey]*list.Element{}
		lists.order = list.New()
		lists.held, lists.evicted = 0, 0
		lists.mu.Unlock()
	}
	if s.questionBlocksCache != nil {
		s.questionBlocksCache.Clear()
	}
	if docs, ok := s.deps.Docs.(interface{ ForgetColdReads() }); ok {
		docs.ForgetColdReads()
	}
	s.rosters.mu.Lock()
	s.rosters.built, s.rosters.builtSent = routeRoster{}, time.Time{}
	s.rosters.mu.Unlock()
}
