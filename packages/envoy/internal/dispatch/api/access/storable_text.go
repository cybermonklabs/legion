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
	_, refusal := unstorableKey(raw)
	return refusal
}

func unstorableKey(raw string) (key string, refusal *apicode.Refused) {
	if strings.IndexByte(raw, '%') < 0 && text.Storable(raw) {
		return "", nil
	}
	query, _ := url.ParseQuery(raw)
	for _, name := range slices.Sorted(maps.Keys(query)) {
		field := "query parameter " + nuljson.NulEscaped(name)
		if refusal := core.UnstorableText(field, name); refusal != nil {
			return name, refusal
		}
		for _, value := range query[name] {
			if refusal := core.UnstorableText(field, value); refusal != nil {
				return name, refusal
			}
		}
	}
	return "", nil
}

// refuseUnstorableParameters serves handler only when none of the request's path or query
func (s *Server) RefuseUnstorableParameters(pattern string, handler http.HandlerFunc) http.HandlerFunc {
	wildcards := routing.PatternWildcards(pattern)
	return func(w http.ResponseWriter, r *http.Request) {
		if refusal := UnstorableParameter(r, wildcards); refusal != nil {
			s.WriteHandlerError(w, r, refusal)
			return
		}
		handler(w, r)
	}
}

// RefuseUnstorableInput is RefuseUnstorableParameters for a route that Huma reads, whose refusals of its
// input have one code. It stands before Huma, since the layers between look rows up by these texts.
func (s *Server) RefuseUnstorableInput(pattern string, handler http.HandlerFunc) http.HandlerFunc {
	wildcards := routing.PatternWildcards(pattern)
	return func(w http.ResponseWriter, r *http.Request) {
		if input, refusal := unstorableParameter(r, wildcards); refusal != nil {
			s.WriteHandlerError(w, r, apicode.RefuseInput(input, apicode.InvalidInput, "%s", refusal.Message))
			return
		}
		handler(w, r)
	}
}

// UnstorableParameter refuses a value of the path or of the query that the database stores no text of.
func UnstorableParameter(r *http.Request, wildcards []string) *apicode.Refused {
	_, refusal := unstorableParameter(r, wildcards)
	return refusal
}

func unstorableParameter(r *http.Request, wildcards []string) (name string, refusal *apicode.Refused) {
	for _, wildcard := range wildcards {
		if refusal := core.UnstorableText("path parameter "+wildcard, r.PathValue(wildcard)); refusal != nil {
			return wildcard, refusal
		}
	}
	return unstorableKey(r.URL.RawQuery)
}
