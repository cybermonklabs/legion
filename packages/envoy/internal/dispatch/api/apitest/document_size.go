//go:build testhooks

package apitest

import (
	"context"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions"
)

type RenderWatch struct {
	docs.API
	mu       sync.Mutex
	watching bool
	Renders  []string
}

func (w *RenderWatch) Watch(on bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.watching = on
}

func (w *RenderWatch) Record(read, artifactID string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.watching {
		w.Renders = append(w.Renders, read+" "+artifactID)
	}
}

func (w *RenderWatch) Text(ctx context.Context, artifactID string) (string, error) {
	w.Record("Text", artifactID)
	return w.API.Text(ctx, artifactID)
}

func (w *RenderWatch) TextWithToken(ctx context.Context, artifactID string) (string, string, error) {
	w.Record("TextWithToken", artifactID)
	return w.API.TextWithToken(ctx, artifactID)
}

func (w *RenderWatch) TextWithSchemaVersion(ctx context.Context, artifactID string) (versions.Stored, error) {
	w.Record("TextWithSchemaVersion", artifactID)
	return w.API.TextWithSchemaVersion(ctx, artifactID)
}

func (w *RenderWatch) Blocks(ctx context.Context, artifactID string) ([]model.ArtifactBlock, error) {
	w.Record("Blocks", artifactID)
	return w.API.Blocks(ctx, artifactID)
}

func (w *RenderWatch) TextWithBlocks(ctx context.Context, artifactID string) (string, []model.ArtifactBlock, error) {
	w.Record("TextWithBlocks", artifactID)
	return w.API.TextWithBlocks(ctx, artifactID)
}

func (w *RenderWatch) BlockPath(ctx context.Context, artifactID, blockID string) (model.BlockPath, error) {
	w.Record("BlockPath", artifactID)
	return w.API.BlockPath(ctx, artifactID, blockID)
}

func RequireSize(t *testing.T, read string, version model.Version, want int) {
	t.Helper()
	if version.Size == nil {
		t.Fatalf("%s: version %d carries no size, want %d", read, version.Number, want)
	}
	if *version.Size != want {
		t.Fatalf("%s: version %d size = %d, want %d", read, version.Number, *version.Size, want)
	}
}
