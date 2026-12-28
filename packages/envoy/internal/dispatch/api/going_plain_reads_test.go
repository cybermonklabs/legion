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

<<<<<<< 030a732c870940460bf332a19f036df67f7bf48a
func goingItemText(ctx context.Context, pool *store.Pool, hits []going.Hit, runes int) (map[string]going.Body, error) {
	texts, _, err := goingItemTextProtected(ctx, pool, hits, runes, nil, nil, true)
	return texts, err
=======
func goingItemText(ctx context.Context, pool *store.Pool, viewer model.Viewer, hits []going.Hit, runes int) (map[string]going.Body, []string, error) {
	texts, counted, _, err := goingItemTextProtected(withHeldViewer(ctx, viewer), pool, viewer, hits, runes)
	return texts, counted, err
>>>>>>> 8755107a1ac37a2b25ead0a2c8a5f29127a73597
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
