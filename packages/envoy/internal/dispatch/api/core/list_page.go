package core

import (
	"fmt"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type OwnPage = routing.OwnPage

// V2Page is the page that the decoder opened for a list that declares its orders, or nil where the
// query names its page in the list's own form (OwnPage).
func V2Page(r *http.Request) *keyset.Page {
	decoded, ok := DecodedV2(r)
	if !ok {
		panic(fmt.Sprintf("V2Page: the decoder read no query of %s %s", r.Method, r.Pattern))
	}
	return decoded.Page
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
