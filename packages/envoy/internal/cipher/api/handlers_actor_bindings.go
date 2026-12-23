package api

import (
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/cipher/machine"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
)

const actorBindingsPath = "/v1/oauth/exchange/actor-bindings"

// actorBindingBody names the session and generation the caller's own registrar owns.
type actorBindingBody struct {
	// Session is the pilot's fixed session.
	Session string `json:"session"`
	// ActorUID is the actor's unique identifier.
	ActorUID string `json:"actor_uid"`
	// Generation is the positive binding generation to register or end.
	Generation int64 `json:"binding_generation"`
	// Thumbprint is the first key's thumbprint. The end request does not use it.
	Thumbprint string `json:"thumbprint"`
}

type actorBindingResponse = oauthstore.ActorBinding

func (b actorBindingBody) binding() oauthstore.ActorBinding {
	return oauthstore.ActorBinding{Session: b.Session, ActorUID: b.ActorUID, Generation: b.Generation, Thumbprint: b.Thumbprint}
}

func (s *server) registerActorBinding(w http.ResponseWriter, r *http.Request, registrar machine.ServiceAccount) {
	var body actorBindingBody
	if !readJSON(w, r, &body, "INVALID_REQUEST") {
		return
	}
	binding, err := s.deps.OAuth.RegisterActorBinding(r.Context(), registrar.Subject, body.binding())
	if err != nil {
		writeActorBindingError(w, err)
		return
	}
	var response actorBindingResponse = binding
	writeJSON(w, http.StatusOK, response)
}

func (s *server) endActorBinding(w http.ResponseWriter, r *http.Request, registrar machine.ServiceAccount) {
	var body actorBindingBody
	if !readJSON(w, r, &body, "INVALID_REQUEST") {
		return
	}
	if err := s.deps.OAuth.EndActorBinding(r.Context(), registrar.Subject, body.binding()); err != nil {
		writeActorBindingError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) renewActorBinding(w http.ResponseWriter, r *http.Request) {
	if !s.launcherLimiter.addressAllows(r) {
		oauth.WriteRefusal(w, rateLimitedRefusal(s.launcherLimiter.perAddress.Every()))
		return
	}
	s.deps.OAuth.RenewActorBinding(w, r, s.deps.PublicURL+r.URL.Path, r.PathValue("id"))
}

func writeActorBindingError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, oauth.ErrActorRegistrarNotAllowed):
		writeError(w, http.StatusForbidden, "ACTOR_REGISTRAR_NOT_ALLOWED", err.Error())
	case errors.Is(err, oauth.ErrActorBindingInvalid):
		writeError(w, http.StatusBadRequest, "ACTOR_BINDING_INVALID", err.Error())
	case errors.Is(err, oauthstore.ErrActorBindingUnavailable):
		writeError(w, http.StatusConflict, "ACTOR_BINDING_UNAVAILABLE", err.Error())
	default:
		writeInternal(w, "write the actor binding", err)
	}
}
