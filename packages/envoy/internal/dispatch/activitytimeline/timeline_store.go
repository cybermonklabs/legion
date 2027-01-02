package activitytimeline

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
)

// storeReader reads the store's session ties and views for one request: it holds the scope the
// viewer had at the last recheck, rechecks before each further read, splits a page the store
// refuses for its memory limit, and reads the views in chunks of MaxViewPairs sessions.
type storeReader struct {
	store   activity.Store
	views   Views
	scope   activity.Scope
	window  activity.Window
	recheck func(context.Context) (activity.Scope, error)
}

// check renews the viewer's scope before a further read of the store and before the answer.
func (r *storeReader) check(ctx context.Context) error {
	scope, err := r.recheck(ctx)
	if err != nil {
		return err
	}
	scope.Issues = slices.DeleteFunc(slices.Clone(scope.Issues), func(key string) bool {
		return !slices.Contains(r.scope.Issues, key)
	})
	r.scope = scope
	return nil
}

// ties is every current tie of the scope's issues inside the window, with the ties of issues the
// viewer lost during the read left out.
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

// hours is the store's hours of every tied session of the scope inside the window.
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

// splitPage reads one page of session IDs, and on the store's read limit splits the page at the
// store's own midpoint and reads each half after a recheck. A midpoint that does not split the
// page means the store refused the read itself, which the caller states as a refusal.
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

// byPairs reads one view for the named sessions in chunks of MaxViewPairs, halving a chunk the
// store refuses for its memory limit. A single session the store still refuses is its own
// refusal, which the caller states.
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

// hostRefsOf is the hosts of the sessions, each once, in order.
func hostRefsOf(sessions []SessionKey) []string {
	hostRefs := make([]string, 0, len(sessions))
	for _, key := range sessions {
		hostRefs = append(hostRefs, key.HostRef)
	}
	slices.Sort(hostRefs)
	return slices.Compact(hostRefs)
}

// sessionsOf is the sessions of the members, each once, in host and session order.
func sessionsOf(members []member) []SessionKey {
	keys := make([]SessionKey, 0, len(members))
	for _, m := range members {
		keys = append(keys, m.key)
	}
	slices.SortFunc(keys, compareKeys)
	return slices.Compact(keys)
}

// storeFacts reads everything the Timeline's figures need of the store at one cut: the ties of
// the scope, the hours of their sessions, their activity by the minute, their compactions, the
// stage visits of the window, and the state of each session's records at the cut.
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
