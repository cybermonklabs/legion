package access

import (
	"fmt"
	"net/http"

	"strings"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var (
	broadcastMissingRefusal = apicode.Refusal{Condition: apicode.BroadcastMissing, Code: apicode.BroadcastNotFound}
	handoffMissingRefusal   = apicode.Refusal{Condition: apicode.HandoffMissing, Code: apicode.HandoffNotFound}
)

type agentMessagesV2Query struct {
	core.PageQuery `dispatch:"private"`
	Unread         bool `query:"unread"`
}

type agentMessageV2 struct {
	agentConversationMessage
	Replies []agentConversationMessage `json:"replies"`
	Unread  bool                       `json:"unread"`
}

type broadcastsV2Query struct {
	core.PageQuery `dispatch:"private"`
}

type createBroadcastV2Input struct {
	Body       string   `json:"body" required:"true"`
	Delivery   string   `json:"delivery" required:"true"`
	SessionIDs []string `json:"session_ids" required:"true"`
}

func (s *Server) listAgentMessagesV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	sessionID := strings.TrimSpace(r.PathValue("session_id"))
	if sessionID == "" {
		core.WriteError(w, r, apicode.MessageInput, "session id is required")
		return
	}
	query := core.V2Query[agentMessagesV2Query](r)
	reads, total, err := s.agentConversations(r.Context(), actor, sessionID, &query, core.WantsDisplayTrees(r))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	items := make([]agentMessageV2, len(reads))
	for index := range reads {
		read := &reads[index]
		items[index] = agentMessageV2{
			agentConversationMessage: read.Message,
			Replies:                  read.Replies,
			Unread:                   read.Unread,
		}
	}
	core.WriteJSON(w, http.StatusOK, core.NewPage(items, total, query.PageQuery))
}

func (s *Server) createAgentMessageV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	s.sendAgentMessage(w, r, actor, core.V2Body[core.CreateAgentMessageInput](r))
}

func (s *Server) listBroadcastsV2(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ActingPerson(w, r); !ok {
		return
	}
	query := core.V2Query[broadcastsV2Query](r).PageQuery
	var total int
	if err := s.Deps.Store.Pool.QueryRow(r.Context(), `select count(*) from broadcasts`).Scan(&total); err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("count the broadcasts: %w", err))
		return
	}
	summaries, err := s.broadcastSummaries(r.Context(), core.WantsDisplayTrees(r), query.Limit, query.Offset)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, core.NewPage(summaries, total, query))
}

func (s *Server) createBroadcastV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	input := core.V2Body[createBroadcastV2Input](r)
	s.sendBroadcast(w, r, actor, input.Body, input.Delivery, input.SessionIDs)
}

func (s *Server) getHandoffV2(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	missing := "handoff " + id + " not found"
	if _, err := uuid.Parse(id); err != nil {
		core.WriteError(w, r, apicode.HandoffNotFound, missing)
		return
	}
	s.WriteHandoff(w, r, missing, handoffByIDQuery, id)
}
