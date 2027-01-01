package core

import (
	"context"
	"fmt"
	"math"
	"slices"
	"sort"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type parentChange struct {
	event  int64
	parent string
}

type parentHistory map[string][]parentChange

const parentHistoryQuery = `
	select issue_key, id, coalesce(parent, '') from (
		select issue_key, id, payload->>'parent' as parent,
			lag(payload->>'parent') over (partition by issue_key order by id) as previous,
			row_number() over (partition by issue_key order by id) as n
		from events
		where issue_key = any($1::text[]) and type in ('issue.created', 'issue.updated', 'issue.closed')
	) written
	where n = 1 or parent is distinct from previous
	order by issue_key, id
`

func readParentHistory(ctx context.Context, q store.Queryer, keys []string) (parentHistory, error) {
	history := parentHistory{}
	for len(keys) > 0 {
		rows, err := q.Query(ctx, parentHistoryQuery, keys)
		if err != nil {
			return nil, fmt.Errorf("read the parents of %d issues from their events: %w", len(keys), err)
		}
		var (
			issue  string
			change parentChange
		)
		if _, err := pgx.ForEachRow(rows, []any{&issue, &change.event, &change.parent}, func() error {
			history[issue] = append(history[issue], change)
			return nil
		}); err != nil {
			return nil, fmt.Errorf("read the parents of %d issues from their events: %w", len(keys), err)
		}
		for _, key := range keys {
			if _, read := history[key]; !read {
				history[key] = nil
			}
		}
		keys = history.above(keys)
	}
	return history, nil
}

func (h parentHistory) above(keys []string) []string {
	var next []string
	queued := make(map[string]bool, len(keys))
	for _, key := range keys {
		for _, change := range h[key] {
			if _, read := h[change.parent]; change.parent != "" && !read && !queued[change.parent] {
				queued[change.parent] = true
				next = append(next, change.parent)
			}
		}
	}
	return next
}

func (h parentHistory) upTo(issue string, event int64) []parentChange {
	changes := h[issue]
	return changes[:sort.Search(len(changes), func(at int) bool { return changes[at].event > event })]
}

func (h parentHistory) parentAt(issue string, event int64) string {
	changes := h[issue]
	if len(changes) == 0 {
		return ""
	}
	if written := h.upTo(issue, event); len(written) > 0 {
		return written[len(written)-1].parent
	}
	return changes[0].parent
}

func (h parentHistory) lastChange(issue string, event int64) int64 {
	if written := h.upTo(issue, event); len(written) > 0 {
		return written[len(written)-1].event
	}
	return 0
}

func (h parentHistory) pathTo(issue, root string, event int64, roots []string) ([]string, bool) {
	path := []string{issue}
	for parent := h.parentAt(issue, event); parent != ""; parent = h.parentAt(parent, event) {
		if slices.Contains(roots, parent) {
			return path, parent == root
		}
		if len(path) > ParentDepthCap {
			break
		}
		path = append(path, parent)
	}
	return path, false
}

func (h parentHistory) arrival(issue, root string, roots []string) (int64, bool) {
	for event := int64(math.MaxInt64); ; {
		path, under := h.pathTo(issue, root, event, roots)
		if !under {
			return 0, false
		}
		var last int64
		for _, key := range path {
			last = max(last, h.lastChange(key, event))
		}
		if last == 0 {
			return 0, false
		}
		if _, under := h.pathTo(issue, root, last-1, roots); !under {
			return last, true
		}
		event = last - 1
	}
}
