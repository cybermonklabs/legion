package api

import (
	"math"
	"net/http"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

type deliveryAddressBody = oauthwire.DeliveryAddressRequest
type deliveryAddressResponse = oauthwire.DeliveryAddress

func (s *server) deliveryAddress(w http.ResponseWriter, r *http.Request, _ string) {
	w.Header().Set("Cache-Control", "no-store")
	var body deliveryAddressBody
	if !readJSON(w, r, &body, "INVALID_REQUEST") {
		return
	}
	if !validDeliverySession(body.Session) || !validDeliveryID(body.BindingID) || !validDeliveryID(body.ID) ||
		body.StreamID == "" || body.Sequence == 0 || body.Sequence > math.MaxInt64 {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "name the original proposal and exact stored stream record")
		return
	}
	answer, err := s.deps.OAuth.DeliveryAddress(r.Context(), body)
	if err != nil {
		writeUnavailable(w, "DATABASE_UNAVAILABLE", "read the original committed delivery address", err)
		return
	}
	writeJSON(w, http.StatusOK, answer)
}
