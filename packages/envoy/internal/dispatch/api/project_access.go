package api

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type projectAccessInput struct {
	Owner      *string `json:"owner,omitempty" description:"The email of the full member, signed in, to give the project to."`
	Visibility *string `json:"visibility,omitempty" enum:"public,private" description:"public: every full member sees the project. private: its owner and the people its list names alone see it; refused 409 PRIVATE_SWITCH_UNAVAILABLE in this release."`
}

func (s *server) getProjectAccess(w http.ResponseWriter, r *http.Request) {
	caller, viewer, ok := s.actingViewer(w, r)
	if !ok {
		return
	}
	key := r.PathValue("key")
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	credential, err := access.CredentialArgument(caller)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	admin := s.adminCredentialReaches(r, viewer.Person, key)
	var restricted bool
	answer, err := access.ReadAtServedRevision(r.Context(), s.revisions, pool, key, visibilityReadArrival(r.Context()),
		func(answer model.ProjectAccess) int64 { return answer.VisibilityRevision },
		func(ctx context.Context, q store.Queryer) (model.ProjectAccess, error) {
			record, limited, err := access.ReadProjectForCredential(ctx, q, key, credential, admin)
			restricted = limited
			return record, err
		})
	if err != nil {
		s.writeAccessError(w, r, err)
		return
	}
	if restricted {
		answer = limitedAccessRecord(answer, viewer.Person)
	}
	WriteJSON(w, http.StatusOK, answer)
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
		Project:            record.Project,
		Owner:              record.Owner,
		Visibility:         record.Visibility,
		People:             people,
		Groups:             []string{},
		NotSignedIn:        []string{},
		SlackChannels:      []string{},
		Closing:            record.Closing,
		VisibilityRevision: record.VisibilityRevision,
	}
}

func (s *server) putProjectAccess(w http.ResponseWriter, r *http.Request) {
	by, ok := s.projectAccessWriter(w, r)
	if !ok {
		return
	}
	input := v2Body[projectAccessInput](r)
	if input.Owner == nil && input.Visibility == nil {
		writeError(w, r, apicode.ProjectAccessInput, "name the owner, the visibility, or both")
		return
	}
	if input.Visibility != nil && *input.Visibility == model.ProjectPrivate {
		writeError(w, r, apicode.PrivateSwitchUnavailable, "a switch to private is not yet available in this release")
		return
	}
	s.writeProjectAccess(w, r, by, "", func(ctx context.Context, tx pgx.Tx, key string) (model.ProjectAccess, []model.Event, error) {
		var answer model.ProjectAccess
		var appended []model.Event
		if input.Visibility != nil {
			written, event, err := access.SetVisibility(ctx, tx, s.deps.Events, key, *input.Visibility, by)
			if err != nil {
				return model.ProjectAccess{}, nil, err
			}
			answer, appended = written, append(appended, event)
		}
		if input.Owner != nil {
			written, event, err := access.SetOwner(ctx, tx, s.deps.Events, key, *input.Owner, by)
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
}

func (s *server) putProjectAccessPerson(w http.ResponseWriter, r *http.Request) {
	s.writeProjectAccessPerson(w, r, false)
}

func (s *server) deleteProjectAccessPerson(w http.ResponseWriter, r *http.Request) {
	s.writeProjectAccessPerson(w, r, true)
}

func (s *server) writeProjectAccessPerson(w http.ResponseWriter, r *http.Request, remove bool) {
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
	s.writeProjectAccess(w, r, by, removed, func(ctx context.Context, tx pgx.Tx, key string) (model.ProjectAccess, []model.Event, error) {
		if !remove {
			answer, event, err := access.AddPrincipal(ctx, tx, s.deps.Events, key, access.PrincipalPerson, person, by)
			return answer, []model.Event{event}, err
		}
		owes, err := access.RemovalOwes(ctx, tx, key, person)
		if err != nil {
			return model.ProjectAccess{}, nil, err
		}
		answer, event, err := access.RemovePrincipal(ctx, tx, s.deps.Events, key, access.PrincipalPerson, person, by)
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

func (s *server) projectAccessWriter(w http.ResponseWriter, r *http.Request) (model.Actor, bool) {
	by, ok := s.actingPerson(w, r)
	if !ok {
		return model.Actor{}, false
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Actor{}, false
	}
	viewer, err := s.callerViewer(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Actor{}, false
	}
	key := r.PathValue("key")
	owner, err := access.ReadOwner(r.Context(), pool, key)
	if err != nil {
		s.writeAccessError(w, r, err)
		return model.Actor{}, false
	}
	return by, s.mayChangeAccess(w, r, by, owner, callerSight{sees: viewerReads(viewer, key), restricted: viewer.Restricted})
}

type callerSight struct {
	sees, restricted bool
}

func (s *server) mayChangeAccess(w http.ResponseWriter, r *http.Request, by model.Actor, owner *string, sight callerSight) bool {
	viewer, err := s.callerViewer(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	admin := !sight.restricted && s.adminCredentialReaches(r, viewer.Person, r.PathValue("key"))
	if !sight.sees && !admin {
		writeError(w, r, apicode.ProjectNotFound, "project not found")
		return false
	}
	if sight.restricted || !admin && (owner == nil || *owner != by.ID) {
		writeError(w, r, apicode.ProjectOwnerRequired,
			"only the project's owner or an administrator of this Dispatch changes who may see it")
		return false
	}
	return true
}

func (s *server) writeProjectAccess(w http.ResponseWriter, r *http.Request, by model.Actor, removed string,
	write func(ctx context.Context, tx pgx.Tx, key string) (model.ProjectAccess, []model.Event, error)) {
	ctx, key := r.Context(), r.PathValue("key")
	if err := s.revisions.Ready(ctx); err != nil {
		s.writeAccessError(w, r, err)
		return
	}
	credential, err := s.requestCredentialArgument(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	owner, err := access.LockForAccessWrite(ctx, tx, key, "", removed)
	if err != nil {
		s.writeAccessError(w, r, err)
		return
	}
	var sight callerSight
	if sight.sees, sight.restricted, err = access.CallerSight(ctx, tx, key, credential); err != nil {
		s.writeAccessError(w, r, err)
		return
	}
	if !s.mayChangeAccess(w, r, by, owner, sight) {
		return
	}
	answer, appended, err := write(ctx, tx, key)
	if err != nil {
		s.writeAccessError(w, r, err)
		return
	}
	if answer, err = access.WrittenAnswerAtServedRevision(ctx, s.revisions, tx, answer); err != nil {
		s.writeAccessError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.revisions.Served(key, answer.VisibilityRevision)
	s.publish(ctx, appended...)
	WriteJSON(w, http.StatusOK, answer)
}

func (s *server) writeAccessError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, access.ErrRaisePending) {
		s.writeHandlerError(w, r, &apiError{code: apicode.VisibilityNotReady, message: access.ErrRaisePending.Error(), retryAfter: startRaiseRetryAfter})
		return
	}
	if errors.Is(err, access.ErrStartRaiseEnded) || errors.Is(err, access.ErrProjectVisibilityStateMissing) {
		s.log().Error("dispatch: the project's visibility revision cannot be served", "project", r.PathValue("key"), "error", err)
		s.writeHandlerError(w, r, &apiError{code: apicode.VisibilityNotReady, message: access.ErrRaisePending.Error(), retryAfter: startRaiseRetryAfter})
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
			writeError(w, r, refusal.code, err.Error())
			return
		}
	}
	s.writeHandlerError(w, r, err)
}

func (s *server) adminReaches(r *http.Request, viewer model.Viewer, key string) bool {
	return !viewer.Restricted && s.adminCredentialReaches(r, viewer.Person, key)
}

func (s *server) adminCredentialReaches(r *http.Request, person, key string) bool {
	if person == "" || !slices.Contains(s.deps.Admins, person) {
		return false
	}
	caller, ownSignIn, err := s.optionalActor(r)
	if err != nil {
		return false
	}
	return ownSignIn || key != "" && caller.Credential != nil && slices.Contains(caller.Credential.Projects, key)
}
