package api

import (
	"context"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

// withinSeenAsk holds a request for the ask its path names by its id to the projects its caller
// reads, the rule withinSeenDocument holds a document to: an ask of a project the caller does not
// read now answers exactly as an ask that does not exist - the status, every byte of the body and
// every header - and a write to it changes nothing. The request reaches the route's layers and
// handler as before, marked with the ask's id (markAskHidden), and every read of an ask by the id
// the path names answers the marked id as an id no ask has (hidesAsk): the reads the handlers
// start with (loadAsk, loadAskOwner, loadAskOwnerAndScope, loadAskOwnerForTransition,
// requireHeldV2 for requireAskV2 and requireThreadV2, snoozeAskIn, unsnoozeAskIn,
// writeAnswerAgreement), and the approve-only gate's read of the ask's kind (askKind). So every
// refusal a layer or a handler makes before its first read, of the credential, the body or the
// input, is the one a missing id gets, and the 404 is the missing id's own, by construction.
// Define names its ask in its body, and holds it to the same rule itself (defineSubject).
//
// It holds every route whose path names an ask by its id (idRoute.Kind), reads and writes, and a
// mark whose path's kind is an ask or an ask's thread (/api/v2/me/marks/{kind}/{id}). It sits just
// inside the prefix layer, so the id it resolves is the whole one the handler reads, and outside
// every other layer, so the approve-only gate's read is marked too. A credential that does not
// resolve, an id that resolves to no ask, and an ask of a project the caller reads pass unmarked,
// to be answered as they were. A read of a past cut answers what the caller reads now: the ask's
// project is read as it stands (asof.WithoutCut), since nothing moves an ask between projects, and
// the caller's projects are today's (requestViewer). A failed read of either is a 500.
func (s *server) withinSeenAsk(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	marks := holdsSegments(route.Pattern, "/marks/{kind}/{id}")
	if !marks && (route.IDs == nil || route.IDs.Kind != "ask") {
		return handler
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if kind := r.PathValue("kind"); marks && kind != "ask" && kind != "thread" {
			handler(w, r)
			return
		}
		r = s.withResolvedCaller(r)
		caller, _, err := s.optionalActor(r)
		if err != nil {
			handler(w, r)
			return
		}
		project, _, err := s.projectOfAsk(asof.WithoutCut(r.Context()), s.deps.Store.Pool, r)
		if err != nil {
			s.writeHandlerError(w, r, fmt.Errorf("read the project of %s: %w", r.URL.Path, err))
			return
		}
		if project == "" {
			handler(w, r)
			return
		}
		r = requestWithViewer(r, caller)
		viewer, err := s.requestViewer(r.Context())
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if !viewerReads(viewer, project) {
			r = markAskHidden(r)
		}
		handler(w, r)
	}
}

// hiddenAskKey is the request-context key of the ask a request's path names by its id whose
// project the request's caller does not read (withinSeenAsk), in canonical form.
type hiddenAskKey struct{}

// markAskHidden is r marked with the ask its path's {id} names, in canonical form (postgresUUID),
// which projectOfAsk resolved, so Postgres read it as a uuid.
func markAskHidden(r *http.Request) *http.Request {
	id, _ := postgresUUID(r.PathValue("id"))
	return r.WithContext(context.WithValue(r.Context(), hiddenAskKey{}, id))
}

// hidesAsk answers whether ctx carries the mark markAskHidden puts on the ask id names, in any
// spelling Postgres reads as a uuid: whether the request it belongs to writes that ask and its
// caller does not read the ask's project.
func hidesAsk(ctx context.Context, id string) bool {
	hidden, marked := ctx.Value(hiddenAskKey{}).(string)
	if !marked {
		return false
	}
	canonical, ok := postgresUUID(id)
	return ok && canonical == hidden
}
