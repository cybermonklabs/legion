package core

import (
	"errors"

	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/apiform"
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

func RefuseThreadPageAtCut(w http.ResponseWriter, r *http.Request) bool {
	return RefuseAtCut(w, r, apiform.RefuseThreadPageAtCut(r))
}
