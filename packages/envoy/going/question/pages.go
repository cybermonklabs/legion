package question

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

const listReads = 3

// ListedRows is the most rows that one read of a list takes, in pages of at most ListedPage rows: a
// plan's read of a list it chooses a record from, a row's read of the list that names a record, and
// an answer's read of the agent roster. A read that stops there says that the list holds more.
const (
	ListedRows = 3000
	ListedPage = 200
)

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
	rows    []T
	total   int
	counted bool
	next    int
	steps   []int
	pages   int
	whole   bool
	moved   bool
	unread  bool
}

type servedPage[T any] struct {
	Items []T   `json:"items"`
	Total *int  `json:"total"`
	More  *bool `json:"has_more"`
	Limit int   `json:"limit"`
}

func ofAll(counted bool, total int) string {
	if !counted {
		return ""
	}
	return " " + strconv.Itoa(total)
}

type pageReader func(ctx context.Context, label, path string, into any) (Read, bool, error)

// PagedList is a list that a plan reads page by page, as an answer reads one: at Path with Values,
// Limit rows a page and Pages pages at most, each row known by Key. After, where the list takes it, is
// the query key that starts a page above a Key in byte order, in the order that Values give.
type PagedList[T any] struct {
	Path   string
	Values url.Values
	Limit  int
	Pages  int
	Key    func(T) string
	After  string
}

// ListOf is how a plan and a row read list at path with values: pages of the largest page the list
// gives, at most ListedPage rows, up to ListedRows rows, each row known by its whole text. A list
// that pages by After is read in the order of the member that its Of names, above the last row of
// each page, each row known by that member.
func ListOf(list goingapi.Operation, path string, values url.Values) PagedList[map[string]any] {
	paged := PagedList[map[string]any]{Path: path, Values: values, Limit: goingapi.PageOf(list, ListedPage), Key: func(row map[string]any) string {
		raw, _ := json.Marshal(row)
		return string(raw)
	}}
	paged.Pages = ListedRows / paged.Limit
	if list.After == "" {
		return paged
	}
	member := strings.Trim(list.Of[strings.LastIndex(list.Of, "/")+1:], "{}")
	paged.Values = url.Values{}
	maps.Copy(paged.Values, values)
	paged.Values.Set("sort", member)
	paged.After, paged.Key = list.After, func(row map[string]any) string {
		key, _ := row[member].(string)
		return key
	}
	return paged
}

// ReadList reads each page of l through read, and whether it read every row of the list. Each page
// after the first starts at the last row of the page before it, and a list that moved while it was
// read is read again, three times at most. It read not every row where a page could not be read, the
// list moved in each reading, the list says neither its total nor whether more rows follow, or l.Pages
// pages do not reach its end.
func ReadList[T any](ctx context.Context, read func(ctx context.Context, path string, into any) (bool, error), l PagedList[T]) ([]T, bool, error) {
	got, err := readPages(ctx, func(ctx context.Context, _, path string, into any) (Read, bool, error) {
		found, err := read(ctx, path, into)
		return Read{}, found, err
	}, pageList[T]{path: l.Path, values: l.Values, key: l.Key, after: l.After, limit: l.Limit, pages: l.Pages}, paged[T]{})
	if err != nil {
		return nil, false, err
	}
	return got.rows, got.whole && !got.moved && !got.unread, nil
}

// FindListed reads the row of l whose Key is id, in a list that l.After pages: it asks for the rows
// above id without its last byte, and reads on above the last row of each full page until a row
// reaches id or a page ends the list, l.Pages pages at most, so rows that share all but their last
// byte with id cannot hide it. It answers the row, whether the list holds it, and whether it read far
// enough to know; a page that could not be read is not far enough.
func FindListed[T any](ctx context.Context, read func(ctx context.Context, path string, into any) (bool, error), l PagedList[T], id string) (T, bool, bool, error) {
	var none T
	if id == "" || l.After == "" {
		return none, false, false, nil
	}
	above := id[:len(id)-1]
	for range l.Pages {
		values := maps.Clone(l.Values)
		if values == nil {
			values = url.Values{}
		}
		values.Set("limit", strconv.Itoa(l.Limit))
		values.Set(l.After, above)
		var page servedPage[T]
		if found, err := read(ctx, l.Path+"?"+values.Encode(), &page); err != nil || !found {
			return none, false, false, err
		}
		for _, row := range page.Items {
			switch key := l.Key(row); {
			case key == id:
				return row, true, true, nil
			case key > id:
				return none, false, true, nil
			}
		}
		if len(page.Items) < l.Limit {
			return none, false, true, nil
		}
		above = l.Key(page.Items[len(page.Items)-1])
	}
	return none, false, false, nil
}

func readPages[T any](ctx context.Context, read pageReader, l pageList[T], from paged[T]) (paged[T], error) {
	out := from
	for reading := 1; ; reading++ {
		next, err := l.reading(ctx, read, out, reading)
		if err != nil || !next.moved || reading == listReads {
			return next, err
		}
		out = paged[T]{}
	}
}

func (l pageList[T]) reading(ctx context.Context, get pageReader, out paged[T], reading int) (paged[T], error) {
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
		offset := max(len(out.rows)-1, 0)
		if len(out.steps) > 0 && !out.counted {
			offset = out.next
		}
		switch {
		case l.after == "":
			values.Set("offset", strconv.Itoa(offset))
			if offset > 0 {
				label += fmt.Sprintf(", from row %d", offset+1)
			}
		case last != "":
			values.Set(l.after, last)
			label += ", after " + last
		}
		var page servedPage[T]
		read, found, err := get(ctx, label, l.path+"?"+values.Encode(), &page)
		if err != nil {
			return out, err
		}
		if !found {
			out.unread = true
			return out, nil
		}
		first := len(out.steps) == 0
		out.steps = append(out.steps, read.Step)
		added, counted := page.Items, page.Total != nil
		switch {
		case first:
			out.total, out.counted = 0, counted
			if counted {
				out.total = *page.Total
			}
		case l.after != "":
		case len(added) > 0 && l.key(added[0]) == last:
			added = added[1:]
		case counted:
			out.moved = true
			return out, nil
		}
		for _, row := range added {
			if seen[l.key(row)] {
				out.moved = true
				return out, nil
			}
			seen[l.key(row)] = true
			out.rows = append(out.rows, row)
		}
		span := l.limit
		if page.Limit > 0 {
			span = page.Limit
		}
		out.next = offset + span - 1
		switch {
		case !counted && page.More == nil:
			return out, nil
		case counted != out.counted:
			out.moved = true
			return out, nil
		case counted && (*page.Total != out.total || len(out.rows) > out.total || len(added) == 0 && len(out.rows) < out.total):
			out.moved = true
			return out, nil
		case counted && len(out.rows) == out.total:
			out.whole = true
		case !counted && !*page.More:
			out.whole, out.total, out.counted = true, len(out.rows), true
		case l.enough != nil && l.enough(added):
			return out, nil
		}
	}
	return out, nil
}
