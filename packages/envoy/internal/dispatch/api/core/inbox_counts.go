package core

import (
	"net/http"

	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type InboxCountRow struct {
	Author          inboxCountsAuthor `json:"author"`
	IssueKey        *string           `json:"issue_key"`
	WaitingOn       string            `json:"waiting_on"`
	WaitingOnPerson string            `json:"waiting_on_person"`
	SnoozedUntil    *time.Time        `json:"snoozed_until"`
}

type inboxCountsAuthor struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

func (ask InboxCountRow) WaitsOn(viewer string, now time.Time) bool {
	return ask.WaitingOn == "human" && (ask.SnoozedUntil == nil || !ask.SnoozedUntil.After(now)) &&
		viewer != "" && ask.WaitingOnPerson == viewer
}

func asksWaitingOn(rows []InboxCountRow, viewer string, now time.Time) int {
	count := 0
	for _, ask := range rows {
		if ask.WaitsOn(viewer, now) {
			count++
		}
	}
	return count
}

var InboxCountRowsStatement = `
		with ask_visibility as materialized (select ` + access.ResolveArgumentSQL("$3") + ` as arg)
		select coalesce(a.author->>'kind', ''), coalesce(a.author->>'id', ''), a.issue_key,
		       a.turn, a.person, sn.snoozed_until
		from ` + askrows.Seen(InboxViewer, askrows.ID, askrows.AskedOf, askrows.Author, askrows.IssueKey, askrows.ProjectKey, askrows.Open, askrows.IssueOpen,
	askrows.Turn, askrows.Person) + ` a
		left join ` + askrows.SnoozedUnchecked + ` sn on sn.ask_id = a.id and sn.login = $2
		where a.open and a.issue_open and ($1 = '' or a.project_key = $1)`

var (
	inboxCountRowsOfCaller = InboxCountRowsStatement + `
		  and ` + askrows.WaitsOn("$2")
)

func (s *Server) ReadInboxCountRows(r *http.Request, statement, project, login string) ([]InboxCountRow, error) {
	credential, err := s.RequestCredentialArgument(r)
	if err != nil {
		return nil, err
	}
	rows, err := s.Deps.Store.Pool.Query(r.Context(), statement, project, login, credential)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var asks []InboxCountRow
	for rows.Next() {
		var ask InboxCountRow
		var person *string
		if err := rows.Scan(&ask.Author.Kind, &ask.Author.ID, &ask.IssueKey, &ask.WaitingOn, &person, &ask.SnoozedUntil); err != nil {
			return nil, err
		}
		if person != nil {
			ask.WaitingOnPerson = *person
		}
		asks = append(asks, ask)
	}
	return asks, rows.Err()
}

type AsksWaitingCount struct {
	Count int `json:"count"`
}

func (s *Server) AnswerAsksWaitingCount(w http.ResponseWriter, r *http.Request, caller model.Actor, project string) {
	login := model.CanonicalLogin(caller.ID)
	asks, err := s.ReadInboxCountRows(r, inboxCountRowsOfCaller, project, login)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, AsksWaitingCount{Count: asksWaitingOn(asks, login, s.Clock().Now())})
}
