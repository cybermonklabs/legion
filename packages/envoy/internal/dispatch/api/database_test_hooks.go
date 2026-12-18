package api

import (
	"container/list"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/pglisten"
)

// holdDatabase is POST /api/v1/database/_test/hold and POST /api/v2/_test/database/hold: this
// process stops using its database, so the browser harness can copy the database or put a copy
// back under it (e2e/harness-postgres.ts). No connection of the process dials until
// releaseDatabase or store.ConnectionHoldBound, and every pool closes its idle connections at once
// and each other one as it comes back (store.Pool.HoldConnectionsForTest); the harness ends the
// backends of the connections held longer, a listener's or a lease's. It acts on the process the
// call lands on, and needs no database itself: the harness's shared agent token is matched in
// memory (credentialOf). Test-only: mounted only under Deps.TestHooksEnabled.
func (s *server) holdDatabase(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	if err := s.deps.Store.Pool.HoldConnectionsForTest(); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, testHookOK{})
}

// releaseDatabase is POST /api/v1/database/_test/release and POST /api/v2/_test/database/release:
// this process uses its database again after holdDatabase, and forgets what it kept from the
// database it had before (forgetDatabaseReads). Its authentication needs no database, which the
// process cannot reach until this call has released it. Test-only: mounted only under
// Deps.TestHooksEnabled.
func (s *server) releaseDatabase(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	if err := s.deps.Store.Pool.ReleaseConnectionsForTest(); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.forgetDatabaseReads()
	WriteJSON(w, http.StatusOK, testHookOK{})
}

// listenerBackoff is the redial wait of this process's own listeners - the delivery hub's, the
// event stream relay's and the test hooks' fan-out's: none while holdDatabase holds the database,
// and pglisten.RedialBackoff's otherwise (pglisten.RedialAtOnceWhile, store.Pool.DatabaseHeld).
// The harness ends their backends during the hold, and a listener back only a second or more into
// the next row would keep that row's page and the harness's next quiesce waiting on it. A server
// with no store, as some tests build, never holds.
func (s *server) listenerBackoff() func(attempt int) time.Duration {
	return pglisten.RedialAtOnceWhile(func() bool {
		return s.deps.Store != nil && s.deps.Store.Pool != nil && s.deps.Store.Pool.DatabaseHeld()
	})
}

// forgetDatabaseReads drops every answer this process keeps from what it read of the database
// where the key that finds the answer is an id or a count the database keeps: the list answers
// (by their validators, which the question-map revisions and the rows' versions make), the
// comment lists (each built forward from its stamp), the parsed question blocks (by document and
// version), the routes' roster (by the stored answer's sent_at) and the documents' cold readings
// (by version and row, docs.Service.ForgetColdReads). The harness puts an earlier copy of the
// database back under the server between rows, and the copy holds those ids and counts again for
// other content, so a kept answer would be served for the copy's rows. What the process keeps by
// the content it read (display trees, footnote parses, spec files), from GitHub (snippets, check
// runs, responses, tokens), for a resident room (which the harness's quiesce closes first) or
// for the GitHub intakes' routing (the delivery settings, which no page reads) stays.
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
