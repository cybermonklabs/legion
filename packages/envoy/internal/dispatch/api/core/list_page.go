package core

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
)

// TokenListBounds are the bounds of a list that is paged by page_token: limit=0 answers its total alone.
var TokenListBounds = ListBounds{Default: DefaultListLimit, Max: MaxListLimit, Counts: true}

// TokenListText says in a route's description how a list that is paged by page_token is read.
const TokenListText = "limit 0 to 200 (default 50; 0 answers the total alone) and page_token; {items, total, next}: " +
	"next is the address of the next page, null on the last one. A page_token is taken only with the query that made it."

// TokenListRefusals are the refusals of a list that is paged by page_token, and more.
func TokenListRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append([]apicode.Refusal{
		UndeclaredKeyRefusal, LimitRefusal,
		{Condition: apicode.PageTokenUnreadable, Code: apicode.PageTokenInvalid},
		{Condition: apicode.ContinuationOfOtherFilters, Code: apicode.PageTokenFilters},
	}, more...)
}

// OpenListPage reads which page of a list in the order the request asks for.
func OpenListPage(r *http.Request, order keyset.Order, limit int) (keyset.Page, error) {
	decoded, ok := DecodedV2(r)
	if !ok {
		panic(fmt.Sprintf("OpenListPage: the decoder read no query of %s %s", r.Method, r.Pattern))
	}
	page, err := keyset.Open(order, r.URL.EscapedPath(), decoded.Values, limit)
	switch {
	case errors.Is(err, keyset.ErrToken):
		return page, Errorf(apicode.PageTokenInvalid, "page_token is no token of this list: follow the next of the page before it, or read the list from its first page without page_token")
	case errors.Is(err, keyset.ErrFilters):
		return page, Errorf(apicode.PageTokenFilters, "page_token was made with another query: follow the next of the page before it, or read the list with this query from its first page without page_token")
	}
	return page, err
}
