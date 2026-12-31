//go:build testhooks

package apitest

import (
	"context"
	"net/http"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func WithDeadline(t *testing.T, handler http.Handler) http.Handler {
	bound := testwait.Context(t)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		stop := context.AfterFunc(bound, cancel)
		defer stop()
		handler.ServeHTTP(w, r.WithContext(ctx))
	})
}

type GatedMarkQuote struct {
	docs.API
	Entered chan struct{}
	Release chan struct{}
	once    sync.Once
}

func (g *GatedMarkQuote) MarkQuote(
	ctx context.Context,
	artifactID string,
	mark docs.MarkSpec,
	quote string,
	occurrence *int,
) (docs.Anchored, error) {
	g.once.Do(func() {
		close(g.Entered)
		<-g.Release
	})
	return g.API.MarkQuote(ctx, artifactID, mark, quote, occurrence)
}
