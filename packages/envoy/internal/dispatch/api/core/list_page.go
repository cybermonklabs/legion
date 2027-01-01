package core

import (
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
)

const (
	// NextPageText says of a list of /api/v2 how its reader goes from one page to the next.
	NextPageText = "next is the address of the next page, to be sent as it stands, and null on the last page and with limit=0. " +
		"Its page_token holds the place of the page's last row, and the next page starts behind that place, whatever joined or " +
		"left the list since. It takes another limit. With other filters, another sort or another include it is 400 " +
		"PAGE_TOKEN_FILTERS, and one that this list did not make is 400 PAGE_TOKEN_INVALID. The server keeps nothing for it, and it does not expire."
	// NextPageOrOffsetText is NextPageText for a list that still takes an offset.
	NextPageOrOffsetText = NextPageText + " offset counts rows from the start of the list, and beside page_token it is 400 PAGE_TOKEN_OFFSET."
)

// ByCreation is the order of a list whose rows hold created_at and a uuid id, the oldest first.
var ByCreation = keyset.Order{Name: "created_at", Fixed: true, Columns: []keyset.Column{
	{SQL: "created_at", Type: keyset.Time}, {SQL: "id", Type: keyset.UUID},
}}

// CreationPlace is the place of a row in ByCreation.
func CreationPlace(createdAt time.Time, id string) keyset.Place {
	return keyset.Place{keyset.IntegerValue(createdAt.UnixMicro()), keyset.UUIDValue(uuid.MustParse(id))}
}

// V2Page is the page that the decoder opened for a list that declares its orders, or nil where the
// query names its page in the list's own form (routing.OwnPage).
func V2Page(r *http.Request) *keyset.Page {
	decoded, ok := DecodedV2(r)
	if !ok {
		panic(fmt.Sprintf("V2Page: the decoder read no query of %s %s", r.Method, r.Pattern))
	}
	return decoded.Page
}
