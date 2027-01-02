package core

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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

// OpenPage is the page of at most limit rows in order that r's query asks for, or nil where own says that
// the query names its page in the list's own form. The decoder opens the page of each list that it reads
// with it, and an operation's binding that of a list whose query Huma read.
func OpenPage(r *http.Request, own func(url.Values) bool, order keyset.Order, limit int) (*keyset.Page, error) {
	sent := r.URL.Query()
	if decoded, ok := DecodedV2(r); ok {
		sent = decoded.Values
	}
	if own != nil && own(sent) {
		return nil, nil
	}
	if sent.Has("page_token") && sent.Has("offset") {
		return nil, Errorf(apicode.PageTokenOffset,
			"page_token holds the place of the page, so it takes no offset: send the address in next as it stands, or page by offset without page_token")
	}
	page, err := keyset.Open(order, r.URL.EscapedPath(), sent, limit)
	if sent.Has("page_token") && !errors.Is(err, keyset.ErrToken) {
		accesslog.NotePlacePage(r.Context())
	}
	switch {
	case errors.Is(err, keyset.ErrToken):
		return nil, Errorf(apicode.PageTokenInvalid,
			"page_token is no token of this list: send the address in the next of the page before it as it stands, or read the list from its first page")
	case errors.Is(err, keyset.ErrFilters):
		return nil, Errorf(apicode.PageTokenFilters,
			"page_token was made with other filters, another sort or other options: send the address in the next of the page before it as it stands, or read the list with these from its first page")
	case err != nil:
		return nil, err
	}
	return &page, nil
}
