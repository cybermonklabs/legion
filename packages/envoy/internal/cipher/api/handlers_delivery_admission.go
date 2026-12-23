package api

import (
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/oidc"
)

type deliveryAdmissionBody = oauthwire.DeliveryAdmissionRequest

func (s *server) deliveryAdmission(w http.ResponseWriter, r *http.Request, who caller) {
	w.Header().Set("Cache-Control", "no-store")
	var body deliveryAdmissionBody
	if !readJSON(w, r, &body, "INVALID_REQUEST") {
		return
	}
	valid := false
	switch body.Operation {
	case "open":
		valid = body.Publisher == "" && body.Promise == ""
	case "begin":
		valid = validDeliveryID(body.Publisher) && validDeliveryID(body.Promise) &&
			body.Write != nil && body.Write.Valid() && validDeliveryID(body.Write.Registration)
	case "check":
		valid = validDeliveryID(body.Publisher) && body.Promise == ""
	case "settle":
		valid = validDeliveryID(body.Publisher) && validDeliveryID(body.Promise) &&
			(body.Disposition == oauthwire.DeliveryAccepted || body.Disposition == oauthwire.DeliveryUnsent)
	case "close":
		valid = body.Project != "" && body.Revision > 0
	}
	if !valid {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "name an exact publisher and promise, or a preparing project and revision")
		return
	}
	var pod identity.PodIdentity
	var container string
	if body.Operation == "close" {
		// Do not give the publisher-only role the existing fleet cutoff authority.
		if who.account.Name == "delivery-publisher" {
			writeError(w, http.StatusForbidden, "DELIVERY_PUBLISHER_REFUSED", "this account cannot close the fleet cutoff")
			return
		}
	} else {
		var ok bool
		pod, ok = s.publisherIdentity(w, r, who)
		if !ok {
			return
		}
	}
	if body.Operation == "open" {
		var err error
		container, err = s.deps.PublisherPod(r.Context(), pod)
		if err != nil {
			writeUnavailable(w, "PUBLISHER_POD_UNAVAILABLE", "observe the publisher workload", err)
			return
		}
		if container == "" {
			refusePublisher(w)
			return
		}
		body.Publisher = uuid.NewString()
	}
	answer, err := s.deps.OAuth.DeliveryAdmission(r.Context(), deliveryServiceOwner(who), pod, container, body)
	if errors.Is(err, oauthstore.ErrPublicDeliveryClosed) {
		writeError(w, http.StatusConflict, "DELIVERY_ADMISSION_CLOSED", "the public delivery promise is closed or is not held by this publisher")
		return
	}
	if err != nil {
		writeUnavailable(w, "DATABASE_UNAVAILABLE", "record the public delivery admission", err)
		return
	}
	writeJSON(w, http.StatusOK, answer)
}

// Both audience-specific checks use the existing verifiers. Neither caller input nor the general
// account role supplies missing Pod evidence, and neither audience can stand in for the other.
func (s *server) publisherIdentity(w http.ResponseWriter, r *http.Request, who caller) (identity.PodIdentity, bool) {
	var none identity.PodIdentity
	if s.deps.PublisherHTTP == nil || s.deps.PublisherNATS == nil || s.deps.PublisherPod == nil {
		refusePublisher(w)
		return none, false
	}
	keysDeadline, release := identityKeysContext(r.Context())
	defer release()
	ctx := oidc.WithKeysDeadline(r.Context(), keysDeadline)
	httpCaller, err := s.deps.PublisherHTTP.VerifyCaller(ctx, bearer(r))
	if !s.liveIdentityToken(w, err, httpCaller.IssuedAt, httpCaller.Expiry) {
		return none, false
	}
	natsCaller, err := s.deps.PublisherNATS.VerifyCaller(ctx, r.Header.Get(oauthwire.DeliveryPublisherNATSTokenHeader))
	if !s.liveIdentityToken(w, err, natsCaller.IssuedAt, natsCaller.Expiry) {
		return none, false
	}
	now := time.Now()
	if httpCaller.Account != who.proved || natsCaller.Account != who.proved ||
		!httpCaller.Expiry.After(now) || !natsCaller.Expiry.After(now) ||
		!httpCaller.Pod.Bound() || httpCaller.Pod != natsCaller.Pod {
		refusePublisher(w)
		return none, false
	}
	return httpCaller.Pod, true
}

func refusePublisher(w http.ResponseWriter) {
	writeError(w, http.StatusForbidden, "DELIVERY_PUBLISHER_REFUSED", "the credentials do not prove the same approved publisher Pod")
}

func deliveryServiceOwner(who caller) string {
	return who.account.Name + "/" + string(who.proved.Kind) + "/" + who.proved.Address
}
