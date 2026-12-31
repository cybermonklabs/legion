package api

import (
	"bytes"
	"context"
	"crypto/rand"

	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) refuseOwnerlessComment(route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if route.IDs == nil || route.IDs.Kind != "comment" {
		return handler
	}
	return func(w http.ResponseWriter, r *http.Request) {
		r, _, _, err := s.RequestViewerOf(r)
		if err != nil {
			s.WriteAuthenticationError(w, r, err)
			return
		}
		if refusal := s.OwnerlessRefusal(r.Context(), s.Database(), r.PathValue("id")); refusal != nil {
			s.WriteHandlerError(w, r, refusal)
			return
		}
		handler(w, r)
	}
}

func (s *server) refuseOwnerlessCommentAfterDecoder(route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if !writesAComment(route) {
		return handler
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if err := s.OwnerlessRefusalAfterBody(r, r.PathValue("id")); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		handler(w, r)
	}
}

func (s *server) checkOwnerlessCommentAtBodyRead(route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if !writesAComment(route) {
		return handler
	}
	return func(w http.ResponseWriter, r *http.Request) {
		check := &core.CommentBodyCheck{Server: s.Server, Id: r.PathValue("id")}
		handler(w, r.WithContext(context.WithValue(r.Context(), core.CommentBodyCheckKey{}, check)))
	}
}

func writesAComment(route core.ApiRoute) bool {
	return route.IDs != nil && route.IDs.Kind == "comment" && route.Method != http.MethodGet
}

const laterPostDescription = "A session that takes or answers a direct post which a later server wrote gets 503 RECOVERY_UNREADABLE and the connection closes: send the request again."

func (s *server) actsAsSession(r *http.Request, supplied *model.Actor) bool {
	caller, human, ok := core.AdmittedCallerOf(r)
	if !ok || human {
		return false
	}
	_, noted, err := s.ResolveBearerSession(r, caller, supplied)
	if err != nil {
		return false
	}
	core.NoteActorSession(r, noted, supplied)
	return true
}

func (s *server) answerMessageIDAsMissing(route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if route.IDs == nil || route.IDs.Kind != "comment" {
		return handler
	}
	return func(w http.ResponseWriter, r *http.Request) {
		requested := r.PathValue("id")
		id, ok := access.CanonicalID(requested)
		if !ok {
			handler(w, r)
			return
		}
		ctx, cancel := s.Clock().WithTimeout(context.WithoutCancel(r.Context()), core.KeyedBookkeeping)
		defer cancel()
		var ownerless *bool
		var message bool
		if err := s.Deps.Store.Pool.QueryRow(ctx, `
			select (select `+model.OwnerlessCommentSQL("c")+` from public.comments c where c.id = $1),
			       exists (select 1 from public.messages m where m.id = $1)
		`, id).Scan(&ownerless, &message); err != nil {
			s.WriteHandlerError(w, r, fmt.Errorf("read comment %s and the message of its id: %w", id, err))
			return
		}
		switch {
		case ownerless != nil && *ownerless:
			dropKeyedAnswer(r.Context())
			s.WriteHandlerError(w, r, core.OwnerlessCommentRefusal(id))
		case ownerless == nil && message:
			answerAsUnheldID(w, r, requested, handler)
		default:
			handler(w, r)
		}
	}
}

func answerAsUnheldID(w http.ResponseWriter, r *http.Request, requested string, handler http.HandlerFunc) {
	unheld := unheldIDLike(requested)
	missing := r.Clone(r.Context())
	missing.SetPathValue("id", unheld)
	answer := &heldAnswer{outer: w, header: w.Header().Clone()}
	handler(answer, missing)
	header := w.Header()
	clear(header)
	for name, values := range answer.header {
		for index, value := range values {
			values[index] = strings.ReplaceAll(value, unheld, requested)
		}
		header[name] = values
	}
	body := bytes.ReplaceAll(answer.body.Bytes(), []byte(unheld), []byte(requested))
	if header.Get("Content-Length") != "" {
		header.Set("Content-Length", strconv.Itoa(len(body)))
	}
	if answer.status == 0 {
		answer.status = http.StatusOK
	}
	if answer.refusal != "" {
		accesslog.NoteRefusal(w, answer.refusal)
	}
	w.WriteHeader(answer.status)
	_, _ = w.Write(body)
}

func unheldIDLike(requested string) string {
	var random [32]byte
	_, _ = rand.Read(random[:])
	const digits = "0123456789abcdef"
	unheld := []byte(requested)
	next := 0
	for index, c := range unheld {
		switch {
		case '0' <= c && c <= '9' || 'a' <= c && c <= 'f':
			unheld[index] = digits[random[next]%16]
			next++
		case 'A' <= c && c <= 'F':
			unheld[index] = strings.ToUpper(string(digits[random[next]%16]))[0]
			next++
		}
	}
	return string(unheld)
}

type heldAnswer struct {
	outer   http.ResponseWriter
	header  http.Header
	status  int
	body    bytes.Buffer
	refusal string
}

// HoldRefusal keeps the name of the refusal the handler wrote, so that it implements
// accesslog.RefusalHolder: answerAsUnheldID names it on the request's line once the answer goes out.
func (a *heldAnswer) HoldRefusal(name string) { a.refusal = name }

func (a *heldAnswer) Header() http.Header { return a.header }

func (a *heldAnswer) Unwrap() http.ResponseWriter { return a.outer }

func (a *heldAnswer) WriteHeader(status int) {
	if a.status == 0 {
		a.status = status
	}
}

func (a *heldAnswer) Write(p []byte) (int, error) {
	a.WriteHeader(http.StatusOK)
	return a.body.Write(p)
}
