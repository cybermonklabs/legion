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
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const documentSocketPattern = "/ws/doc/{room}"

const docSocketCredentialRefusal = "the document socket takes a sign-in, a personal token with person, or a broker-issued DPoP token: nothing ran"

func (s *server) documentSocketHandler(socket documentSocket) http.Handler {
	process := ""
	if named, ok := socket.(interface{ ProcessName() string }); ok {
		process = named.ProcessName()
	}
	room := s.holdUntilPrivate("GET "+documentSocketPattern, s.documentSocketViewer, s.writeAuthenticationError,
		s.seenDocumentSocket(planDocumentSocket{documentSocket: socket, server: s}))
	checks := s.whileCallerResolves(s.documentSocketStillResolves, s.documentSocketStillReadsRoom, room)
	caller := s.decideDocumentSocketCaller(s.refuseUnstorableParameters(documentSocketPattern, observeUpgradeAuth(checks)))
	decide := s.decideBrokerToken(trackTransactions(s.socketGate(documentSocketPattern, caller)))
	serve := s.trackBrokerSocketKept(s.timeAuth(decide))
	return accesslog.HandlerOn(documentSocketPattern, nameDocumentSocketProcess(process, serve), s.clock(), s.deps.Logger, s.deps.Shares)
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
		actor: actor, caller: caller, credential: credential, admitted: admissionOf(pageCaller{caller: actor}), handOff: &roomHandOff{done: make(chan struct{})},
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
	if room := r.PathValue("room"); !reader.caller.ReadOnly && canonicalUUID(room) {
		protected, err := managedPlanRoom(ctx, socket.server.deps.Store.Pool, room)
		if err != nil {
			socket.server.writeHandlerError(w, r, err)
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
	return managedPlanDocument(ctx, q, artifact)
}

func (s *server) documentSocketStillReadsRoom(r *http.Request) error {
	reader, judged := r.Context().Value(documentSocketReaderKey{}).(documentSocketReader)
	if !judged || s.deps.Store == nil {
		return errSocketNotAdmitted
	}
	room := r.PathValue("room")
	allowed, err := reader.credential.canReadRoom(r.Context(), s.deps.Store.Pool, room)
	if err != nil {
		s.log().Error("dispatch: read the project of a document socket's room", append([]any{"room", room}, apirefusal.LogFields(err)...)...)
		return err
	}
	if !allowed {
		return errorf(apicode.ArtifactNotFound, "the admitted credential no longer reads the project of document %s", room)
	}
	return nil
}

func observeUpgradeAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		authTimeOf(r.Context()).observe()
		next(w, r.WithContext(context.WithValue(r.Context(), authTimeKey{}, (*authTime)(nil))))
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

func (s *server) refuseDocumentSocketCredential(next http.HandlerFunc) http.HandlerFunc {
	rule := declaredSocket(documentSocketPattern).Caller
	admit := func(w http.ResponseWriter, r *http.Request) {
		var caller resolvedCaller
		if _, presented := ciphertoken.Presented(r); presented {
			actor, human, err := s.optionalActor(r)
			if err != nil {
				s.writeAuthenticationError(w, r, err)
				return
			}
			caller = resolvedCaller{actor: actor, human: human}
		} else {
			page, err := s.pageCallerOf(r)
			if err != nil {
				s.writeAuthenticationError(w, r, err)
				return
			}
			caller = resolvedCaller{actor: page.caller, human: page.human}
		}
		next(w, admitCaller(r, caller))
	}
	broker := s.refuseLimitedToken(socketRoute(documentSocketPattern), admit)
	present := socketRoute(documentSocketPattern)
	present.Read = readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory}
	personal := s.refuseLimitedToken(present, admit)
	return func(w http.ResponseWriter, r *http.Request) {
		kind, _ := s.credentialOf(r)
		switch kind {
		case credentialBrokerToken:
			broker(w, r)
		case credentialPersonalToken:
			personal(w, r)
		case credentialSharedToken, credentialServiceToken:
			s.refuseCaller(w, r, rule)
		default:
			admit(w, r)
		}
	}
}

func (s *server) decideDocumentSocketCaller(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		caller, human, ok := s.admittedCaller(w, r)
		if !ok {
			return
		}
		var socket docs.SocketCaller
		if _, presented := ciphertoken.Presented(r); !presented {
			page := pageCaller{caller: caller, human: human}
			socket = docs.SocketCaller{Actor: page.person(), ReadOnly: caller.Credential.ReadOnly}
		} else {
			recorded, err := s.bearerSessionActor(r, caller, nil)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			socket = docs.SocketCaller{Actor: recorded, ReadOnly: true}
		}
		ctx, err := withDocumentSocketCaller(r.Context(), socket, caller)
		if err != nil {
			s.writeAuthenticationError(w, r, err)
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
