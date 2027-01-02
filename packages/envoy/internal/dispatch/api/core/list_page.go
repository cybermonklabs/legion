package core

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
)

// V2Page is the page that the decoder opened for a list that declares its orders, or nil where the
// query names its page in the list's own form (routing.OwnPage).
func V2Page(r *http.Request) *keyset.Page {
	decoded, ok := DecodedV2(r)
	if !ok {
		panic(fmt.Sprintf("V2Page: the decoder read no query of %s %s", r.Method, r.Pattern))
	}
	return decoded.Page
}

// SortedPage answers the page that r asks for of a list that Go sorts and that still takes offset, and the
// address of the page after it. The rows are all rows of the list, which it sorts in place.
func SortedPage[T any](r *http.Request, query PageQuery, rows []T, place func(T) keyset.Place) (Page[T], *string) {
	items, next := keyset.Sort(*V2Page(r), rows, place)
	if query.Limit > 0 && query.Limit < len(rows) && query.Offset == 0 {
		same := r.URL.RequestURI()
		items, next = nil, &same
	}
	return NewPage(items, len(rows), query), next
}
