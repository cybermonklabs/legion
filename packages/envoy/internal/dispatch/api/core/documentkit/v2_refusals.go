package documentkit

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func UploadPreconditionRefusalAnswers() []core.RouteAnswer {
	return []core.RouteAnswer{{Status: http.StatusConflict, Body: core.EditPreconditionError{}}}
}
