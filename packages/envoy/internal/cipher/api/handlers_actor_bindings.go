package api

import (
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/cipher/machine"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
)

// actorBindingBody names the session and generation the caller's own registrar owns.
type actorBindingBody struct {
	// Session is the pilot's fixed session.
	Session string `json:"session"`
	// ActorUID is the actor's unique identifier.
	ActorUID string `json:"actor_uid"`
	// Generation is the positive binding generation to register or end.
	Generation int64 `json:"binding_generation"`
	// Thumbprint is the first key's thumbprint. The end request does not use it.
	Thumbprint         string `json:"thumbprint"`
	BindingKind        string `json:"binding_kind"`
	Role               string `json:"role"`
	LauncherGeneration int64  `json:"launcher_generation"`
}

type actorBindingResponse struct {
	// ID selects this binding at the key-proof renewal endpoint.
	ID string `json:"binding_id"`
	// Session is the pilot's fixed session.
	Session string `json:"session"`
	// ActorUID is the unique identifier of the actor the session runs in.
	ActorUID string `json:"actor_uid"`
	// Generation distinguishes this binding from others of the same session.
	Generation int64 `json:"binding_generation"`
	// Registrar is the authenticated service account that wrote the binding.
	Registrar string `json:"registrar"`
	// Owner is the registrar's configured owner name.
	Owner string `json:"owner"`
	// Thumbprint names the public key the session proves at bootstrap and renewal.
	Thumbprint  string `json:"thumbprint"`
	BindingKind string `json:"binding_kind,omitempty"`
}

func (b actorBindingBody) binding() oauthstore.ActorBinding {
	return oauthstore.ActorBinding{Session: b.Session, ActorUID: b.ActorUID, Generation: b.Generation, Thumbprint: b.Thumbprint,
		CredentialKind: b.BindingKind, Role: b.Role, LauncherGeneration: b.LauncherGeneration}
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
	writeJSON(w, http.StatusOK, actorBindingResponse{
		ID: binding.ID, Session: binding.Session, ActorUID: binding.ActorUID, Generation: binding.Generation,
		Registrar: binding.Registrar, Owner: binding.Owner, Thumbprint: binding.Thumbprint, BindingKind: binding.CredentialKind,
	})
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
