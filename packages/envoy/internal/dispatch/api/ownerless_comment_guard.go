package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) refuseOwnerlessComment(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if route.IDs == nil || route.IDs.Kind != "comment" {
		return handler
	}
	return func(w http.ResponseWriter, r *http.Request) {
		r, _, _, err := s.requestViewerOf(r)
		if err != nil {
			s.writeAuthenticationError(w, r, err)
			return
		}
		var q queryer
		if s.deps.Store != nil {
			q = s.deps.Store.Pool
		}
		if refusal := s.ownerlessRefusal(r.Context(), q, r.PathValue("id")); refusal != nil {
			s.writeHandlerError(w, r, refusal)
			return
		}
		handler(w, r)
	}
}

func (s *server) refuseOwnerlessCommentAfterDecoder(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if !writesAComment(route) {
		return handler
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if err := s.ownerlessRefusalAfterBody(r, r.PathValue("id")); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		handler(w, r)
	}
}

func (s *server) checkOwnerlessCommentAtBodyRead(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if !writesAComment(route) {
		return handler
	}
	return func(w http.ResponseWriter, r *http.Request) {
		check := &commentBodyCheck{server: s, id: r.PathValue("id")}
		handler(w, r.WithContext(context.WithValue(r.Context(), commentBodyCheckKey{}, check)))
	}
}

func writesAComment(route apiRoute) bool {
	return route.IDs != nil && route.IDs.Kind == "comment" && route.Method != http.MethodGet
}

func (*server) ownerlessRefusal(ctx context.Context, q queryer, requested string) error {
	id, ok := postgresUUID(requested)
	if !ok {
		return nil
	}
	var ownerless bool
	err := q.QueryRow(ctx,
		`select `+model.OwnerlessCommentSQL("c")+` from public.comments c where c.id = $1`, id).Scan(&ownerless)
	switch {
	case errors.Is(err, pgx.ErrNoRows), err == nil && !ownerless:
		return nil
	case err != nil:
		return fmt.Errorf("read the owner of comment %s: %w", id, err)
	}
	return ownerlessCommentRefusal(id)
}

func ownerlessCommentRefusal(id string) error {
	return errorf(apicode.ThreadForbidden, "comment %s has no issue and no document, and no route of this server answers such a comment", id)
}

const laterPostDescription = "A session that takes or answers a direct post which a later server wrote gets 503 RECOVERY_UNREADABLE and the connection closes: send the request again."

<<<<<<< bf1ed2d0ce6f7f199dac6c9d784e3fe325dee2be
func (s *server) refuseMissingMessage(w http.ResponseWriter, r *http.Request, q queryer, missing error) {
	later, err := namesLaterPost(r.Context(), q, r.PathValue("id"))
	switch {
	case err != nil:
		s.writeHandlerError(w, r, err)
	case later:
		s.sendOnToTheLaterBuild(w, r)
	default:
		s.writeHandlerError(w, r, missing)
=======
var laterPostRoutes = []string{
	http.MethodPost + " /api/v1/messages/{id}/reply",
	http.MethodPost + " /api/v1/messages/{id}/deliveries/{attempt}/accept",
	http.MethodPost + " /api/v2/messages/{id}/replies",
	http.MethodPut + " /api/v2/messages/{id}/deliveries/{attempt}/state",
}

var errLaterPost = errorf(apicode.RecoveryUnreadable,
	"this server does not read this post: send the request again, and a server that reads it can answer")

func missingMessageRefusal(ctx context.Context, q queryer, id string, missing error) (refusal, err error) {
	later, err := namesLaterPost(ctx, q, id)
	if err != nil {
		return nil, err
>>>>>>> 3388dfdde7b96ac485f991393d5cef7ceac19159
	}
	if later {
		return errLaterPost, nil
	}
	return missing, nil
}

func (s *server) refuseMissingMessage(w http.ResponseWriter, r *http.Request, q queryer, missing error) {
	refusal, err := missingMessageRefusal(r.Context(), q, r.PathValue("id"), missing)
	if err == nil {
		err = refusal
	}
	s.writeMissingMessage(w, r, err)
}

func (s *server) writeMissingMessage(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, errLaterPost) {
		w.Header().Set("Connection", "close")
	}
	s.writeHandlerError(w, r, err)
}

func namesLaterPost(ctx context.Context, q queryer, requested string) (bool, error) {
	id, ok := postgresUUID(requested)
	if !ok {
		return false, nil
	}
	var later bool
	if err := q.QueryRow(ctx, `
		select exists (select 1 from public.comments c where c.id = $1 and `+model.OwnerlessCommentSQL("c")+`)
		   and not exists (select 1 from public.messages m where m.id = $1)
	`, id).Scan(&later); err != nil {
		return false, fmt.Errorf("read whether %s is a post of a later build: %w", id, err)
	}
	return later, nil
}

func (s *server) actsAsSession(r *http.Request, supplied *model.Actor) bool {
	caller, human, ok := admittedCallerOf(r)
	if !ok || human {
		return false
	}
	_, err := s.bearerSessionActor(r, caller, supplied)
	return err == nil
}

func (s *server) ownerlessRefusalAfterBody(r *http.Request, requested string) error {
	ctx, cancel := s.clock().WithTimeout(context.WithoutCancel(r.Context()), keyedBookkeeping)
	defer cancel()
	var q queryer
	if s.deps.Store != nil {
		q = s.deps.Store.Pool
	}
	return s.ownerlessRefusal(ctx, q, requested)
}

type commentBodyCheckKey struct{}

type commentBodyCheck struct {
	server  *server
	id      string
	checked bool
}

func checkCommentAfterBody(r *http.Request) error {
	check, _ := r.Context().Value(commentBodyCheckKey{}).(*commentBodyCheck)
	if check == nil || check.checked {
		return nil
	}
	if err := check.server.ownerlessRefusalAfterBody(r, check.id); err != nil {
		return err
	}
	check.checked = true
	return nil
}

func (s *server) answerMessageIDAsMissing(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if route.IDs == nil || route.IDs.Kind != "comment" {
		return handler
	}
	return func(w http.ResponseWriter, r *http.Request) {
		requested := r.PathValue("id")
		id, ok := postgresUUID(requested)
		if !ok {
			handler(w, r)
			return
		}
		ctx, cancel := s.clock().WithTimeout(context.WithoutCancel(r.Context()), keyedBookkeeping)
		defer cancel()
		var ownerless *bool
		var message bool
		if err := s.deps.Store.Pool.QueryRow(ctx, `
			select (select `+model.OwnerlessCommentSQL("c")+` from public.comments c where c.id = $1),
			       exists (select 1 from public.messages m where m.id = $1)
		`, id).Scan(&ownerless, &message); err != nil {
			s.writeHandlerError(w, r, fmt.Errorf("read comment %s and the message of its id: %w", id, err))
			return
		}
		switch {
		case ownerless != nil && *ownerless:
			dropKeyedAnswer(r.Context())
			s.writeHandlerError(w, r, ownerlessCommentRefusal(id))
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
	answer := &heldAnswer{header: w.Header().Clone()}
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
	header http.Header
	status int
	body   bytes.Buffer
}

func (a *heldAnswer) Header() http.Header { return a.header }

func (a *heldAnswer) WriteHeader(status int) {
	if a.status == 0 {
		a.status = status
	}
}

func (a *heldAnswer) Write(p []byte) (int, error) {
	a.WriteHeader(http.StatusOK)
	return a.body.Write(p)
}
