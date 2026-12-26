package api

import (
	"container/list"
	"net/http"
	"time"
)

func (s *server) forgetDatabase(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	s.runTestHookEverywhere(w, r, testHookCall{Hook: hookForgetDatabase})
}

func (s *server) forgetDatabaseReads() {
	s.deps.IdentityCache.ForgetAll()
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
	s.owedVersionTexts.Clear()
	s.sessionRecords.clear()
	if docs, ok := s.deps.Docs.(interface{ ForgetColdReads() }); ok {
		docs.ForgetColdReads()
	}
	s.rosters.mu.Lock()
	s.rosters.built, s.rosters.builtSent = routeRoster{}, time.Time{}
	s.rosters.mu.Unlock()
}
