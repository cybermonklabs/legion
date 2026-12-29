//go:build testhooks

package testserver

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/testwait"
)

func CrossProjectInput(project string) core.RelatedInputForTest {
	return *core.NewRelatedInputForTest(core.RelatedInputFieldsForTest{Project: project, Text: apitest.CrossProjectQuestion, Title: apitest.CrossProjectQuestion, Question: true, Viewer: api.FixedRelatedViewerForTest(apitest.EveryProjectViewer)})
}

func CrossProjectCheckOnTheSide(ctx context.Context, srv *api.ServerForTest, project string) <-chan *displaymodel.Suggestions {
	answered := make(chan *displaymodel.Suggestions, 1)
	go func() {
		answered <- api.ServerRelatedCheckForTest(srv, core.WithHeldViewerForTest(ctx, apitest.EveryProjectViewer), CrossProjectInput(project))
	}()
	return answered
}

func CrossProjectCheckHeld(t *testing.T, deps core.Deps, project string) *displaymodel.Suggestions {
	t.Helper()
	return testwait.Receive(t, "the related-item check of "+project+" to answer",
		CrossProjectCheckOnTheSide(context.Background(), DirectServer(deps), project))
}
