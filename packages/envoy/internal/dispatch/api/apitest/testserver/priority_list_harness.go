//go:build testhooks

package testserver

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func AsRequest(served *api.ServerForTest) context.Context { return AsRequestOf(served, "alice") }

func AsRequestOf(served *api.ServerForTest, login string) context.Context {
	return core.WithRequestViewerForTest(api.ServerRequestContextForTest(served, context.Background()), model.BrowserActor(login))
}
