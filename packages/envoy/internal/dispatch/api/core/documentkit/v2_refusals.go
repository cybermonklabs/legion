package documentkit

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

func UploadPreconditionRefusalAnswers() []routing.StatusBody {
	return []routing.StatusBody{{Status: http.StatusConflict, Body: core.EditPreconditionError{}}}
}
