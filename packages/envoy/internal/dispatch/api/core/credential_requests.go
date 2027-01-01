package core

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

func RefusalConversionFields(r *http.Request, err error, code string, status int) []any {
	return append([]any{"code", code, "status", status, "operation", RouteName(r.Context())}, apirefusal.LogFields(err)...)
}
