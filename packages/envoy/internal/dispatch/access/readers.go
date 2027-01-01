package access

import (
	"context"
	"slices"
	"sync"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type readersKey struct{}

type keptReaders struct {
	mu   sync.Mutex
	kept []model.Viewer
}

// WithReaders returns a context that keeps the readers that KeepReader is given.
func WithReaders(ctx context.Context) context.Context {
	return context.WithValue(ctx, readersKey{}, &keptReaders{})
}

// KeepReader keeps the reader that a statement of the request gave back, once for each statement.
func KeepReader(ctx context.Context, reader model.Viewer) {
	readers, keeps := ctx.Value(readersKey{}).(*keptReaders)
	if !keeps {
		return
	}
	readers.mu.Lock()
	defer readers.mu.Unlock()
	readers.kept = append(readers.kept, reader)
}

// KeptReaders are the readers that KeepReader was given.
func KeptReaders(ctx context.Context) []model.Viewer {
	readers, keeps := ctx.Value(readersKey{}).(*keptReaders)
	if !keeps {
		return nil
	}
	readers.mu.Lock()
	defer readers.mu.Unlock()
	return slices.Clone(readers.kept)
}
