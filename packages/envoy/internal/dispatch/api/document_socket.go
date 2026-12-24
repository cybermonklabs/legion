package api

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const documentSocketPattern = "/ws/doc/{room}"

const docSocketCredentialRefusal = "the document socket takes a sign-in, or an access token the secrets broker issued under DPoP: nothing ran"

// - the credential rule (refuseDocumentSocketCredential), which reads no room;
// - the parameter check (refuseUnstorableParameters), so no room Postgres refuses as text
func (s *server) documentSocketHandler(socket documentSocket) http.Handler {
	process := ""
	if named, ok := socket.(interface{ ProcessName() string }); ok {
		process = named.ProcessName()
	}
	return accesslog.HandlerOn(documentSocketPattern, nameDocumentSocketProcess(process, s.paceRoomReads(
		s.trackBrokerSocketKept(s.timeAuth(s.decideBrokerToken(s.seedBrokerSocketKept(trackTransactions(
			s.refuseDocumentSocketCredential(s.refuseUnstorableParameters(documentSocketPattern,
				s.decideDocumentSocketCaller(observeUpgradeAuth(s.whileCallerResolves(s.documentSocketStillResolves, s.documentSocketStillReadsRoom,
					s.holdUntilPrivate("GET "+documentSocketPattern, s.documentSocketViewer, s.writeHandlerError,
						s.seenDocumentSocket(socket)))))))))))))), s.clock(), s.deps.Logger)
}

type documentSocketReaderKey struct{}

func withDocumentSocketCaller(ctx context.Context, caller docs.SocketCaller, reader model.Actor) context.Context {
	return context.WithValue(docs.WithSocketCaller(ctx, caller), documentSocketReaderKey{}, reader)
}

// - Any other request was admitted by its sign-in (refuseDocumentSocketCredential), which is
func (s *server) documentSocketStillResolves(r *http.Request) error {
	if _, presented := ciphertoken.Presented(r); !presented {
		_, err := s.signInLogin(r)
		return err
	}
	return s.brokerTokenCheck(r)
}

func (s *server) documentSocketStillReadsRoom(r *http.Request) error {
	if _, presented := ciphertoken.Presented(r); !presented {
		return s.signInStillReadsRoom(r)
	}
	reader, judged := r.Context().Value(documentSocketReaderKey{}).(model.Actor)
	if !judged {
		return errorf(apicode.ArtifactNotFound, "the token's socket of document %s has no caller its upgrade decided", r.PathValue("room"))
	}
	if !s.roomReadBy(r, reader) {
		return errorf(apicode.ArtifactNotFound, "the token's session %s no longer reads the project of document %s", reader.ID, r.PathValue("room"))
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

// refuseDocumentSocketCredential is the document socket's credential rule. It admits two
//
//	answered as on GET /ws/live (refuseLimitedToken). Mounted on every request, the gate would
func (s *server) refuseDocumentSocketCredential(next http.HandlerFunc) http.HandlerFunc {
	token := s.refuseLimitedToken(documentSocketRoute, apiRoute{}, func(w http.ResponseWriter, r *http.Request) {
		if s.requireAuthenticated(w, r) {
			next(w, r)
		}
	})
	return func(w http.ResponseWriter, r *http.Request) {
		if _, presented := ciphertoken.Presented(r); presented {
			token(w, r)
			return
		}
		_, bearer := auth.BearerToken(r)
		timed := authTimeOf(r.Context())
		timed.start()
		timed.name(credentialSignIn, s.deps.Identity, r)
		login, err := s.signInLogin(r)
		timed.stop()
		if err != nil {
			if bearer {
				writeError(w, r, apicode.DocSocketCredentialRefused, docSocketCredentialRefusal)
				return
			}
			s.writeAuthenticationError(w, r, err)
			return
		}
		accesslog.Note(r.Context(), accesslog.KindUser, login)
		next(w, r.WithContext(withDocumentSocketCaller(r.Context(), docs.PersonCaller(login), model.BrowserActor(login))))
	}
}

// token passes through with the sign-in's caller refuseDocumentSocketCredential handed on.
func (s *server) decideDocumentSocketCaller(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, presented := ciphertoken.Presented(r); !presented {
			next(w, r)
			return
		}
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
		next(w, r.WithContext(withDocumentSocketCaller(r.Context(), docs.SocketCaller{Actor: recorded}, caller)))
	}
}
