package api

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type inboxMuteStatus struct {
	Muted bool `json:"muted"`
}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/me/inbox/dismissed/{kind}/{id}", Auth: authAny, Versions: onlyV2,
		Sight: sightFiltered,
		Read:  readNoHistory,
		Description: "Read whether one of the caller's Inbox thread marks is muted. kind is reply or agent. " +
			"A Reply mark must belong to the caller and be in a project they can read. An Agent mark must " +
			"belong to the caller's own direct message to an agent. A missing or inaccessible mark answers 404.",
		Handler:  s.getInboxMuteStatus,
		Resource: "dismissed", Kind: kindItem, Key: "{kind}/{id}",
		Shape:       routeShape{Status: http.StatusOK, Response: inboxMuteStatus{}},
		OAuthScopes: routeScopeSet{model.ScopePerson},
		IDs:         &idRoute{Reason: "the caller's visible Reply mark or own direct Agent mark"},
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, threadMissingRefusal,
			{Condition: apicode.MarkKindUnknown, Code: apicode.InvalidKind},
		},
	}
})

var inboxReplyMuteStatus = `select t.muted from (` + inboxDismissNamedThreads + `) visible
	join user_threads t on t.login = $1 and t.thread_id = visible.thread_id::uuid`

var inboxAgentMuteStatus = `select d.muted from user_agent_thread_dismissed d
	join messages m on m.id = d.message_id
	where d.login = $1 and d.message_id = $2 and ` + inboxsql.MyAgentRootFilter("m")

func (s *server) getInboxMuteStatus(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	id, ok := postgresUUID(r.PathValue("id"))
	if !ok {
		writeError(w, r, apicode.ThreadNotFound, "no Inbox thread mark has that id")
		return
	}
	login := model.CanonicalLogin(actor.ID)
	var row pgx.Row
	switch r.PathValue("kind") {
	case myReplyKindReply:
		credential, err := s.requestCredentialArgument(r)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		row = s.deps.Store.Pool.QueryRow(r.Context(), inboxReplyMuteStatus, login, []string{id}, credential)
	case myReplyKindAgent:
		row = s.deps.Store.Pool.QueryRow(r.Context(), inboxAgentMuteStatus, login, id, nil)
	default:
		writeError(w, r, apicode.InvalidKind, "kind is reply or agent")
		return
	}
	var status inboxMuteStatus
	if err := row.Scan(&status.Muted); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, r, apicode.ThreadNotFound, "no Inbox thread mark has that id")
			return
		}
		s.writeHandlerError(w, r, fmt.Errorf("read Inbox mute status: %w", err))
		return
	}
	WriteJSON(w, http.StatusOK, status)
}
