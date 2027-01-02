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

func (s *Server) projectAccess(ctx context.Context, key string) (model.ProjectAccess, error) {
	caller, ownSignIn, ok := core.AdmittedCallerIn(ctx)
	if !ok {
		return model.ProjectAccess{}, core.ErrNoAdmittedCaller
	}
	var record model.ProjectAccess
	err := s.StoreOf(ctx).Pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		ctx, viewer, err := core.SnapshotViewerOf(ctx, tx)
		if err != nil {
			return err
		}
		reads := viewer
		if core.AdminReachesCaller(viewer, caller, ownSignIn, key, s.Deps.Admins) {
			reads = *model.ServerViewer
		} else if !slices.Contains(viewer.Sees, key) {
			return core.ErrProjectNotFound()
		}
		if record, err = access.ReadProject(ctx, tx, key, access.VisibilityArgument(reads)); err != nil {
			return accessRefusal(err)
		}
		if viewer.Restricted {
			record = limitedAccessRecord(record, viewer.Person)
		}
		return nil
	})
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

func (s *Server) writeProjectAccess(ctx context.Context, by model.Actor, key string, owner, visibility *string) (model.ProjectAccess, error) {
	if err := s.mayChangeAccess(ctx, by, key); err != nil {
		return model.ProjectAccess{}, err
	}
	if owner == nil && visibility == nil {
		return model.ProjectAccess{}, core.Errorf(apicode.ProjectAccessInput, "name the owner, the visibility, or both")
	}
	private := visibility != nil && *visibility == model.ProjectPrivate
	if private && !slices.Contains(s.Deps.PrivateSwitch, key) {
		return model.ProjectAccess{}, core.Errorf(apicode.PrivateSwitchUnavailable, "this Dispatch does not let the project be made private")
	}
	answer, err := s.changeProjectAccess(ctx, by, key, "", func(ctx context.Context, tx pgx.Tx) (model.ProjectAccess, []model.Event, error) {
		var answer model.ProjectAccess
		var appended []model.Event
		if visibility != nil {
			written, event, err := access.SetVisibility(ctx, tx, s.Deps.Events, key, *visibility, by)
			if err != nil {
				return model.ProjectAccess{}, nil, err
			}
			answer = written
			if event.ID != 0 {
				appended = append(appended, event)
			}
		}
		if owner != nil {
			written, event, err := access.SetOwner(ctx, tx, s.Deps.Events, key, *owner, by)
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
	if err != nil || !private || s.Deps.AwaitPrivateListed == nil {
		return answer, err
	}
	listed, err := s.Deps.AwaitPrivateListed(ctx, answer.Project)
	if err != nil {
		slog.WarnContext(ctx, "dispatch: a person made a project private, and Envoy's list of private projects does not hold it yet",
			"project", answer.Project, "error", err)
		return model.ProjectAccess{}, core.Errorf(apicode.PrivateListBehind, "the project is private in Dispatch, but Envoy's list of private projects does not hold it yet; "+
			"Dispatch goes on adding it, and the same request with a new Idempotency-Key waits again")
	}
	answer = s.accessAfterWait(ctx, answer)
	answer.Visibility = listed
	return answer, nil
}

func (s *Server) accessAfterWait(ctx context.Context, written model.ProjectAccess) model.ProjectAccess {
	now, err := s.projectAccess(ctx, written.Project)
	if err == nil {
		return now
	}
	if refused := (*apicode.Refused)(nil); !errors.As(err, &refused) || refused.Code != apicode.ProjectNotFound {
		slog.WarnContext(ctx, "dispatch: read a project's access record again after a switch to private; the answer is the record as the switch left it",
			"project", written.Project, "error", err)
	}
	return written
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
	change := s.addProjectPerson
	if remove {
		change = s.removeProjectPerson
	}
	answer, err := change(r.Context(), by, r.PathValue("key"), r.PathValue("email"))
	if err != nil {
		s.writeAccessError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) addProjectPerson(ctx context.Context, by model.Actor, key, email string) (model.ProjectAccess, error) {
	if err := s.mayChangeAccess(ctx, by, key); err != nil {
		return model.ProjectAccess{}, err
	}
	person, err := access.PersonPrincipal(email)
	if err != nil {
		return model.ProjectAccess{}, err
	}
	return s.changeProjectAccess(ctx, by, key, "", func(ctx context.Context, tx pgx.Tx) (model.ProjectAccess, []model.Event, error) {
		answer, event, err := access.AddPrincipal(ctx, tx, s.Deps.Events, key, access.PrincipalPerson, person, by)
		if err != nil || event.ID == 0 {
			return answer, nil, err
		}
		return answer, []model.Event{event}, nil
	})
}

func (s *Server) removeProjectPerson(ctx context.Context, by model.Actor, key, email string) (model.ProjectAccess, error) {
	if err := s.mayChangeAccess(ctx, by, key); err != nil {
		return model.ProjectAccess{}, err
	}
	person, err := access.PersonPrincipal(email)
	if err != nil {
		return model.ProjectAccess{}, err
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
