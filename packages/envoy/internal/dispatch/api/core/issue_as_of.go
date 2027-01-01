package core

import (
	"errors"

	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
)

func RefuseAtCut(w http.ResponseWriter, r *http.Request, refusals ...error) bool {
	for _, refusal := range refusals {
		if refused := (*apicode.Refused)(nil); errors.As(refusal, &refused) {
			WriteError(w, r, refused.Code, refused.Message)
			return true
		}
	}
	return false
}
