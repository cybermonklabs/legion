package access

import (
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/nuljson"
)

func unstorableKey(raw string) (key string, refusal *apicode.Refused) {
	if strings.IndexByte(raw, '%') < 0 && text.Storable(raw) {
		return "", nil
	}
	query, _ := url.ParseQuery(raw)
	for _, name := range slices.Sorted(maps.Keys(query)) {
		shown := nuljson.NulEscaped(name)
		for _, sent := range slices.Concat([]string{name}, query[name]) {
			if refusal := core.UnstorableText(shown, "query parameter "+shown, sent); refusal != nil {
				return name, refusal
			}
		}
	}
	return "", nil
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

// RefuseUnstorableInput is RefuseUnstorableParameters for a route that Huma reads, whose refusals of its
// input have one code. It stands before Huma, since the layers between look rows up by these texts.
func (s *Server) RefuseUnstorableInput(route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
	wildcards := routing.PatternWildcards(route.Pattern)
	return func(w http.ResponseWriter, r *http.Request) {
		if input, refusal := unstorableParameter(r, route, wildcards); refusal != nil {
			if refusal.Code.Status() == http.StatusBadRequest {
				refusal = apicode.RefuseInput(input, apicode.InvalidInput, "%s", refusal.Message)
			}
			s.WriteHandlerError(w, r, refusal)
			return
		}
		handler(w, r)
	}
}

// UnstorableParameter refuses a value of the path or of the query that the database stores no text of. No
// thing has such a name, so route answers it in the path as it answers an unknown one.
func UnstorableParameter(r *http.Request, route core.ApiRoute, wildcards []string) *apicode.Refused {
	_, refusal := unstorableParameter(r, route, wildcards)
	return refusal
}

func unstorableParameter(r *http.Request, route core.ApiRoute, wildcards []string) (name string, refusal *apicode.Refused) {
	for _, wildcard := range wildcards {
		if refusal := core.UnstorableText(wildcard, "path parameter "+wildcard, r.PathValue(wildcard)); refusal != nil {
			if unknown, named := route.UnknownName(wildcard); named {
				refusal.Code = unknown
			}
			return wildcard, refusal
		}
	}
	return unstorableKey(r.URL.RawQuery)
}
