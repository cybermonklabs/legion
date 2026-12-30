package core

import (
	"container/list"
	"time"
)

func (s *Server) forgetDatabaseReads() {
	s.Deps.IdentityCache.ForgetAll()
	if s.ListAnswers != nil {
		s.ListAnswers.DeleteFunc(func(ListAnswerKey) bool { return true })
	}
	if lists := s.CommentLists; lists != nil {
		lists.mu.Lock()
		lists.Items = map[CommentListKey]*list.Element{}
		lists.Order = list.New()
		lists.held, lists.evicted = 0, 0
		lists.mu.Unlock()
	}
	if s.QuestionBlocksCache != nil {
		s.QuestionBlocksCache.Clear()
	}
	s.OwedVersionTexts.Clear()
	s.SessionRecords.Forget()
	if docs, ok := s.Deps.Docs.(interface{ ForgetColdReads() }); ok {
		docs.ForgetColdReads()
	}
	s.Rosters.mu.Lock()
	s.Rosters.built, s.Rosters.builtSent = RouteRoster{}, time.Time{}
	s.Rosters.mu.Unlock()
}
