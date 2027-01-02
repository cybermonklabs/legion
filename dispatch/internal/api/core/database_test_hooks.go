//go:build testhooks

package core

import (
	"container/list"
	"fmt"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/docs"
)

// coldReadsForgetter is the method the forget hook clears the document service's renderings
// with. docs.API does not name it, so a document service without it (a test's wrapper of
// docs.API alone) fails the hook (forgetDatabaseReads), and the assertion below makes a change
// of the method in docs.Service fail the build.
type coldReadsForgetter interface{ ForgetColdReads() }

var _ coldReadsForgetter = (*docs.Service)(nil)

func (s *Server) forgetDatabaseReads() error {
	documents, forgets := s.Deps.Docs.(coldReadsForgetter)
	if !forgets && s.Deps.Docs != nil {
		return fmt.Errorf("the document service %T has no ForgetColdReads, so its renderings cannot be forgotten", s.Deps.Docs)
	}
	s.Deps.IdentityCache.ForgetAll()
	s.forgetLists()
	if s.QuestionBlocksCache != nil {
		s.QuestionBlocksCache.Clear()
	}
	s.OwedVersionTexts.Clear()
	s.SessionRecords.Forget()
	if forgets {
		documents.ForgetColdReads()
	}
	// The restored route_roster row can be older than either kept roster, and keep() takes only a
	// later one, so both go, with the failed fetch ahead that names the old row's sent time.
	s.Rosters.mu.Lock()
	s.Rosters.built, s.Rosters.fetched, s.Rosters.failedAhead = RouteRoster{}, RouteRoster{}, time.Time{}
	s.Rosters.mu.Unlock()
	return nil
}

// forgetLists drops each comment list and each list answer that the server keeps.
func (s *Server) forgetLists() {
	s.Hooks.ForgetLists(func() {
		if s.ListAnswers != nil {
			s.ListAnswers.DeleteFunc(func(ListAnswerKey) bool { return true })
		}
		if lists := s.CommentLists; lists != nil {
			lists.mu.Lock()
			defer lists.mu.Unlock()
			lists.Items, lists.Order = map[CommentListKey]*list.Element{}, list.New()
			lists.held, lists.evicted = 0, 0
		}
	})
}
