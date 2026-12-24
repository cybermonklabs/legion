package api

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const docSocketCredentialRefusal = "the document socket takes a sign-in, a personal token with person, or a broker-issued DPoP token: nothing ran"

func (s *server) documentSocketHandler(socket documentSocket) http.Handler {
	process := ""
	if named, ok := socket.(interface{ ProcessName() string }); ok {
		process = named.ProcessName()
	}
	pattern := documentSocketPath.Pattern()
	room := s.holdUntilPrivate("GET "+pattern, s.documentSocketViewer, s.writeHandlerError,
		s.seenDocumentSocket(socket))
	checks := recordSocketAdmission(s.whileCallerResolves(s.documentSocketStillResolves, s.documentSocketStillReadsRoom, room))
	caller := s.decideDocumentSocketCaller(s.refuseUnstorableParameters(pattern, observeUpgradeAuth(checks)))
	decide := s.decideBrokerToken(s.seedBrokerSocketKept(trackTransactions(s.refuseDocumentSocketCredential(caller))))
	serve := s.paceRoomReads(s.trackBrokerSocketKept(s.timeAuth(decide)))
	return accesslog.HandlerOn(pattern, nameDocumentSocketProcess(process, serve), s.clock(), s.deps.Logger, s.deps.Shares)
}

type documentSocketReaderKey struct{}

type documentSocketReader struct {
	actor      model.Actor
	credential socketProjectCredential
}

func withDocumentSocketCaller(ctx context.Context, caller docs.SocketCaller, actor model.Actor) (context.Context, error) {
	argument, err := access.CredentialArgument(actor)
	if err != nil {
		return nil, err
	}
	credential := socketProjectCredential(argument)
	return context.WithValue(docs.WithDecidedSocketCaller(ctx, caller, credential.canReadRoom), documentSocketReaderKey{}, documentSocketReader{
		actor: actor, credential: credential,
	}), nil
}

func (s *server) documentSocketStillReadsRoom(r *http.Request) error {
	reader, judged := r.Context().Value(documentSocketReaderKey{}).(documentSocketReader)
	if !judged || s.deps.Store == nil {
		return errSocketNotAdmitted
	}
	room := r.PathValue("room")
	allowed, err := reader.credential.canReadRoom(r.Context(), s.deps.Store.Pool, room)
	if err != nil {
		s.log().Error("dispatch: read the project of a document socket's room", "room", room, "error", err)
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

// refuseDocumentSocketCredential applies the limited-token gate for the credential the upgrade
// presents. A broker-issued token passes the socket's route (socketRoute), so each limited broker
// token is answered as on GET /ws/live: the route refuses every cut, classes nothing as a read and
// states neither ResultsScope nor ApproveOnly, so a token that carries a cut, an uncut read-only
// token, a results-only token and an approve-only token are each refused before the upgrade. A
// personal token passes that route as a read of the present, so an otherwise eligible read-only
// personal token joins read-only and one that carries a cut is still refused.
func (s *server) refuseDocumentSocketCredential(next http.HandlerFunc) http.HandlerFunc {
	broker := s.refuseLimitedToken(socketRoute(documentSocketPath.Pattern()), next)
	present := socketRoute(documentSocketPath.Pattern())
	present.Read = readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory}
	personal := s.refuseLimitedToken(present, next)
	return func(w http.ResponseWriter, r *http.Request) {
		kind, _ := s.credentialOf(r)
		switch kind {
		case credentialBrokerToken:
			broker(w, r)
		case credentialPersonalToken:
			personal(w, r)
		case credentialSharedToken, credentialServiceToken:
			writeError(w, r, apicode.DocSocketCredentialRefused, docSocketCredentialRefusal)
		default:
			next(w, r)
		}
	}
}

func (s *server) decideDocumentSocketCaller(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var socket docs.SocketCaller
		var reader model.Actor
		if _, presented := ciphertoken.Presented(r); !presented {
			page, err := s.pageCallerOf(r)
			if err != nil {
				s.writeAuthenticationError(w, r, err)
				return
			}
			socket = docs.SocketCaller{Actor: page.person(), ReadOnly: page.caller.Credential.ReadOnly}
			reader = page.caller
		} else {
			caller, _, err := s.optionalActor(r)
			if err != nil {
				s.writeAuthenticationError(w, r, err)
				return
			}
			recorded, err := bearerSessionActor(r, caller, nil)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			socket = docs.SocketCaller{Actor: recorded, ReadOnly: true}
			reader = caller
		}
		ctx, err := withDocumentSocketCaller(r.Context(), socket, reader)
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

var socketProjectAccessSQL = `
	with current_viewer as materialized (select ` + access.ResolveArgumentSQL("$2") + ` as arg)
	select ` + access.ViewerFlag("current_viewer.arg", "open") + ` and
		(a.project_key is null or ` + access.ProjectClause("a.project_key", "current_viewer.arg") + `)
	from public.artifacts a cross join current_viewer
	where a.id = $1`
