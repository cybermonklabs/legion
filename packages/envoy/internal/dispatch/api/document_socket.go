package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *server) documentSocketHandler(socket documentSocket) http.Handler {
	process := ""
	if named, ok := socket.(interface{ ProcessName() string }); ok {
		process = named.ProcessName()
	}
	room := s.holdUntilPrivate("GET "+core.DocumentSocketPattern, s.documentSocketViewer, s.WriteAuthenticationError,
		s.seenDocumentSocket(planDocumentSocket{documentSocket: socket, server: s}))
	checks := s.whileCallerResolves(s.documentSocketStillResolves, s.documentSocketStillReadsRoom, room)
	caller := s.decideDocumentSocketCaller(s.refuseUnstorableParameters(core.DocumentSocketPattern, observeUpgradeAuth(checks)))
	decide := s.decideBrokerToken(trackTransactions(s.socketGate(core.DocumentSocketPattern, caller)))
	serve := s.trackBrokerSocketKept(s.timeAuth(decide))
	return NameCaller(accesslog.HandlerOn(core.DocumentSocketPattern, nameDocumentSocketProcess(process, serve), s.Clock(), s.Deps.Logger, s.Deps.Shares))
}

type documentSocketReaderKey struct{}

type documentSocketReader struct {
	actor      model.Actor
	caller     docs.SocketCaller
	credential socketProjectCredential
	admitted   admittedCredential
	handOff    *roomHandOff
}

type roomHandOff struct {
	done chan struct{}
	at   time.Time
}

func withDocumentSocketCaller(ctx context.Context, caller docs.SocketCaller, actor model.Actor) (context.Context, error) {
	argument, err := access.CredentialArgument(actor)
	if err != nil {
		return nil, err
	}
	credential := socketProjectCredential(argument)
	return context.WithValue(docs.WithDecidedSocketCaller(ctx, caller, credential.canWriteRoom), documentSocketReaderKey{}, documentSocketReader{
		actor: actor, caller: caller, credential: credential, admitted: admissionOf(core.PageCaller{Caller: actor}), handOff: &roomHandOff{done: make(chan struct{})},
	}), nil
}

func roomReadsFrom(r *http.Request) *roomHandOff {
	if reader, decided := r.Context().Value(documentSocketReaderKey{}).(documentSocketReader); decided {
		return reader.handOff
	}
	return nil
}

type planDocumentSocket struct {
	documentSocket
	server *server
}

func (socket planDocumentSocket) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	reader := ctx.Value(documentSocketReaderKey{}).(documentSocketReader)
	if room := r.PathValue("room"); !reader.caller.ReadOnly && apiform.CanonicalUUID(room) {
		protected, err := managedPlanRoom(ctx, socket.server.Deps.Store.Pool, room)
		if err != nil {
			socket.server.WriteHandlerError(w, r, err)
			return
		}
		if protected {
			reader.caller.ReadOnly = true
			ctx = docs.WithDecidedSocketCaller(ctx, reader.caller, reader.credential.canWriteRoom)
		}
	}
	socket.documentSocket.ServeHTTP(w, r.WithContext(ctx))
}

func managedPlanRoom(ctx context.Context, q store.Queryer, room string) (bool, error) {
	artifact, err := docs.ScanArtifact(q.QueryRow(ctx, `
		select `+docs.ArtifactColumns+` from artifacts`+docs.ArtifactDeletionJoin+` where id = $1
	`, room))
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return core.ManagedPlanDocument(ctx, q, artifact)
}

func (s *server) documentSocketStillReadsRoom(r *http.Request) error {
	reader, judged := r.Context().Value(documentSocketReaderKey{}).(documentSocketReader)
	if !judged || s.Deps.Store == nil {
		return errSocketNotAdmitted
	}
	room := r.PathValue("room")
	allowed, err := reader.credential.canReadRoom(r.Context(), s.Deps.Store.Pool, room)
	if err != nil {
		s.Log().Error("dispatch: read the project of a document socket's room", append([]any{"room", room}, apirefusal.LogFields(err)...)...)
		return err
	}
	if !allowed {
		return core.Errorf(apicode.ArtifactNotFound, "the admitted credential no longer reads the project of document %s", room)
	}
	return nil
}

func observeUpgradeAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		core.AuthTimeOf(r.Context()).Observe()
		next(w, r.WithContext(context.WithValue(r.Context(), core.AuthTimeKey{}, (*core.AuthTime)(nil))))
	}
}

func nameDocumentSocketProcess(process string, next http.HandlerFunc) http.HandlerFunc {
	if process == "" {
		return next
	}
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(docs.ProcessHeader, process)
		next(w, r)
	}
}

func (s *server) decideDocumentSocketCaller(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		caller, human, ok := s.AdmittedCaller(w, r)
		if !ok {
			return
		}
		var socket docs.SocketCaller
		if _, presented := ciphertoken.Presented(r); !presented {
			page := core.PageCaller{Caller: caller, Human: human}
			socket = docs.SocketCaller{Actor: page.Person(), ReadOnly: caller.Credential.ReadOnly}
		} else {
			recorded, err := s.BearerSessionActor(r, caller, nil)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			socket = docs.SocketCaller{Actor: recorded, ReadOnly: true}
		}
		ctx, err := withDocumentSocketCaller(r.Context(), socket, caller)
		if err != nil {
			s.WriteAuthenticationError(w, r, err)
			return
		}
		next(w, r.WithContext(ctx))
	}
}

type socketProjectCredential []byte

func (credential socketProjectCredential) canReadRoom(ctx context.Context, q store.Queryer, room string) (bool, error) {
	var allowed bool
	err := q.QueryRow(ctx, socketProjectAccessSQL, room, []byte(credential)).Scan(&allowed)
	return allowed, err
}

func (credential socketProjectCredential) canWriteRoom(ctx context.Context, q store.Queryer, room string) (bool, error) {
	readable, err := credential.canReadRoom(ctx, q, room)
	if err != nil || !readable {
		return false, err
	}
	protected, err := managedPlanRoom(ctx, q, room)
	return !protected && err == nil, err
}

var socketProjectAccessSQL = `
	with current_viewer as materialized (select ` + access.ResolveArgumentSQL("$2") + ` as arg)
	select ` + access.ViewerFlag("current_viewer.arg", "open") + ` and
		(a.project_key is null or ` + access.ProjectClause("a.project_key", "current_viewer.arg") + `)
	from public.artifacts a cross join current_viewer
	where a.id = $1`
