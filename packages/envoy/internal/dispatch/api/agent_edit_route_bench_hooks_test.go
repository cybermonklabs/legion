//go:build !race

// The head's calls BenchmarkAgentEditRoute's load and render arms make: the cold edit's own load
// and its one render (docs.Service.ColdLoadForTest and ColdLoadRenderingForTest), which the base's
// document service does not have. job.sh lists this file in copySkipped, so the base tree compiles
// without it. Its !race tag is agent_edit_route_bench_test.go's, whose hooks it installs.

package api

import (
	"context"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

func init() {
	routeColdLoad = func(ctx context.Context, documents *docs.Service, artifactID string) (*crdt.Doc, error) {
		return documents.ColdLoadForTest(ctx, artifactID)
	}
	routeColdLoadRendering = func(ctx context.Context, documents *docs.Service, artifactID string, fork *crdt.Doc) (string, error) {
		return documents.ColdLoadRenderingForTest(ctx, artifactID, fork)
	}
}
