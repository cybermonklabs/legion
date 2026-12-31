package api

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiinbox "github.com/sjawhar/envoy/internal/dispatch/api/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type inboxMuteStatus struct {
	Muted bool `json:"muted"`
}

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/me/inbox/dismissed/{kind}/{id}", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightFilteredForAPI,
		Read:  core.ReadNoHistory,
		Description: "Read whether one of the caller's Inbox thread marks is muted. kind is reply or agent. " +
			"A Reply mark must belong to the caller and be in a project they can read. An Agent mark must " +
			"belong to the caller's own direct message to an agent. A missing or inaccessible mark answers 404.",
		Handler:  (&server{Server: s}).getInboxMuteStatus,
		Resource: "dismissed", Kind: core.KindItemForAPI, Key: "{kind}/{id}",
		Shape: core.RouteShape{Status: http.StatusOK, Response: inboxMuteStatus{}},
		IDs:   &core.IdRoute{Reason: "the caller's visible Reply mark or own direct Agent mark"},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, apiinbox.ThreadMissingRefusal,
			{Condition: apicode.MarkKindUnknown, Code: apicode.InvalidKind},
		},
	}
})

var inboxReplyMuteStatus = `select t.muted from (` + apiinbox.InboxDismissNamedThreads + `) visible
	join user_threads t on t.login = $1 and t.thread_id = visible.thread_id::uuid`

var inboxAgentMuteStatus = `select d.muted from user_agent_thread_dismissed d
	join messages m on m.id = d.message_id
	where d.login = $1 and d.message_id = $2 and ` + inboxsql.MyAgentRootFilter("m")

func (s *server) getInboxMuteStatus(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	id, ok := access.CanonicalID(r.PathValue("id"))
	if !ok {
		core.WriteError(w, r, apicode.ThreadNotFound, "no Inbox thread mark has that id")
		return
	}
	login := model.CanonicalLogin(actor.ID)
	var row pgx.Row
	switch r.PathValue("kind") {
	case apiinbox.MyReplyKindReply:
		credential, err := s.RequestCredentialArgument(r)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		row = s.Deps.Store.Pool.QueryRow(r.Context(), inboxReplyMuteStatus, login, []string{id}, credential)
	case apiinbox.MyReplyKindAgent:
		row = s.Deps.Store.Pool.QueryRow(r.Context(), inboxAgentMuteStatus, login, id, nil)
	default:
		core.WriteError(w, r, apicode.InvalidKind, "kind is reply or agent")
		return
	}
	var status inboxMuteStatus
	if err := row.Scan(&status.Muted); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			core.WriteError(w, r, apicode.ThreadNotFound, "no Inbox thread mark has that id")
			return
		}
		s.WriteHandlerError(w, r, fmt.Errorf("read Inbox mute status: %w", err))
		return
	}
	core.WriteJSON(w, http.StatusOK, status)
}
