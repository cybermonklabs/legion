package question

import (
	"context"
	"fmt"
	"maps"
	"net/url"
	"strconv"
)

const listReads = 3

type pageList[T any] struct {
	label  string
	path   string
	values url.Values
	key    func(T) string
	after  string
	limit  int
	pages  int
	enough func([]T) bool
}

type paged[T any] struct {
	rows   []T
	total  int
	steps  []int
	pages  int
	whole  bool
	moved  bool
	unread bool
}

func readPages[T any](ctx context.Context, a *answer, l pageList[T], from paged[T]) (paged[T], error) {
	out := from
	for reading := 1; ; reading++ {
		next, err := l.reading(ctx, a, out, reading)
		if err != nil || !next.moved || reading == listReads {
			return next, err
		}
		out = paged[T]{}
	}
}

func (l pageList[T]) reading(ctx context.Context, a *answer, out paged[T], reading int) (paged[T], error) {
	seen := make(map[string]bool, len(out.rows))
	for _, row := range out.rows {
		seen[l.key(row)] = true
	}
	out.moved = false
	for ; out.pages < l.pages && !out.whole; out.pages++ {
		label := l.label
		if reading > 1 {
			label += " again"
		}
		values := maps.Clone(l.values)
		if values == nil {
			values = url.Values{}
		}
		values.Set("limit", strconv.Itoa(l.limit))
		last := ""
		if len(out.rows) > 0 {
			last = l.key(out.rows[len(out.rows)-1])
		}
		switch offset := max(len(out.rows)-1, 0); {
		case l.after == "":
			values.Set("offset", strconv.Itoa(offset))
			if offset > 0 {
				label += fmt.Sprintf(", from row %d", offset+1)
			}
		case last != "":
			values.Set(l.after, last)
			label += ", after " + last
		}
		var page list[T]
		read, found, err := a.get(ctx, label, l.path+"?"+values.Encode(), &page)
		if err != nil {
			return out, err
		}
		if !found {
			out.unread = true
			return out, nil
		}
		out.steps = append(out.steps, read.Step)
		added := page.Items
		switch {
		case len(out.rows) == 0:
			out.total = page.Total
		case l.after != "":
		case len(added) == 0 || l.key(added[0]) != last:
			out.moved = true
			return out, nil
		default:
			added = added[1:]
		}
		for _, row := range added {
			if seen[l.key(row)] {
				out.moved = true
				return out, nil
			}
			seen[l.key(row)] = true
			out.rows = append(out.rows, row)
		}
		switch {
		case page.Total != out.total || len(out.rows) > out.total || len(added) == 0 && len(out.rows) < out.total:
			out.moved = true
			return out, nil
		case len(out.rows) == out.total:
			out.whole = true
		case l.enough != nil && l.enough(added):
			return out, nil
		}
	}
	return out, nil
}
