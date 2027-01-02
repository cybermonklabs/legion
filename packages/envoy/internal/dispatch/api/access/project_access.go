package access

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type projectAccessInput struct {
	Owner           *string `json:"owner,omitempty" description:"The email of the full member, signed in, to give the project to."`
	Visibility      *string `json:"visibility,omitempty" enum:"public,private" description:"public: every full member sees the project. private: its owner and the people its list names alone see it."`
	AddDaemonPerson *string `json:"add_daemon_person,omitempty" description:"With visibility private alone: the email of the person for whom the project's Legion daemon signs in, as 409 DAEMON_PERSON_NOT_LISTED names them. The same write then adds them to the list. It adds nobody else, and nobody who sees the private project already."`
}

type projectAccessRefusedBody struct {
	Code                       string `json:"code"`
	Error                      string `json:"error"`
	Person                     string `json:"person,omitempty" description:"With DAEMON_PERSON_NOT_LISTED: the email of the person for whom the project's Legion daemon signs in, which add_daemon_person takes."`
	SessionDatabaseUnconfirmed bool   `json:"session_database_unconfirmed,omitempty" description:"With PRIVATE_LIST_BEHIND: true where the project's session database has not confirmed the switch either."`
}

const sessionDatabaseWait = 20 * time.Second

func (s *Server) getProjectAccess(w http.ResponseWriter, r *http.Request) {
	_, viewer, ok := s.ActingViewer(w, r)
	if !ok {
		return
	}
	answer, err := s.accessRecord(r, viewer)
	if err != nil {
		s.writeAccessError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) accessRecord(r *http.Request, viewer model.Viewer) (model.ProjectAccess, error) {
	key, reads := r.PathValue("key"), viewer
	if s.AdminReaches(r, viewer, key) {
		reads = *model.ServerViewer
	}
	pool, err := s.ReadyPool()
	if err != nil {
		return model.ProjectAccess{}, err
	}
	record, err := access.ReadProject(r.Context(), pool, key, access.VisibilityArgument(reads))
	if err == nil && viewer.Restricted {
		record = limitedAccessRecord(record, viewer.Person)
	}
	return record, err
}

func limitedAccessRecord(record model.ProjectAccess, person string) model.ProjectAccess {
	person, owner := model.CanonicalLogin(person), model.CanonicalLogin(record.Owner)
	people := slices.DeleteFunc(record.People, func(email string) bool {
		login := model.CanonicalLogin(email)
		return login != person && login != owner
	})
	if people == nil {
		people = []string{}
	}
	return model.ProjectAccess{
		Project:       record.Project,
		Owner:         record.Owner,
		Visibility:    record.Visibility,
		People:        people,
		Groups:        []string{},
		NotSignedIn:   []string{},
		SlackChannels: []string{},
	}
}

func (s *Server) putProjectAccess(w http.ResponseWriter, r *http.Request) {
	heldUntil := time.Now().Add(sessionDatabaseWait)
	by, ok := s.projectAccessWriter(w, r)
	if !ok {
		return
	}
	input := core.V2Body[projectAccessInput](r)
	if input.Owner == nil && input.Visibility == nil {
		core.WriteError(w, r, apicode.ProjectAccessInput, "name the owner, the visibility, or both")
		return
	}
	private := input.Visibility != nil && *input.Visibility == model.ProjectPrivate
	if private && (s.Deps.PrivateSwitchUnavailable || !slices.Contains(s.Deps.PrivateSwitch, r.PathValue("key"))) {
		core.WriteError(w, r, apicode.PrivateSwitchUnavailable, "this Dispatch does not let the project be made private")
		return
	}
	var addable string
	if input.AddDaemonPerson != nil {
		if !private {
			core.WriteError(w, r, apicode.ProjectAccessInput, "add_daemon_person goes with visibility private alone")
			return
		}
		person, err := access.PersonPrincipal(*input.AddDaemonPerson)
		if err != nil {
			s.writeAccessError(w, r, err)
			return
		}
		addable = person
	}
	answer, ok := s.writeProjectAccess(w, r, by, "", func(ctx context.Context, tx pgx.Tx, key string) (model.ProjectAccess, []model.Event, error) {
		var answer model.ProjectAccess
		var appended []model.Event
		keep := func(written model.ProjectAccess, event model.Event, err error) error {
			if err != nil {
				return err
			}
			answer = written
			if event.ID != 0 {
				appended = append(appended, event)
			}
			return nil
		}
		turnsPrivate := false
		if input.Visibility != nil {
			if err := keep(access.SetVisibility(ctx, tx, s.Deps.Events, key, *input.Visibility, by)); err != nil {
				return model.ProjectAccess{}, nil, err
			}
			turnsPrivate = private && len(appended) != 0
		}
		if input.Owner != nil {
			if err := keep(access.SetOwner(ctx, tx, s.Deps.Events, key, *input.Owner, by)); err != nil {
				return model.ProjectAccess{}, nil, err
			}
		}
		if !turnsPrivate {
			return answer, appended, nil
		}
		person, err := access.ReadDaemonPersonLeftOut(ctx, tx, key)
		if err != nil || person == "" {
			return answer, appended, err
		}
		if person != addable {
			return model.ProjectAccess{}, nil, &access.DaemonPersonNotListed{Person: person}
		}
		err = keep(access.AddPrincipal(ctx, tx, s.Deps.Events, key, access.PrincipalPerson, person, by))
		return answer, appended, err
	})
	if !ok {
		return
	}
	if private {
		visibility, unlisted, unheld := s.awaitPrivate(r.Context(), answer.Project, heldUntil)
		if unlisted != nil || unheld != nil {
			slog.WarnContext(r.Context(), "dispatch: a person made a project private, and Envoy's list or its session database does not hold it yet",
				"project", answer.Project, "envoy", unlisted, "session_database", unheld)
			writePrivateBehind(w, r, unlisted != nil, unheld != nil)
			return
		}
		answer = s.accessAfterWait(r, answer)
		answer.Visibility = visibility
	}
	routing.WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) awaitPrivate(ctx context.Context, project string, heldUntil time.Time) (visibility string, unlisted, unheld error) {
	listed, held := model.ProjectPrivate, model.ProjectPrivate
	var waits sync.WaitGroup
	if s.Deps.AwaitPrivateListed != nil {
		waits.Go(func() { listed, unlisted = s.Deps.AwaitPrivateListed(ctx, project) })
	}
	if s.Deps.AwaitPrivateHeld != nil {
		waits.Go(func() { held, unheld = s.Deps.AwaitPrivateHeld(ctx, project, heldUntil) })
	}
	waits.Wait()
	if listed == model.ProjectPublic || held == model.ProjectPublic {
		return model.ProjectPublic, nil, nil
	}
	return model.ProjectPrivate, unlisted, unheld
}

func writePrivateBehind(w http.ResponseWriter, r *http.Request, unlisted, unheld bool) {
	if !unlisted {
		core.WriteError(w, r, apicode.PrivateStoreBehind, "the project is private in Dispatch, but its session database has not confirmed yet that it is closed to others; "+
			"it keeps trying, and the same request with a new Idempotency-Key waits again")
		return
	}
	core.WriteBody(w, r, apicode.PrivateListBehind, 0, func(name string) any {
		return projectAccessRefusedBody{Code: name, SessionDatabaseUnconfirmed: unheld,
			Error: "the project is private in Dispatch, but Envoy's list of private projects does not hold it yet; " +
				"Dispatch goes on adding it, and the same request with a new Idempotency-Key waits again"}
	})
}

func (s *Server) accessAfterWait(r *http.Request, written model.ProjectAccess) model.ProjectAccess {
	now, err := s.accessRecordNow(r)
	switch {
	case err == nil:
		return now
	case !errors.Is(err, access.ErrProjectNotFound):
		slog.WarnContext(r.Context(), "dispatch: read a project's access record again after a switch to private; the answer is the record as the switch left it",
			"project", written.Project, "error", err)
	}
	return written
}

func (s *Server) accessRecordNow(r *http.Request) (model.ProjectAccess, error) {
	caller, _, ok := core.AdmittedCallerOf(r)
	if !ok {
		return model.ProjectAccess{}, core.ErrNoAdmittedCaller
	}
	viewer, err := s.ViewerOf(r.Context(), caller)
	if err != nil {
		return model.ProjectAccess{}, err
	}
	return s.accessRecord(r, viewer)
}

func (s *Server) putProjectAccessPerson(w http.ResponseWriter, r *http.Request) {
	s.writeProjectAccessPerson(w, r, false)
}

func (s *Server) deleteProjectAccessPerson(w http.ResponseWriter, r *http.Request) {
	s.writeProjectAccessPerson(w, r, true)
}

func (s *Server) writeProjectAccessPerson(w http.ResponseWriter, r *http.Request, remove bool) {
	by, ok := s.projectAccessWriter(w, r)
	if !ok {
		return
	}
	person, err := access.PersonPrincipal(r.PathValue("email"))
	if err != nil {
		s.writeAccessError(w, r, err)
		return
	}
	removed := ""
	if remove {
		removed = person
	}
	answer, ok := s.writeProjectAccess(w, r, by, removed, func(ctx context.Context, tx pgx.Tx, key string) (model.ProjectAccess, []model.Event, error) {
		if !remove {
			answer, event, err := access.AddPrincipal(ctx, tx, s.Deps.Events, key, access.PrincipalPerson, person, by)
			if err != nil || event.ID == 0 {
				return answer, nil, err
			}
			return answer, []model.Event{event}, nil
		}
		owes, err := access.RemovalOwes(ctx, tx, key, person)
		if err != nil {
			return model.ProjectAccess{}, nil, err
		}
		answer, event, err := access.RemovePrincipal(ctx, tx, s.Deps.Events, key, access.PrincipalPerson, person, by)
		if err != nil {
			return model.ProjectAccess{}, nil, err
		}
		if owes {
			if err := store.RecordMachineLoginRevocation(ctx, tx, person); err != nil {
				return model.ProjectAccess{}, nil, err
			}
		}
		return answer, []model.Event{event}, nil
	})
	if ok {
		routing.WriteJSON(w, http.StatusOK, answer)
	}
}

func (s *Server) projectAccessWriter(w http.ResponseWriter, r *http.Request) (model.Actor, bool) {
	by, ok := s.ActingPerson(w, r)
	if !ok {
		return model.Actor{}, false
	}
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Actor{}, false
	}
	owner, err := access.ReadOwner(r.Context(), pool, r.PathValue("key"))
	return by, s.mayChangeAccess(w, r, by, owner, err)
}

func (s *Server) mayChangeAccess(w http.ResponseWriter, r *http.Request, by model.Actor, owner *string, err error) bool {
	if err != nil {
		s.writeAccessError(w, r, err)
		return false
	}
	viewer, err := s.CallerViewer(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	if viewer.Restricted || !s.AdminReaches(r, viewer, r.PathValue("key")) && (owner == nil || *owner != by.ID) {
		core.WriteError(w, r, apicode.ProjectOwnerRequired,
			"only the project's owner or an administrator of this Dispatch changes who may see it")
		return false
	}
	return true
}

func (s *Server) writeProjectAccess(w http.ResponseWriter, r *http.Request, by model.Actor, removed string,
	write func(ctx context.Context, tx pgx.Tx, key string) (model.ProjectAccess, []model.Event, error)) (model.ProjectAccess, bool) {
	ctx, key := r.Context(), r.PathValue("key")
	var owner *string
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
		owner = nil
		owner, err = access.LockForAccessWrite(ctx, tx, key, "", removed)
		return err
	})
	if err != nil {
		s.writeAccessError(w, r, err)
		return model.ProjectAccess{}, false
	}
	defer tx.Rollback(ctx)
	if !s.mayChangeAccess(w, r, by, owner, err) {
		return model.ProjectAccess{}, false
	}
	answer, appended, err := write(ctx, tx, key)
	if err != nil {
		s.writeAccessError(w, r, err)
		return model.ProjectAccess{}, false
	}
	if err := tx.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return model.ProjectAccess{}, false
	}
	s.Publish(ctx, appended...)
	return answer, true
}

func (s *Server) writeAccessError(w http.ResponseWriter, r *http.Request, err error) {
	var leftOut *access.DaemonPersonNotListed
	if errors.As(err, &leftOut) {
		core.WriteBody(w, r, apicode.DaemonPersonNotListed, 0, func(name string) any {
			return projectAccessRefusedBody{Code: name, Person: leftOut.Person, Error: "this project's Legion daemon signs in for " +
				leftOut.Person + ", who is neither its owner nor on its list"}
		})
		return
	}
	for _, refusal := range []struct {
		match error
		code  apicode.Code
	}{
		{access.ErrProjectNotFound, apicode.ProjectNotFound},
		{access.ErrOwnerNotAllowed, apicode.OwnerNotAllowed},
		{access.ErrPrincipalInput, apicode.ProjectAccessInput},
		{access.ErrVisibilityInput, apicode.ProjectAccessInput},
		{access.ErrListFull, apicode.AccessListFull},
		{store.ErrMachineLoginApprovalInFlight, apicode.MachineLoginApprovalInFlight},
	} {
		if errors.Is(err, refusal.match) {
			core.WriteError(w, r, refusal.code, err.Error())
			return
		}
	}
	s.WriteHandlerError(w, r, err)
}
