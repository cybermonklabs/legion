package activitytimeline

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
)

type storeReader struct {
	store    activity.Store
	views    Views
	scope    activity.Scope
	original []string
	window   activity.Window
	recheck  func(context.Context) (activity.Scope, error)
}

func (r *storeReader) check(ctx context.Context) error {
	scope, err := r.recheck(ctx)
	if err != nil {
		return err
	}
	for _, key := range r.original {
		if !slices.Contains(scope.Issues, key) {
			return activity.ErrOutOfReach
		}
	}
	scope.Issues = slices.Clone(r.original)
	r.scope = scope
	return nil
}

func (r *storeReader) ties(ctx context.Context) ([]activity.SessionTie, error) {
	pages, err := r.store.SessionPages(ctx, r.scope, r.window, "")
	if err != nil {
		return nil, err
	}
	var ties []activity.SessionTie
	for _, page := range pages {
		rows, err := r.tiesOfPage(ctx, page)
		if err != nil {
			return nil, err
		}
		ties = append(ties, rows...)
	}
	if err := r.check(ctx); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(ties, func(tie activity.SessionTie) bool {
		return !slices.Contains(r.scope.Issues, tie.IssueKey)
	}), nil
}

func (r *storeReader) tiesOfPage(ctx context.Context, page activity.SessionPage) ([]activity.SessionTie, error) {
	return r.splitPage(ctx, page, func(ctx context.Context, page activity.SessionPage) ([]activity.SessionTie, error) {
		return r.store.SessionTies(ctx, r.scope, r.window, page, "")
	})
}

func (r *storeReader) hours(ctx context.Context) ([]SessionHour, error) {
	pages, err := r.store.SessionPages(ctx, r.scope, r.window, "")
	if err != nil {
		return nil, err
	}
	var hours []SessionHour
	for _, page := range pages {
		rows, err := r.splitPage(ctx, page, func(ctx context.Context, page activity.SessionPage) ([]SessionHour, error) {
			return r.views.SessionHours(ctx, r.scope, r.window, page, "")
		})
		if err != nil {
			return nil, err
		}
		hours = append(hours, rows...)
	}
	return hours, nil
}

func (r *storeReader) splitPage[T any](ctx context.Context, page activity.SessionPage,
	read func(context.Context, activity.SessionPage) ([]T, error)) ([]T, error) {
	if err := r.check(ctx); err != nil {
		return nil, err
	}
	rows, err := read(ctx, page)
	if err == nil || !r.store.IsReadLimit(err) {
		return rows, err
	}
	if err := r.check(ctx); err != nil {
		return nil, err
	}
	mid, midErr := r.store.SessionMidpoint(ctx, r.scope, r.window, page, "")
	if midErr != nil {
		return nil, midErr
	}
	if mid == "" || mid == page.FirstID || mid == page.EndID {
		return nil, err
	}
	first, err := r.splitPage(ctx, activity.SessionPage{FirstID: page.FirstID, EndID: mid}, read)
	if err != nil {
		return nil, err
	}
	second, err := r.splitPage(ctx, activity.SessionPage{FirstID: mid, EndID: page.EndID}, read)
	if err != nil {
		return nil, err
	}
	return append(first, second...), nil
}

func byPairs[T any](ctx context.Context, r *storeReader, sessions []SessionKey,
	read func(context.Context, []SessionKey) ([]T, error)) ([]T, error) {
	var rows []T
	for chunk := range slices.Chunk(sessions, MaxViewPairs) {
		read, err := readChunk(ctx, r, chunk, read)
		if err != nil {
			return nil, err
		}
		rows = append(rows, read...)
	}
	return rows, nil
}

func readChunk[T any](ctx context.Context, r *storeReader, sessions []SessionKey,
	read func(context.Context, []SessionKey) ([]T, error)) ([]T, error) {
	if len(sessions) == 0 {
		return nil, nil
	}
	if err := r.check(ctx); err != nil {
		return nil, err
	}
	rows, err := read(ctx, sessions)
	if err == nil || !r.store.IsReadLimit(err) || len(sessions) == 1 {
		return rows, err
	}
	half := len(sessions) / 2
	first, err := readChunk(ctx, r, sessions[:half], read)
	if err != nil {
		return nil, err
	}
	second, err := readChunk(ctx, r, sessions[half:], read)
	if err != nil {
		return nil, err
	}
	return append(first, second...), nil
}

func hostRefsOf(sessions []SessionKey) []string {
	hostRefs := make([]string, 0, len(sessions))
	for _, key := range sessions {
		hostRefs = append(hostRefs, key.HostRef)
	}
	slices.Sort(hostRefs)
	return slices.Compact(hostRefs)
}

func sessionsOf(members []member) []SessionKey {
	keys := make([]SessionKey, 0, len(members))
	for _, m := range members {
		keys = append(keys, m.key)
	}
	slices.SortFunc(keys, compareKeys)
	return slices.Compact(keys)
}

func storeFacts(ctx context.Context, r *storeReader, cut time.Time) (*facts, error) {
	ties, err := r.ties(ctx)
	if err != nil {
		return nil, err
	}
	f := newFacts(r.window, cut)
	f.members = membersOf(ties)
	sessions := sessionsOf(f.members)
	hours, err := r.hours(ctx)
	if err != nil {
		return nil, err
	}
	f.addHours(hours)
	minutes, err := byPairs(ctx, r, sessions, func(ctx context.Context, keys []SessionKey) ([]SessionMinute, error) {
		return r.views.ActivityMinutes(ctx, r.scope, keys, r.window)
	})
	if err != nil {
		return nil, err
	}
	f.addMinutes(minutes)
	compactions, err := byPairs(ctx, r, sessions, func(ctx context.Context, keys []SessionKey) ([]SessionCompaction, error) {
		return r.views.Compactions(ctx, r.scope, keys, r.window)
	})
	if err != nil {
		return nil, err
	}
	f.work, err = readTimelineCut(ctx, r, sessions, cut)
	if err != nil {
		return nil, err
	}
	f.addCompactions(committedCompactions(compactions, f.work))
	if err := r.check(ctx); err != nil {
		return nil, err
	}
	visits, err := r.views.StageVisits(ctx, r.scope, r.window)
	if err != nil && !errors.Is(err, ErrViewNotGranted) {
		return nil, err
	}
	f.visits, f.visitsRefused = visits, err != nil
	return f, nil
}
