package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

type deliveryCurrentBody struct {
	// Exact session name.
	Session string `json:"session"`
	// Canonical UUID of the expected session binding generation.
	SessionBindingID string `json:"session_binding_id"`
}

type deliveryCurrentResponse = oauthwire.DeliveryCurrent

// deliveryCurrent returns the live binding and its eligible registrations in one read.
func (s *server) deliveryCurrent(w http.ResponseWriter, r *http.Request, who caller) {
	w.Header().Set("Cache-Control", "no-store")
	var body deliveryCurrentBody
	if !readJSON(w, r, &body, "INVALID_REQUEST") {
		return
	}
	if !validDeliverySession(body.Session) ||
		(!validDeliveryID(body.SessionBindingID) && !(body.SessionBindingID == "" && (who.account.Name == "listener" || who.account.Name == "edge-listener"))) {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "name an exact session and a canonical session_binding_id UUID")
		return
	}
	var edgeOwner string
	if who.account.Name == "edge-listener" {
		edgeOwner = deliveryServiceOwner(who)
	}
	answer, err := s.deps.OAuth.ReadDeliveryCurrent(r.Context(), body.Session, body.SessionBindingID, edgeOwner)
	if err != nil {
		writeUnavailable(w, "DATABASE_UNAVAILABLE", "read current delivery binding", err)
		return
	}
	if answer.Kind == "" {
		writeError(w, http.StatusNotFound, "DELIVERY_PROOF_NOT_CURRENT", "the requested session binding generation is not proved current")
		return
	}
	for i := range answer.Registrations {
		answer.Registrations[i].Subject = bus.RegistrationDeliverySubject(answer.Registrations[i].ID)
	}
	writeJSON(w, http.StatusOK, answer)
}

func validDeliverySession(session string) bool {
	return bus.SubjectToken(session) && (exchange.ValidSession(session) || exchange.ValidPersonPodSession(session))
}
