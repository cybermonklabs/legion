package documents

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	apiaccess "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	apiMoveCore "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/apiform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type DocumentSocketReaderKey struct{}

type DocumentSocketReader struct {
	Actor      model.Actor `json:"-" dispatch:"private"`
	caller     docs.SocketCaller
	credential socketProjectCredential
	admitted   admittedCredential
	HandOff    chan time.Time `json:"-" dispatch:"private"`
}

func withDocumentSocketCaller(ctx context.Context, caller docs.SocketCaller, actor model.Actor) (context.Context, error) {
	argument, err := access.CredentialArgument(actor)
	if err != nil {
		return nil, err
	}
	credential := socketProjectCredential(argument)
	return context.WithValue(docs.WithDecidedSocketCaller(ctx, caller, credential.canWriteRoom), DocumentSocketReaderKey{}, DocumentSocketReader{
		Actor: actor, caller: caller, credential: credential, admitted: admissionOf(core.PageCaller{Caller: actor}), HandOff: make(chan time.Time, 1),
	}), nil
}

func RoomReadsFrom(r *http.Request) <-chan time.Time {
	if reader, decided := r.Context().Value(DocumentSocketReaderKey{}).(DocumentSocketReader); decided {
		return reader.HandOff
	}
	return nil
}

type PlanDocumentSocket struct {
	DocumentSocket `json:"-" dispatch:"private"`
	Server         *apiMoveCore.Server `json:"-" dispatch:"private"`
}

func (socket PlanDocumentSocket) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	reader := ctx.Value(DocumentSocketReaderKey{}).(DocumentSocketReader)
	if room := r.PathValue("room"); !reader.caller.ReadOnly && apiform.CanonicalUUID(room) {
		protected, err := managedPlanRoom(ctx, socket.Server.Deps.Store.Pool, room)
		if (&apiaccess.Server{Server: socket.Server}).RefusedBySocketCheck(w, r) {
			return
		}
		if err != nil {
			socket.Server.WriteHandlerError(w, r, err)
			return
		}
		if protected {
			reader.caller.ReadOnly = true
			ctx = docs.WithDecidedSocketCaller(ctx, reader.caller, reader.credential.canWriteRoom)
		}
	}
	socket.DocumentSocket.ServeHTTP(w, r.WithContext(ctx))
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
	return documentkit.ManagedPlanDocument(ctx, q, artifact)
}

func (s *Server) DocumentSocketStillReadsRoom(r *http.Request) error {
	reader, judged := r.Context().Value(DocumentSocketReaderKey{}).(DocumentSocketReader)
	if !judged || s.Deps.Store == nil {
		return errSocketNotAdmitted
	}
	room := r.PathValue("room")
	allowed, err := reader.credential.canReadRoom(r.Context(), s.Deps.Store.Pool, room)
	if err != nil {
		if !store.EndedByClient(r.Context(), err) {
			s.Log().Error("dispatch: read the project of a document socket's room", append([]any{"room", room}, apirefusal.LogFields(err)...)...)
		}
		return err
	}
	if !allowed {
		return core.Errorf(apicode.ArtifactNotFound, "the admitted credential no longer reads the project of document %s", room)
	}
	return nil
}

func NameDocumentSocketProcess(process string, next http.HandlerFunc) http.HandlerFunc {
	if process == "" {
		return next
	}
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(docs.ProcessHeader, process)
		next(w, r)
	}
}

func (s *Server) DecideDocumentSocketCaller(next http.HandlerFunc) http.HandlerFunc {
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
