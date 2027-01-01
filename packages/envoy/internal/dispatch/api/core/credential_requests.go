package core

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
)

func RefusalConversionFields(r *http.Request, err error, code string, status int) []any {
	return append([]any{"code", code, "status", status, "operation", RouteName(r.Context())}, apirefusal.LogFields(err)...)
}
