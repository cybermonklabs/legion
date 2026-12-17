package api

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// retiredPageVerdictKey is the context key under which refuseRetiredPage keeps its verdict on a
// request, so the members of a read of several records, each run through routeLayers on the
// request's context (reference_reads.go), read the registry for it once.
type retiredPageVerdictKey struct{}

// retiredPageMessage is the reason a 410 BUILD_RETIRED carries.
const retiredPageMessage = "this page runs a version of Dispatch that is retired: reload it to receive updates"

// refuseRetiredPage answers a request of a page whose build is retired (retiredBuild, the build the
// page names in contracts.DispatchWebBuildHeader) 410 BUILD_RETIRED, before any layer inside it
// reads, gates, writes or claims an Idempotency-Key, so a write refused so is made under its key by
// the reloaded page as if this one had never sent it. The page keeps its writes and reloads, or
// offers Reload, and never sends the request again. A request naming no build (an agent's, a
// command's) or this process's own build is served without a read of the registry, so only pages of
// another build - during a roll, and for the minutes before their build retires - pay for the read.
// A read that fails retires nothing.
func (s *server) refuseRetiredPage(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		build := r.Header.Get(contracts.DispatchWebBuildHeader)
		if build == "" || build == s.deps.DashboardEntry || s.deps.Store == nil {
			handler(w, r)
			return
		}
		retired, judged := r.Context().Value(retiredPageVerdictKey{}).(bool)
		if !judged {
			var err error
			if _, retired, err = s.retiredBuild(r.Context(), build); err != nil {
				s.log().Warn("dispatch: could not read whether a request's page build is retired", "error", err)
			}
			r = r.WithContext(context.WithValue(r.Context(), retiredPageVerdictKey{}, retired))
		}
		if retired {
			// A browser keeps a 410 that carries no Cache-Control as fresh for ever, and the page
			// that reloads asks the same GETs: kept, the refusal would answer the reloaded page of
			// the live build too. The header names no build, so the answer must not be kept at all.
			w.Header().Set("Cache-Control", "no-store")
			writeError(w, r, apicode.BuildRetired, retiredPageMessage)
			return
		}
		handler(w, r)
	}
}
