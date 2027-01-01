package access

import (
	"net/http"
	"time"

	"github.com/sjawhar/envoy/ciphercontrol"
	"github.com/sjawhar/envoy/cipherwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/continuation"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type credentialRequestsV2Query struct {
	Limit int    `query:"limit"`
	After string `query:"after"`
}

type credentialRequestsV2 struct {
	core.LogPage[cipherwire.PendingEntry] `dispatch:"private"`
	NextAfter                             string `json:"next_after,omitempty" description:"Present where the list goes on: what after takes for the next page, which the Link header names whole."`
}

type credentialRequestsWaitingCountV2 struct {
	Count             int        `json:"count"`
	OldestRequestedAt *time.Time `json:"oldest_requested_at,omitempty" description:"When the oldest of them was requested. Left out where there is none, and by a secrets broker from before this field."`
}

func (s *Server) listCredentialRequestsV2(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.BrokerCaller(w, r)
	if !ok {
		return
	}
	query := core.V2Query[credentialRequestsV2Query](r)
	answer, err := client.Pending(r.Context(), model.CanonicalLogin(actor.ID), ciphercontrol.Page{Limit: query.Limit, After: query.After})
	if err != nil {
		s.RelayBrokerRefusalV2(w, r, err, brokerPendingCall)
		return
	}
	list, err := answer.Read()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if list.NextAfter != "" {
		decoded, _ := core.DecodedV2(r)
		w.Header().Add("Link", continuation.CursorLink(r.URL.EscapedPath(), decoded.Values, "after", list.NextAfter))
	}
	core.WriteJSON(w, http.StatusOK, credentialRequestsV2{
		LogPage:   core.LogPage[cipherwire.PendingEntry]{Items: append([]cipherwire.PendingEntry{}, list.Pending...), Limit: query.Limit},
		NextAfter: list.NextAfter,
	})
}

func (s *Server) countCredentialRequestsV2(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.BrokerCaller(w, r)
	if !ok {
		return
	}
	answer, err := client.PendingCount(r.Context(), model.CanonicalLogin(actor.ID))
	if err != nil {
		s.RelayBrokerRefusalV2(w, r, err, brokerPendingCountCall)
		return
	}
	count, err := answer.Read()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, credentialRequestsWaitingCountV2{Count: count.Pending, OldestRequestedAt: count.OldestRequestedAt})
}
