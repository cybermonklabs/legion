package access

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type projectAccessInput struct {
	Owner      *string `json:"owner,omitempty" description:"The email of the full member, signed in, to give the project to."`
	Visibility *string `json:"visibility,omitempty" enum:"public,private" description:"public: every full member sees the project. private: its owner and the people its list names alone see it; refused 409 PRIVATE_SWITCH_UNAVAILABLE unless DISPATCH_PRIVATE_SWITCH names the project."`
}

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
	if private && !slices.Contains(s.Deps.PrivateSwitch, r.PathValue("key")) {
		core.WriteError(w, r, apicode.PrivateSwitchUnavailable, "this Dispatch does not let the project be made private")
		return
	}
	key := r.PathValue("key")
	answer, err := s.changeProjectAccess(r.Context(), by, key, "", func(ctx context.Context, tx pgx.Tx) (model.ProjectAccess, []model.Event, error) {
		var answer model.ProjectAccess
		var appended []model.Event
		if input.Visibility != nil {
			written, event, err := access.SetVisibility(ctx, tx, s.Deps.Events, key, *input.Visibility, by)
			if err != nil {
				return model.ProjectAccess{}, nil, err
			}
			answer = written
			if event.ID != 0 {
				appended = append(appended, event)
			}
		}
		if input.Owner != nil {
			written, event, err := access.SetOwner(ctx, tx, s.Deps.Events, key, *input.Owner, by)
			if err != nil {
				return model.ProjectAccess{}, nil, err
			}
			answer = written
			if event.ID != 0 {
				appended = append(appended, event)
			}
		}
		return answer, appended, nil
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if private && s.Deps.AwaitPrivateListed != nil {
		visibility, err := s.Deps.AwaitPrivateListed(r.Context(), answer.Project)
		if err != nil {
			slog.WarnContext(r.Context(), "dispatch: a person made a project private, and Envoy's list of private projects does not hold it yet",
				"project", answer.Project, "error", err)
			core.WriteError(w, r, apicode.PrivateListBehind, "the project is private in Dispatch, but Envoy's list of private projects does not hold it yet; "+
				"Dispatch goes on adding it, and the same request with a new Idempotency-Key waits again")
			return
		}
		answer = s.accessAfterWait(r, answer)
		answer.Visibility = visibility
	}
	routing.WriteJSON(w, http.StatusOK, answer)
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
	by, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	change := s.AddProjectPerson
	if remove {
		change = s.RemoveProjectPerson
	}
	answer, err := change(r.Context(), by, r.PathValue("key"), r.PathValue("email"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, answer)
}

// AddProjectPerson names the person of email on the list of project key, as by.
func (s *Server) AddProjectPerson(ctx context.Context, by model.Actor, key, email string) (model.ProjectAccess, error) {
	if err := s.mayChangeAccess(ctx, by, key); err != nil {
		return model.ProjectAccess{}, err
	}
	person, err := access.PersonPrincipal(email)
	if err != nil {
		return model.ProjectAccess{}, accessRefusal(err)
	}
	return s.changeProjectAccess(ctx, by, key, "", func(ctx context.Context, tx pgx.Tx) (model.ProjectAccess, []model.Event, error) {
		answer, event, err := access.AddPrincipal(ctx, tx, s.Deps.Events, key, access.PrincipalPerson, person, by)
		if err != nil || event.ID == 0 {
			return answer, nil, err
		}
		return answer, []model.Event{event}, nil
	})
}

// RemoveProjectPerson takes the person of email off the list of project key, as by.
func (s *Server) RemoveProjectPerson(ctx context.Context, by model.Actor, key, email string) (model.ProjectAccess, error) {
	if err := s.mayChangeAccess(ctx, by, key); err != nil {
		return model.ProjectAccess{}, err
	}
	person, err := access.PersonPrincipal(email)
	if err != nil {
		return model.ProjectAccess{}, accessRefusal(err)
	}
	return s.changeProjectAccess(ctx, by, key, person, func(ctx context.Context, tx pgx.Tx) (model.ProjectAccess, []model.Event, error) {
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
}

func (s *Server) projectAccessWriter(w http.ResponseWriter, r *http.Request) (model.Actor, bool) {
	by, ok := s.ActingPerson(w, r)
	if !ok {
		return model.Actor{}, false
	}
	if err := s.mayChangeAccess(r.Context(), by, r.PathValue("key")); err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Actor{}, false
	}
	return by, true
}

func (s *Server) mayChangeAccess(ctx context.Context, by model.Actor, key string) error {
	pool, err := s.ReadyPool()
	if err != nil {
		return err
	}
	owner, err := access.ReadOwner(ctx, pool, key)
	if err != nil {
		return accessRefusal(err)
	}
	return s.ownsAccess(ctx, by, key, owner)
}

func (s *Server) ownsAccess(ctx context.Context, by model.Actor, key string, owner *string) error {
	caller, ownSignIn, ok := core.AdmittedCallerIn(ctx)
	if !ok {
		return core.ErrNoAdmittedCaller
	}
	viewer, err := s.ViewerAt(ctx, caller)
	if err != nil {
		return err
	}
	if viewer.Restricted || !core.AdminReachesCaller(viewer, caller, ownSignIn, key, s.Deps.Admins) && (owner == nil || *owner != by.ID) {
		return core.Errorf(apicode.ProjectOwnerRequired,
			"only the project's owner or an administrator of this Dispatch changes who may see it")
	}
	return nil
}

// changeProjectAccess runs write under the locks of project key's access, after it has judged by again there: the
// project can have another owner than before the locks. removed is the person that write takes off the list, or "".
func (s *Server) changeProjectAccess(ctx context.Context, by model.Actor, key, removed string,
	write func(ctx context.Context, tx pgx.Tx) (model.ProjectAccess, []model.Event, error)) (model.ProjectAccess, error) {
	var owner *string
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
		owner = nil
		owner, err = access.LockForAccessWrite(ctx, tx, key, "", removed)
		return err
	})
	if err != nil {
		return model.ProjectAccess{}, accessRefusal(err)
	}
	defer tx.Rollback(ctx)
	if err := s.ownsAccess(ctx, by, key, owner); err != nil {
		return model.ProjectAccess{}, err
	}
	answer, appended, err := write(ctx, tx)
	if err != nil {
		return model.ProjectAccess{}, accessRefusal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return model.ProjectAccess{}, err
	}
	s.Publish(ctx, appended...)
	return answer, nil
}

func (s *Server) writeAccessError(w http.ResponseWriter, r *http.Request, err error) {
	s.WriteHandlerError(w, r, accessRefusal(err))
}

// accessRefusal is err with the code that it has in an answer, and err itself where it has none of its own.
func accessRefusal(err error) error {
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
			return core.Errorf(refusal.code, "%s", err)
		}
	}
	return err
}
