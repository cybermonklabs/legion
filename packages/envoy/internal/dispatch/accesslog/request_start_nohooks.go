//go:build !testhooks

package accesslog

import (
	"log/slog"
	"net/http"
)

func appendRequestStart(attrs []slog.Attr, _ *http.Request) []slog.Attr { return attrs }
