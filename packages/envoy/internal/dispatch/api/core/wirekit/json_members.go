package wirekit

import (
	"log/slog"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func LogUndeclaredMembers(r *http.Request, value any, body []byte) {
	ctx := r.Context()
	if !slog.Default().Enabled(ctx, slog.LevelDebug) {
		return
	}
	undeclared := routing.UndeclaredMembers(value, body)
	if len(undeclared) == 0 {
		return
	}
	slog.DebugContext(ctx, "dispatch: request body members the route does not declare were ignored", "route", r.Pattern, "members", undeclared)
}
