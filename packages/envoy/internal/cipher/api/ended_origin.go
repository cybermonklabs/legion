package api

import (
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
)

const endedOrigin = "the operator has ended the pod or the account that this right would come from: call from another pod, or with a token that was made since"

func writeEndedOrigin(w http.ResponseWriter, err error) bool {
	if !errors.Is(err, serviceends.ErrEnded) {
		return false
	}
	writeError(w, http.StatusForbidden, "service_ended", endedOrigin)
	return true
}
