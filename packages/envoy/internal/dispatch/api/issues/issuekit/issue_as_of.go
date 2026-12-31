package issuekit

import (
	"errors"

	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
)

func RefuseAtCut(w http.ResponseWriter, r *http.Request, refusals ...error) bool {
	for _, refusal := range refusals {
		if refused := (*apicode.Refused)(nil); errors.As(refusal, &refused) {
			core.WriteError(w, r, refused.Code, refused.Message)
			return true
		}
	}
	return false
}

func RefuseThreadPageAtCut(w http.ResponseWriter, r *http.Request) bool {
	return RefuseAtCut(w, r, apiform.RefuseThreadPageAtCut(r))
}
