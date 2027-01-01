package issues

import (
	"fmt"

	"net/http"
	"net/url"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func V2QueryValues(r *http.Request) url.Values {
	decoded, ok := core.DecodedV2(r)
	if !ok {
		panic(fmt.Sprintf("v2QueryValues: the decoder read no query of %s %s: only the handler of a route it reads reads one", r.Method, r.Pattern))
	}
	return decoded.Values
}
