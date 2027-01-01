package documentkit

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func UploadPreconditionRefusalAnswers() []routing.StatusBody {
	return []routing.StatusBody{{Status: http.StatusConflict, Body: core.EditPreconditionError{}}}
}
