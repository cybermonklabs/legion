package api

// refused, and who the connection is. The document service takes the caller and save-time check
// the API decided (docs.WithDecidedSocketCaller) and reads no credential of its own, since proof
// of a broker-issued token is spent once it has been read. The service can make a sign-in or an
// eligible personal bearer writable. Broker-token sessions always join read-only.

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

const documentSocketPattern = "/ws/doc/{room}"

const docSocketCredentialRefusal = "the document socket takes a sign-in, a personal token with person, or a broker-issued DPoP token: nothing ran"

//   - the admitted caller (decideDocumentSocketCaller), which resolves the selected credential
//     before validating the room parameters;
func (s *server) documentSocketHandler(socket documentSocket) http.Handler {
	process := ""
	if named, ok := socket.(interface{ ProcessName() string }); ok {
		process = named.ProcessName()
	}
	room := s.holdUntilPrivate("GET "+documentSocketPattern, s.documentSocketViewer, s.writeHandlerError,
		s.seenDocumentSocket(socket))
	checks := recordSocketAdmission(s.whileCallerResolves(s.documentSocketStillResolves, s.documentSocketStillReadsRoom, room))
	caller := s.decideDocumentSocketCaller(s.refuseUnstorableParameters(documentSocketPattern, observeUpgradeAuth(checks)))
	decide := s.decideBrokerToken(s.seedBrokerSocketKept(trackTransactions(s.refuseDocumentSocketCredential(caller))))
	serve := s.paceRoomReads(s.trackBrokerSocketKept(s.timeAuth(decide)))
	return accesslog.HandlerOn(documentSocketPattern, nameDocumentSocketProcess(process, serve), s.clock(), s.deps.Logger)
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

// documentSocketStillReadsRoom checks the admitted caller's current viewer independently of
// credential checks. The copy of the request has no viewer from the upgrade's sight gate.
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
// presented. A broker token uses the live socket's refusal table. A personal token is held to a
// read of the present, so it can join read-only but cannot carry a cut.
func (s *server) refuseDocumentSocketCredential(next http.HandlerFunc) http.HandlerFunc {
	broker := s.refuseLimitedToken(documentSocketRoute, apiRoute{}, next)
	personal := s.refuseLimitedToken(documentSocketRoute, apiRoute{routeRow: routeRow{
		Read: readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	}}, next)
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

// decideDocumentSocketCaller resolves the upgrade as the API does, without falling back to
// a cookie for any nonblank Authorization header.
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
			noted := r
			if caller.Owner == nil || *caller.Owner == "" {
				noted = r.WithContext(accesslog.Detached(r.Context()))
			}
			recorded, err := bearerSessionActor(noted, caller, nil)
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

// socketProjectCredential is the selected credential's facts, encoded once during upgrade.
// Both the periodic read and the append transaction resolve current access from these facts.
type socketProjectCredential []byte

func (credential socketProjectCredential) canReadRoom(ctx context.Context, q store.Queryer, room string) (bool, error) {
	var allowed bool
	err := q.QueryRow(ctx, socketProjectAccessSQL, room, []byte(credential)).Scan(&allowed)
	return allowed, err
}

// Read the artifact's project and the selected credential's current visibility in one
// statement, including the upgrade's refusal of restricted members.
var socketProjectAccessSQL = `
	with current_viewer as materialized (select ` + access.ResolveArgumentSQL("$2") + ` as arg)
	select ` + access.ViewerFlag("current_viewer.arg", "open") + ` and
		(a.project_key is null or ` + access.ProjectClause("a.project_key", "current_viewer.arg") + `)
	from public.artifacts a cross join current_viewer
	where a.id = $1`
