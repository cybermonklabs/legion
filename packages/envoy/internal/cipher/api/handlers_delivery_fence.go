package api

import (
	"errors"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

func (s *server) deliveryFence(w http.ResponseWriter,r *http.Request,who caller) {
	w.Header().Set("Cache-Control","no-store")
	// The route's own power excludes every listener. Bind the fencer to its
	// authenticated cluster and namespace, never to values in the request.
	pod := who.pod
	if !pod.Bound() || pod.Account != who.proved.Address ||
		!strings.HasPrefix(pod.Account,"system:serviceaccount:"+pod.Namespace+":") {
		writeError(w,http.StatusForbidden,"DELIVERY_FENCER_NOT_VERIFIED","require the listed in-cluster fencer service account")
		return
	}
	var body oauthwire.DeliveryFenceRequest
	if !readJSON(w,r,&body,"INVALID_REQUEST") { return }
	if !validDeliveryID(body.Publisher) {
		writeError(w,http.StatusBadRequest,"INVALID_REQUEST","name an exact publisher admission")
		return
	}
	result,err := s.deps.OAuth.FenceDeliveryPod(r.Context(),body.Publisher,pod.IssuerURL,pod.Namespace,who.proved.Address,body.Receipt)
	if errors.Is(err,oauthstore.ErrDeliveryFenceRefused) {
		writeError(w,http.StatusConflict,"DELIVERY_STOP_UNKNOWN","no valid stop receipt for this fencer and publisher admission")
		return
	}
	if err != nil {
		writeUnavailable(w,"DATABASE_UNAVAILABLE","record the exact Pod retirement",err)
		return
	}
	writeJSON(w,http.StatusOK,result)
}
