package messagekit

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/sightkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
)

// ListAnswerKeyFor is the key of a kept list answer. The answer of a caller from whom rows are
// hidden is kept and written plain, since the route's layers still take the origins of hidden
// agents out of it.
func ListAnswerKeyFor(r *http.Request, route, owner, etag string, begun wirekit.ListReadBegun) wirekit.ListAnswerKey {
	sight := sightkit.ListAnswerSight(r.Context())
	return wirekit.ListAnswerKey{
		Route: route,
		Owner: owner,
		Etag:  etag,
		Sight: sight,
		Begun: begun,
		Gzip:  sight == "" && wirekit.AcceptsEncoding(r.Header.Get("Accept-Encoding"), wirekit.CompressedEncoding),
	}
}
