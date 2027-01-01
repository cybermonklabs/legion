package documentkit

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func UploadPreconditionRefusalAnswers() []core.RouteAnswer {
	return []core.RouteAnswer{{Status: http.StatusConflict, Body: core.EditPreconditionError{}}}
}
