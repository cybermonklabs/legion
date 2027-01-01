package core

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
)

// OwnPage says of a list's query, as the decoder accepted it, that it names its page in a form that
// the list reads itself: by a cursor of its own, or by a token that no place of an order stands in.
// The decoder then opens no page, and the handler refuses what does not fit.
type OwnPage func(query url.Values) bool

// V2Page is the page that the decoder opened for a list that declares its orders, or nil where the
// query names its page in the list's own form (OwnPage).
func V2Page(r *http.Request) *keyset.Page {
	decoded, ok := DecodedV2(r)
	if !ok {
		panic(fmt.Sprintf("V2Page: the decoder read no query of %s %s", r.Method, r.Pattern))
	}
	return decoded.Page
}

// SortedPage answers the page that r asks for of a list that Go sorts and that still takes offset, and the
// address of the page after it. The rows are all rows of the list, which it sorts in place. A query that
// names no limit reads a list without a default limit whole.
func SortedPage[T any](r *http.Request, query PageQuery, rows []T, place func(T) keyset.Place) (Page[T], *string) {
	if query.Limit == 0 && !SentQuery(r).Has("limit") {
		query.Limit = len(rows)
	}
	page := *V2Page(r)
	page.Limit = query.Limit
	if page.Limit > 0 {
		page.Limit += query.Offset
	}
	items, next := keyset.Sort(page, rows, place)
	return NewPage(items[min(query.Offset, len(items)):], len(rows), query), next
}

// OrderNamed is the order that a list's query names, read backwards where the query says so.
func OrderNamed(orders []keyset.Order, sort QuerySort) (keyset.Order, bool) {
	at := slices.IndexFunc(orders, func(order keyset.Order) bool { return order.Name == sort.Field })
	switch {
	case at < 0:
		return keyset.Order{}, false
	case sort.Descending:
		return orders[at].Reversed(), true
	}
	return orders[at], true
}

// CheckOrders says why the decoder can't page a list of the query in the orders that its row
// declares, or nil. A row that declares none is no list that it pages.
func (schema QuerySchema) CheckOrders(orders []keyset.Order) error {
	if len(orders) == 0 {
		return nil
	}
	for _, key := range []string{"limit", "page_token"} {
		if _, declared := schema.Field(key); !declared {
			return fmt.Errorf("its query declares no %s", key)
		}
	}
	names := make([]string, len(orders))
	for index, order := range orders {
		if err := order.Check(); err != nil {
			return err
		}
		if slices.Contains(names[:index], order.Name) {
			return fmt.Errorf("it declares the order %s twice", order.Name)
		}
		names[index] = order.Name
	}
	sort, sorts := schema.Field("sort")
	if !sorts {
		if len(orders) > 1 {
			return errors.New("it declares several orders, and its query no sort that names one")
		}
		return nil
	}
	for _, name := range sort.Enum {
		if !slices.Contains(names, name) {
			return fmt.Errorf("its sort takes %s, which it declares no order for", name)
		}
	}
	for _, name := range names {
		if !slices.Contains(sort.Enum, name) {
			return fmt.Errorf("it declares the order %s, which its sort does not take", name)
		}
	}
	return nil
}
