package api

import (
	"context"
	"net/http"
	"time"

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

func (s *server) documentSocketHandler(socket documentSocket) http.Handler {
	process := ""
	if named, ok := socket.(interface{ ProcessName() string }); ok {
		process = named.ProcessName()
	}
<<<<<<< 05a4f6ee
	room := func(w http.ResponseWriter, r *http.Request) {
		r, _, _, err := s.documentSocketViewer(r)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		s.seenDocumentSocket(socket)(w, r)
	}
	checks := recordSocketAdmission(s.whileCallerResolves(s.documentSocketStillResolves, s.documentSocketStillReadsRoom, room))
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	room := s.holdUntilPrivate("GET "+documentSocketPattern, s.documentSocketViewer, s.writeHandlerError,
		s.seenDocumentSocket(socket))
	checks := recordSocketAdmission(s.whileCallerResolves(s.documentSocketStillResolves, s.documentSocketStillReadsRoom, room))
=======
	room := s.holdUntilPrivate("GET "+documentSocketPattern, s.documentSocketViewer, s.writeAuthenticationError,
		s.seenDocumentSocket(socket))
	checks := s.whileCallerResolves(s.documentSocketStillResolves, s.documentSocketStillReadsRoom, room)
>>>>>>> origin/legion/i19-e812
	caller := s.decideDocumentSocketCaller(s.refuseUnstorableParameters(documentSocketPattern, observeUpgradeAuth(checks)))
	decide := s.decideBrokerToken(s.trackTransactions(s.refuseDocumentSocketCredential(caller)))
	serve := s.trackBrokerSocketKept(s.timeAuth(decide))
	return accesslog.HandlerOn(documentSocketPattern, nameDocumentSocketProcess(process, serve), s.clock(), s.deps.Logger, s.deps.Shares)
}

type documentSocketReaderKey struct{}

type documentSocketReader struct {
	actor      model.Actor
	credential socketProjectCredential
<<<<<<< 05a4f6ee
	privacy    *documentSocketPrivacy
||||||| d853902591c6066fe414bd7f2036c97f2a665487
=======
	admitted   admittedCredential
	handOff    *roomHandOff
}

type roomHandOff struct {
	done chan struct{}
	at   time.Time
>>>>>>> origin/legion/i19-e812
}

func withDocumentSocketCaller(ctx context.Context, caller docs.SocketCaller, actor model.Actor) (context.Context, error) {
	argument, err := access.CredentialArgument(actor)
	if err != nil {
		return nil, err
	}
	credential := socketProjectCredential(argument)
	return context.WithValue(docs.WithDecidedSocketCaller(ctx, caller, credential.canReadRoom), documentSocketReaderKey{}, documentSocketReader{
<<<<<<< 05a4f6ee
		actor: actor, credential: credential, privacy: &documentSocketPrivacy{},
||||||| d853902591c6066fe414bd7f2036c97f2a665487
		actor: actor, credential: credential,
=======
		actor: actor, credential: credential, admitted: admissionOf(pageCaller{caller: actor}), handOff: &roomHandOff{done: make(chan struct{})},
>>>>>>> origin/legion/i19-e812
	}), nil
}

func roomReadsFrom(r *http.Request) *roomHandOff {
	if reader, decided := r.Context().Value(documentSocketReaderKey{}).(documentSocketReader); decided {
		return reader.handOff
	}
	return nil
}

func (s *server) documentSocketStillReadsRoom(r *http.Request) error {
	reader, judged := r.Context().Value(documentSocketReaderKey{}).(documentSocketReader)
	if !judged || s.deps.System == nil {
		return errSocketNotAdmitted
	}
	room := r.PathValue("room")
	allowed, err := reader.credential.canReadRoom(r.Context(), s.deps.System.Pool, room)
	if err != nil {
		s.log().Error("dispatch: read the protected row of a document socket's room", "room", room, "error", err)
		return err
	}
	if !allowed {
		return errorf(apicode.ArtifactNotFound, "document not found")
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
			recorded, err := s.bearerSessionActor(r, caller, nil)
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
	if socketProjectAccessError != nil {
		return false, socketProjectAccessError
	}
	var allowed bool
	err := q.QueryRow(ctx, socketProjectAccessSQL, room, []byte(credential)).Scan(&allowed)
	return allowed, err
}

var socketProjectAccessSQL, socketProjectAccessError = documentSocketAccessSQL()

func documentSocketAccessSQL() (string, error) {
	predicate, err := store.RowSecurityPredicate(store.RowSecurityClasses, "artifacts", "a", store.RowSecurityViewer{
		Projects: `array(select jsonb_array_elements_text(current_viewer.arg->'sees'))`,
		Open:     access.ViewerFlag("current_viewer.arg", "open"),
		Parties:  `array_remove(array['person:' || (current_viewer.arg->>'person')], null)::text[]`,
	})
	if err != nil {
		return "", err
	}
	return `with current_viewer as materialized (select ` + access.ResolveArgumentSQL("$2") + ` as arg)
		select exists (select from public.artifacts a cross join current_viewer where a.id = $1 and ` + predicate + `)`, nil
}
