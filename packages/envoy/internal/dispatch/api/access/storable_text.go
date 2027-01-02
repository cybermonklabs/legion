package access

import (
	"maps"

	"net/url"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/nuljson"
	"net/http"
)

func UnstorableQuery(raw string) *apicode.Refused {
	if strings.IndexByte(raw, '%') < 0 && text.Storable(raw) {
		return nil
	}
	query, _ := url.ParseQuery(raw)
	for _, name := range slices.Sorted(maps.Keys(query)) {
		shown := nuljson.NulEscaped(name)
		for _, sent := range slices.Concat([]string{name}, query[name]) {
			if refusal := core.UnstorableText(shown, "query parameter "+shown, sent); refusal != nil {
				return refusal
			}
		}
	}
	return nil
}

func (s *Server) RefuseUnstorableParameters(route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
	wildcards := routing.PatternWildcards(route.Pattern)
	return func(w http.ResponseWriter, r *http.Request) {
		if refusal := UnstorableParameter(r, route, wildcards); refusal != nil {
			s.WriteHandlerError(w, r, refusal)
			return
		}
		handler(w, r)
	}
}

// UnstorableParameter refuses a value of the path or of the query that the database stores no text of. No
// thing has such a name, so route answers it in the path as it answers an unknown one.
func UnstorableParameter(r *http.Request, route core.ApiRoute, wildcards []string) *apicode.Refused {
	for _, wildcard := range wildcards {
		if refusal := core.UnstorableText(wildcard, "path parameter "+wildcard, r.PathValue(wildcard)); refusal != nil {
			if unknown, named := route.UnknownName(wildcard); named {
				refusal.Code = unknown
			}
			return refusal
		}
	}
	return UnstorableQuery(r.URL.RawQuery)
}
