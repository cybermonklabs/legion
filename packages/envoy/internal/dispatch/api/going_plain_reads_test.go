package api

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *server) goingSearch(origin searchorigin.Origin, project string, author, caller model.Actor) func(context.Context, string) ([]going.Hit, error) {
	return s.goingSearchForRequest(origin, project, author, caller, "")
}

func goingItemText(ctx context.Context, pool *store.Pool, viewer model.Viewer, hits []going.Hit, runes int) (map[string]going.Body, []string, error) {
	texts, counted, _, err := goingItemTextProtected(withHeldViewer(ctx, viewer), pool, viewer, hits, runes, nil, nil, true)
	return texts, counted, err
}

func goingNamedIssues(ctx context.Context, pool *store.Pool, keys []string, project string, viewer model.Viewer) ([]going.Hit, error) {
	hits, _, err := goingNamedProtected(ctx, pool, keys, project, viewer)
	return hits, err
}

func (s *server) readGoingStream(ctx context.Context, requestID string, after int) ([]goingEvent, goingRunState, error) {
	return s.readGoingStreamAt(ctx, requestID, after, nil)
}

func (s *server) readGoingStreamAt(ctx context.Context, requestID string, after int, cut *time.Time) ([]goingEvent, goingRunState, error) {
	return readGoingStreamIn(ctx, s.deps.Store.Pool, requestID, after, cut)
}
