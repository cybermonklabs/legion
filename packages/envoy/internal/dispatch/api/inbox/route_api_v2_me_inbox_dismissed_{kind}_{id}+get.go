package inbox

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type inboxMuteStatus struct {
	Muted bool `json:"muted"`
}

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/me/inbox/dismissed/{kind}/{id}", Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2,
		Sight: routing.SightFiltered,
		Read:  core.ReadNoHistory,
		Description: "Read whether one of the caller's Reply thread marks is muted. kind is reply: an Agent thread " +
			"has no mute. The mark must belong to the caller and be in a project they can read. A missing or " +
			"inaccessible mark answers 404 THREAD_NOT_FOUND.",
		Handler:  (&Server{Server: s}).getInboxMuteStatus,
		Resource: "dismissed", Kind: routing.KindItem, Key: "{kind}/{id}",
		Shape: core.RouteShape{Status: http.StatusOK, Response: inboxMuteStatus{}},
		IDs:   &routing.IDRoute{Reason: "the caller's visible Reply mark"},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, threadMissingRefusal,
			{Condition: apicode.MarkKindUnknown, Code: apicode.InvalidKind},
		},
	}
})

var inboxReplyMuteStatus = `
	with reply_visibility as materialized (select ` + access.ResolveArgumentSQL("$3") + ` as arg)
	select t.muted
	from unnest(array[$2::uuid]) as named(thread_id)
	join user_threads t on t.login = $1 and t.thread_id = named.thread_id
	where ` + store.ProjectThreadPartSQL("t") + `
	  and ` + inboxsql.ThreadVisible("t.project_key", "(select arg from reply_visibility)")

func (s *Server) getInboxMuteStatus(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	if r.PathValue("kind") != myReplyKindReply {
		core.WriteError(w, r, apicode.InvalidKind, "kind is reply: an Agent thread has no mute")
		return
	}
	id, ok := access.CanonicalID(r.PathValue("id"))
	if !ok || access.HidesID(r.Context(), id) {
		core.WriteError(w, r, apicode.ThreadNotFound, "no Inbox thread mark has that id")
		return
	}
	credential, err := s.RequestCredentialArgument(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var status inboxMuteStatus
	err = s.Deps.Store.Pool.QueryRow(r.Context(), inboxReplyMuteStatus, model.CanonicalLogin(actor.ID), id, credential).Scan(&status.Muted)
	if errors.Is(err, pgx.ErrNoRows) {
		core.WriteError(w, r, apicode.ThreadNotFound, "no Inbox thread mark has that id")
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read Inbox mute status: %w", err))
		return
	}
	routing.WriteJSON(w, http.StatusOK, status)
}
