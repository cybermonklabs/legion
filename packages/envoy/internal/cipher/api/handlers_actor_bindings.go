package api

import (
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/cipher/machine"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
)

// actorBindingBody names the session and generation the caller's own registrar owns, and at
// registration the grant it gives the key.
type actorBindingBody struct {
	// Session is the pilot's fixed session.
	Session string `json:"session"`
	// ActorUID is the actor's unique identifier.
	ActorUID string `json:"actor_uid"`
	// Generation is the positive binding generation to register or end.
	Generation int64 `json:"binding_generation"`
	// Thumbprint is the first key's thumbprint. The end request does not use it.
	Thumbprint string `json:"thumbprint"`
	// Person is the person the registrar grants the key. The end request does not use it.
	Person string `json:"person"`
	// ProjectScope is what Projects means, a project scope word: the pilot's registrar grants
	// named. The end request does not use it.
	ProjectScope string `json:"project_scope"`
	// Projects are the projects the registrar grants the key, none beyond the registrar's own.
	// The end request does not use them.
	Projects []string `json:"projects"`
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
	Thumbprint string `json:"thumbprint"`
	// Person is the person every token of this binding acts for.
	Person string `json:"person"`
	// ProjectScope is what Projects means, a project scope word.
	ProjectScope string `json:"project_scope"`
	// Projects are the projects every token of this binding names.
	Projects []string `json:"projects"`
}

func (b actorBindingBody) binding() oauthstore.ActorBinding {
	return oauthstore.ActorBinding{Session: b.Session, ActorUID: b.ActorUID, Generation: b.Generation, Thumbprint: b.Thumbprint,
		Person: b.Person, ProjectScope: b.ProjectScope, Projects: b.Projects}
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
		Registrar: binding.Registrar, Owner: binding.Owner, Thumbprint: binding.Thumbprint,
		Person: binding.Person, ProjectScope: binding.ProjectScope, Projects: binding.Projects,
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
	case errors.Is(err, oauth.ErrActorGrantBeyondAuthority):
		writeError(w, http.StatusForbidden, "ACTOR_GRANT_BEYOND_AUTHORITY", err.Error())
	case errors.Is(err, oauth.ErrActorBindingInvalid):
		writeError(w, http.StatusBadRequest, "ACTOR_BINDING_INVALID", err.Error())
	case errors.Is(err, oauthstore.ErrActorBindingUnavailable):
		writeError(w, http.StatusConflict, "ACTOR_BINDING_UNAVAILABLE", err.Error())
	case errors.Is(err, oauthstore.ErrSessionHeld):
		// A registration never re-points a holder another registration recorded, so a retry
		// through a replica configured for another account is refused while that binding is
		// live. That is a conflict the caller reads, not a fault of the broker's.
		writeError(w, http.StatusConflict, "ACTOR_SESSION_HELD", err.Error())
	default:
		writeInternal(w, "write the actor binding", err)
	}
}
