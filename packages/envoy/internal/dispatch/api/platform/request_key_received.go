package platform

import (
	"fmt"

	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

type requestKeyReceived struct {
	Received int64 `json:"received"`
	Length   int64 `json:"length"`
}

var (
	requestKeyMalformedRefusal    = apicode.Refusal{Condition: apicode.RequestKeyMalformed, Code: apicode.KeyInvalid}
	requestKeyNotReceivingRefusal = apicode.Refusal{Condition: apicode.RequestKeyNotReceiving, Code: apicode.KeyNotReceiving}
)

func (s *Server) getRequestKeyReceived(w http.ResponseWriter, r *http.Request) {
	actor, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	key := r.PathValue("key")
	if !core.RequestKeyPattern.MatchString(key) {
		core.WriteError(w, r, apicode.KeyInvalid, fmt.Sprintf("the key must be 1 to %d letters, digits, '.', '_', ':' or '-'",
			contracts.IdempotencyKeyMax))
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	read, length, ok := s.Receiving.Received(core.ReceivingKey{Login: core.RequestKeyLogin(actor, human), Key: key})
	if !ok {
		core.WriteError(w, r, apicode.KeyNotReceiving, "this Dispatch process is reading no body of yours under that key")
		return
	}
	routing.WriteJSON(w, http.StatusOK, requestKeyReceived{Received: read, Length: length})
}
