package api

import (
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/agenttoken"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
)

type deliveryRegistrationBody = oauthwire.DeliveryRegistrationRequest
type deliveryRegistrationResponse = oauthwire.DeliveryRegistration

func (s *server) deliveryRegistration(w http.ResponseWriter, r *http.Request, who caller) {
	w.Header().Set("Cache-Control", "no-store")
	var body deliveryRegistrationBody
	if !readJSON(w, r, &body, "INVALID_REQUEST") {
		return
	}
	if body.Operation == "retired" {
		if !validDeliveryID(body.ID) || body.Session != "" || body.Token != "" || body.Edge != nil || body.Publisher != "" {
			writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "name only the registration ID to inspect retirement")
			return
		}
		registration, err := s.deps.OAuth.RetiredDeliveryRegistration(r.Context(), body.ID, deliveryServiceOwner(who))
		writeDeliveryRegistration(w, registration, err)
		return
	}
	if !validDeliverySession(body.Session) || (body.Operation == "prepare" && body.ID != "") ||
		(body.Operation != "prepare" && !validDeliveryID(body.ID)) {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "name an exact session and, except on prepare, a registration ID")
		return
	}
	owner := deliveryServiceOwner(who)
	if body.Operation == "serve" || body.Operation == "activate" {
		if !validDeliveryID(body.Publisher) {
			writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "name the exact serving publisher admission")
			return
		}
		pod, ok := s.publisherIdentity(w, r, who)
		if !ok {
			return
		}
		err := s.deps.OAuth.CheckDeliveryPublisher(r.Context(), body.Publisher, owner, pod)
		if errors.Is(err, oauthstore.ErrPublicDeliveryClosed) {
			refusePublisher(w)
			return
		}
		if err != nil {
			writeUnavailable(w, "DATABASE_UNAVAILABLE", "check the serving publisher admission", err)
			return
		}
	}
	if body.Operation == "serve" {
		if body.Token != "" || body.Edge != nil {
			writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "name the serving publisher without a recipient credential")
			return
		}
		registration, err := s.deps.OAuth.DeliveryRelayOwner(r.Context(), body.ID, body.Session, owner, body.Publisher)
		writeDeliveryRegistration(w, registration, err)
		return
	}
	if body.Operation != "prepare" && body.Operation != "check" && body.Operation != "activate" && body.Operation != "close" {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "delivery registration operation is prepare, check, activate or close")
		return
	}
	var credential oauthwire.DeliveryCredential
	if body.Edge != nil {
		if who.account.Name != "edge-listener" || body.Token != "" {
			writeError(w, http.StatusForbidden, "DELIVERY_REGISTRATION_REFUSED", "only the owning edge service may present an edge binding")
			return
		}
		credential = *body.Edge
		if credential.Session != body.Session || !bus.SubjectToken(credential.EdgeTokenID) || credential.EdgeTokenID == "registered" || credential.Person == "" || len(credential.Projects) == 0 {
			writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "the edge must present its verified session, token identity, owner and projects")
			return
		}
		credential.ProjectScope = oauthwire.ProjectScopePerson
		slices.Sort(credential.Projects)
		credential.Projects = slices.Compact(credential.Projects)
		credential.ExpiresAt = credential.ExpiresAt.UTC()
		if latest := time.Now().Add(agenttoken.AnswerLife); credential.ExpiresAt.After(latest) {
			credential.ExpiresAt = latest
		}
	} else {
		if (who.account.Name != "listener" && who.account.Name != "delivery-publisher") || body.Token == "" {
			writeError(w, http.StatusForbidden, "DELIVERY_REGISTRATION_REFUSED", "only the listener may present a broker session credential")
			return
		}
		answer, err := s.deps.OAuth.IntrospectAs(r.Context(), body.Token, who.proved)
		if err != nil {
			writeUnavailable(w, "DELIVERY_PROOF_UNAVAILABLE", "check the delivery credential", err)
			return
		}
		var eligible bool
		credential, eligible = ciphertoken.DeliveryCredentialOf(answer, time.Now())
		if !eligible || credential.Session != body.Session {
			writeError(w, http.StatusForbidden, "DELIVERY_REGISTRATION_REFUSED", "the credential does not prove this session binding")
			return
		}
	}
	if !credential.ExpiresAt.After(time.Now()) {
		writeError(w, http.StatusForbidden, "DELIVERY_REGISTRATION_REFUSED", "the verified credential has expired")
		return
	}
	var registration oauthwire.DeliveryRegistration
	var err error
	if body.Operation == "prepare" {
		registration, err = s.deps.OAuth.PrepareDeliveryRegistration(r.Context(), uuid.NewString(), owner, body.Token, credential)
	} else if body.Operation == "close" {
		registration, err = s.deps.OAuth.CloseDeliveryRegistration(r.Context(), body.ID, owner, body.Token, credential)
	} else if body.Operation == "activate" {
		registration, err = s.deps.OAuth.ActivateDeliveryRegistration(r.Context(), body.ID, owner, body.Token, body.Publisher, credential)
	} else {
		registration, err = s.deps.OAuth.CheckDeliveryRegistration(r.Context(), body.ID, owner, body.Token, credential, false)
	}
	writeDeliveryRegistration(w, registration, err)
}

func writeDeliveryRegistration(w http.ResponseWriter, registration oauthwire.DeliveryRegistration, err error) {
	if errors.Is(err, oauthstore.ErrDeliveryRegistration) {
		writeError(w, http.StatusForbidden, "DELIVERY_REGISTRATION_REFUSED", "no eligible registration matches this credential")
		return
	}
	if err != nil {
		writeUnavailable(w, "DATABASE_UNAVAILABLE", "read or write the delivery registration", err)
		return
	}
	registration.Subject = bus.RegistrationDeliverySubject(registration.ID)
	writeJSON(w, http.StatusOK, registration)
}

func validDeliveryID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id != uuid.Nil && id.String() == value
}
