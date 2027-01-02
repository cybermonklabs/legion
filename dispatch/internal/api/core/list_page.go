package core

import (
	"fmt"
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/platform/keyset"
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
