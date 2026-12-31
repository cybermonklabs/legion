package api

import (
	"encoding/json"
	"net/http"

	"strings"

	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiinbox "github.com/sjawhar/envoy/internal/dispatch/api/inbox"
)

type inboxMuteRequest struct {
	Threads     []string                   `json:"threads" required:"true"`
	SeenReplies map[string]json.RawMessage `json:"seen_replies" required:"true"`
}

func (s *server) refuseNewInboxMute() *apicode.Refused {
	if s.Deps.InboxMuteEnabled {
		return nil
	}
	return core.Errorf(apicode.InboxMuteHeld, "new Inbox mutes are disabled on this server")
}

func (s *server) muteInbox(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	if refusal := s.refuseNewInboxMute(); refusal != nil {
		s.WriteHandlerError(w, r, refusal)
		return
	}
	input := core.V2Body[inboxMuteRequest](r)
	decoded, _ := core.DecodedV2(r)
	for name := range decoded.Members {
		switch strings.ToLower(name) {
		case "restore", "dismiss_through", "filter", "set", "items", "kind", "priority", "project", "urgency", "issue", "artifact", "type":
			core.WriteError(w, r, apicode.InvalidQuery, "mute takes named threads with seen_replies and has no restore or filters")
			return
		}
	}
	rows, err := apiinbox.ParseInboxDismissRows(input.Threads)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !rows.Named() {
		core.WriteError(w, r, apicode.InvalidQuery, "threads must name at least one Reply or Agent thread")
		return
	}
	if err := apiinbox.ReadInboxDismissSeen(&rows, input.SeenReplies, "a mute"); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	r, err = (&apiaccess.Server{Server: s.Server}).MarkHiddenTargets(r, nil, rows.Threads)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	(&apiinbox.Server{Server: s.Server}).DismissInboxUnder(w, r, actor, inboxMutePlan(), rows, apiinbox.NamedRowsScope)
}
