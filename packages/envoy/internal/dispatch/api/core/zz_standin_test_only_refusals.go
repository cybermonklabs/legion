package core

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func refusalContext(r *http.Request) context.Context {
	// Only the server's own work has a refusal and no request.
	if r == nil {
		return WithHeldViewer(context.Background(), *model.ServerViewer)
	}
	return r.Context()
}
