package api

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func withoutAsOf(r *http.Request) *http.Request {
	pairs := slices.DeleteFunc(strings.Split(r.URL.RawQuery, "&"), func(pair string) bool {
		name, _, _ := strings.Cut(pair, "=")
		key, err := url.QueryUnescape(name)
		return err == nil && key == core.AsOfParameter
	})
	target := *r.URL
	target.RawQuery = strings.Join(pairs, "&")
	r = r.WithContext(r.Context())
	r.URL = &target
	return r
}

const undecodableAsOf = "as_of: the query names as_of and does not decode (%v): send a query in which each pair decodes"

func readsAtItsCut(credential *model.Credential) bool {
	return credential != nil && credential.ReadOnly && !credential.Cut.IsZero()
}

type credentialReader func(http.ResponseWriter, *http.Request) (*model.Credential, bool)

func resolvedCredential(_ http.ResponseWriter, r *http.Request) (*model.Credential, bool) {
	return core.ResolvedCredential(r.Context()), true
}

func (s *server) asOfGate(route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	if core.CallerKindFactsOf(route.Caller.Kind).NoCredential {
		return s.asOfGateOf(route, resolvedCredential, next)
	}
	return s.asOfGateOf(route, s.AdmittedCredential, next)
}

func (s *server) asOfGateOf(route core.ApiRoute, credentialOf credentialReader, next http.HandlerFunc) http.HandlerFunc {
	name := route.Method + " " + route.Pattern
	absent := route.AbsentFields
	answers := route.Read.AsOf == routing.AsOfAnswers
	queryDecoded := route.Decoded()
	notServed := core.AsOfParameter + ": " + name + " holds no history; it answers the present only"
	return func(w http.ResponseWriter, r *http.Request) {
		credential, ok := credentialOf(w, r)
		if !ok {
			return
		}
		if readsAtItsCut(credential) {
			if answers {
				if queryDecoded {
					r = withoutAsOf(r)
				}
				requestkit.ServeAtCut(w, r, name, absent, asof.CutAt(credential.Cut), accesslog.CutFromToken, next)
				return
			}
			next(w, r)
			return
		}
		// A decoded row's decoder refuses a key its query does not declare, as_of among them, so
		// the gate reads as_of only where the row answers it.
		if queryDecoded && !answers {
			next(w, r)
			return
		}
		// A pair names as_of only where the raw query holds as_of, or a percent-escape that can
		// decode to it, so a query that holds neither is not parsed here.
		if raw := r.URL.RawQuery; !strings.Contains(raw, core.AsOfParameter) && !strings.Contains(raw, "%") {
			next(w, r)
			return
		}
		query, undecodable := url.ParseQuery(r.URL.RawQuery)
		values, sent := query[core.AsOfParameter]
		if undecodable != nil && !sent {
			sent = graph.QueryNames(r.URL.RawQuery, core.AsOfParameter)
		}
		if !sent {
			next(w, r)
			return
		}
		if !answers {
			core.WriteError(w, r, apicode.AsOfNotServed, notServed)
			return
		}
		if undecodable != nil {
			core.WriteError(w, r, apicode.InvalidAsOf, fmt.Sprintf(undecodableAsOf, undecodable))
			return
		}
		if len(values) > 1 {
			core.WriteError(w, r, apicode.InvalidAsOf, fmt.Sprintf(
				"as_of is in the request %d times: send one as_of", len(values)))
			return
		}
		cut, err := asof.ParseCut(values[0])
		if err != nil {
			core.WriteError(w, r, apicode.InvalidAsOf, err.Error())
			return
		}
		// The database's present time, read once a request. The context carries no cut yet, so
		// the store sends the statement as it is written.
		var now time.Time
		if err := s.Deps.Store.Pool.QueryRow(r.Context(), apiaccess.SelectNowQuery).Scan(&now); err != nil {
			s.WriteHandlerError(w, r, fmt.Errorf("read the database's present time to check as_of: %w", err))
			return
		}
		if cut.Time().After(now) {
			core.WriteError(w, r, apicode.InvalidAsOf, fmt.Sprintf(
				"as_of %s is later than the database's present time, %s: a read at a past time answers only a time that is past",
				cut, core.CutText(now)))
			return
		}
		if _, decided := r.Context().Value(core.ResolvedCallerKey{}).(core.ResolvedCaller); !decided {
			r = s.WithResolvedCaller(r)
		}
		requestkit.ServeAtCut(w, r, name, absent, cut, accesslog.CutFromAsOf, next)
	}
}
