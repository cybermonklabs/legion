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
	var behind error
	if private && s.Deps.AwaitPrivateListed != nil {
		behind = core.Errorf(apicode.PrivateListBehind, "the project is private in Dispatch, but Envoy's list of private projects does not hold it yet; "+
			"Dispatch goes on adding it, and the same request with a new Idempotency-Key waits again")
	}
	answer, ok := s.writeProjectAccess(w, r, by, "", behind, func(ctx context.Context, tx pgx.Tx, key string) (model.ProjectAccess, []model.Event, error) {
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
	if !ok {
		return
	}
	if behind != nil {
		visibility, listed := s.awaitPrivateListed(r, answer.Project)
		if !listed {
			s.WriteHandlerError(w, r, behind)
			return
		}
		answer = s.accessAfterWait(r, answer)
		answer.Visibility = visibility
	}
	routing.WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) awaitPrivateListed(r *http.Request, project string) (visibility string, listed bool) {
	visibility, err := s.Deps.AwaitPrivateListed(r.Context(), project)
	if err != nil {
		slog.WarnContext(r.Context(), "dispatch: a person made a project private, and Envoy's list of private projects does not hold it yet",
			"project", project, "error", err)
	}
	return visibility, err == nil
}

func (s *Server) privateListedNow(r *http.Request) (*core.WriteAnswer, error) {
	if s.Deps.AwaitPrivateListed == nil {
		return nil, nil
	}
	_, err := s.accessRecordNow(r)
	var answer model.ProjectAccess
	var visibility string
	if err == nil {
		var listed bool
		if visibility, listed = s.awaitPrivateListed(r, r.PathValue("key")); !listed {
			return nil, nil
		}
		answer, err = s.accessRecordNow(r)
	}
	switch {
	case errors.Is(err, access.ErrProjectNotFound):
		return nil, core.Errorf(apicode.ProjectNotFound, "%s", err.Error())
	case err != nil:
		return nil, err
	}
	answer.Visibility = visibility
	return &core.WriteAnswer{Status: http.StatusOK, Body: answer}, nil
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
	answer, ok := s.writeProjectAccess(w, r, by, removed, nil, func(ctx context.Context, tx pgx.Tx, key string) (model.ProjectAccess, []model.Event, error) {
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

func (s *Server) writeProjectAccess(w http.ResponseWriter, r *http.Request, by model.Actor, removed string, pending error,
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
	if pending != nil {
		err = s.HandOverRefusalUntil(w, r, tx, pending, appended...)
	} else {
		err = core.HandOver(w, r, tx, core.WriteAnswer{Status: http.StatusOK, Body: answer, Events: appended})
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.ProjectAccess{}, false
	}
	s.Publish(ctx, appended...)
	return answer, true
}

func (s *Server) writeAccessError(w http.ResponseWriter, r *http.Request, err error) {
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
