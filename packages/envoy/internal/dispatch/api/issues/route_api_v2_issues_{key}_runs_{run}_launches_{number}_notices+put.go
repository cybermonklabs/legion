package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return taskLaunchNoticeRow(s, http.MethodPut, "Read the stored approval notice receipt by exact key and text, with X-Dispatch-Task-Session, X-Dispatch-Task-Team and X-Dispatch-Task-Binding. The receipt remains readable after retirement by the original executing daemon. A missing receipt returns 404. This lookup creates neither a notice nor a delivery attempt.")
})
