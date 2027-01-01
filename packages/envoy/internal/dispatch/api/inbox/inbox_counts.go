package inbox

import (
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type sessionAskCount struct {
	SessionID      string   `json:"session_id"`
	WaitingOnYou   int      `json:"waiting_on_you"`
	WaitingOnAgent int      `json:"waiting_on_agent"`
	IssueKeys      []string `json:"issue_keys"`
}

func sessionAskCounts(rows []core.InboxCountRow, viewer string, now time.Time) []sessionAskCount {
	counts := []sessionAskCount{}
	entries := map[string]int{}
	for _, ask := range rows {
		if ask.Author.Kind != "session" {
			continue
		}
		index, listed := entries[ask.Author.ID]
		if !listed {
			index = len(counts)
			entries[ask.Author.ID] = index
			counts = append(counts, sessionAskCount{SessionID: ask.Author.ID, IssueKeys: []string{}})
		}
		entry := &counts[index]
		if ask.WaitsOn(viewer, now) {
			entry.WaitingOnYou++
		}
		if ask.WaitingOn == "agent" {
			entry.WaitingOnAgent++
		}
		if ask.IssueKey != nil {
			entry.IssueKeys = append(entry.IssueKeys, *ask.IssueKey)
		}
	}
	for index := range counts {
		slices.Sort(counts[index].IssueKeys)
		counts[index].IssueKeys = slices.Compact(counts[index].IssueKeys)
	}
	slices.SortFunc(counts, func(left, right sessionAskCount) int { return strings.Compare(left.SessionID, right.SessionID) })
	return counts
}

var (
	inboxCountRowsOfSessions = core.InboxCountRowsStatement + `
		  and a.author->>'kind' = 'session'`
)

type sessionAskCountsRead struct {
	Sessions []sessionAskCount `json:"sessions"`
}

func (s *Server) getAsksWaitingCount(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	s.AnswerAsksWaitingCount(w, r, caller, "")
}

func (s *Server) getProjectAsksWaitingCount(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	key := r.PathValue("key")
	if _, err := s.LoadProject(r.Context(), s.Deps.Store.Pool, key); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.AnswerAsksWaitingCount(w, r, caller, key)
}

func (s *Server) getSessionAskCounts(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	login := model.CanonicalLogin(caller.ID)
	asks, err := s.ReadInboxCountRows(r, inboxCountRowsOfSessions, "", login)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, sessionAskCountsRead{Sessions: sessionAskCounts(asks, login, s.Clock().Now())})
}
