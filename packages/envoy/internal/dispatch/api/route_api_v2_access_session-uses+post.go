package api

import (
	"errors"
	"io"
	"net/http"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const sessionUsesBodyLimit = 16 << 20

var errSessionUsesTooLarge = errorf(apicode.RequestTooLarge, "session-use page exceeds %d bytes", sessionUsesBodyLimit)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		OwnerRules: []store.OwnerRule{store.OwnerRecordsSessionUse, store.OwnerReadsAccess},
		Method:     http.MethodPost, Pattern: "/access/session-uses", Versions: onlyV2,
		Caller: callerRule{Kind: callerAccessAccount}, Sight: sightOpenOnly,
		Description: "Record the secrets broker's immutable numbered session uses and acknowledge only committed evidence. Pages retain original numbers and nullable credential facts. An unavailable hub does not withhold confirmation of committed records.",
		Handler:     s.postSessionUses,
		Body:        requestBody{Kind: bodyBytes, Opaque: "A complete numbered session-use page, including every nullable field and exact own-record identity."},
		BodyLimit:   routeBodyLimit{Bytes: sessionUsesBodyLimit, TooLarge: errSessionUsesTooLarge},
		Shape:       routeShape{Status: http.StatusOK, Response: oauthwire.UseConfirmation{}},
		Scope:       scopeDeployment, ProjectOf: projectPathNone,
		Resource: "session-uses", Kind: kindCollection,
		Refusals:     []apicode.Refusal{undeclaredKeyRefusal, accessAccountRefusal},
		NoRequestKey: true, NoSession: true, NoWriteRecipients: true, NoCommand: "program-only:session-uses",
	}
})

func (s *server) postSessionUses(w http.ResponseWriter, r *http.Request) {
	if refusal := jsonContentTypeRefusal(r); refusal != nil {
		s.writeHandlerError(w, r, refusal)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, sessionUsesBodyLimit))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			s.writeHandlerError(w, r, errSessionUsesTooLarge)
		} else {
			writeError(w, r, apicode.InvalidJSON, "read one complete session-use page")
		}
		return
	}
	batch, err := oauthwire.DecodeNumberedUses(raw)
	if err != nil {
		writeError(w, r, apicode.InvalidJSON, err.Error())
		return
	}
	if s.deps.SessionUses == nil {
		writeError(w, r, apicode.DatabaseUnavailable, "the session-use service is unavailable; retry the request")
		return
	}
	answer, err := s.deps.SessionUses.Ingest(r.Context(), batch)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}
