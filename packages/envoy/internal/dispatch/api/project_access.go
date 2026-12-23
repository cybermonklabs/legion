package api

// A project's access record (its owner, visibility and list) is not its content: the sight gate
// lets an administrator (DISPATCH_ADMINS) reach every project's record (routeRow.AdminsReach), so a
// private project whose owner left can be given to another, while every content route still holds
// the administrator to the project's list. Only an administrator or the project's owner, each a
// full member, changes a record: private is the owner's setting on their project. An
// administrator's agent credential is held to its own list as an owner's is (adminReaches).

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

// projectAccessInput is PUT /projects/{key}/access's body: the project's new owner, its new
// visibility, or both, which commit together.
type projectAccessInput struct {
	Owner      *string `json:"owner,omitempty" description:"The email of the full member, signed in, to give the project to."`
	Visibility *string `json:"visibility,omitempty" enum:"public,private" description:"public: every full member sees the project. private: its owner and the people its list names alone see it; refused 409 PRIVATE_SWITCH_UNAVAILABLE in this release."`
}

// getProjectAccess answers GET /projects/{key}/access: the project's owner, visibility, list and
// Slack channels, as the caller's viewer reads them, so a project it does not see answers as a key
// no project holds, and to an administrator every project's it reaches (adminReaches). Its
// visibility revision is never below one this process answered for the project
// (access.ReadAtServedRevision).
func (s *server) getProjectAccess(w http.ResponseWriter, r *http.Request) {
	_, viewer, ok := s.actingViewer(w, r)
	if !ok {
		return
	}
	key := r.PathValue("key")
	if s.adminReaches(r, viewer, key) {
		viewer = *model.ServerViewer
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	visibility := access.VisibilityArgument(viewer)
	answer, err := access.ReadAtServedRevision(r.Context(), s.revisions, pool, key,
		func(answer model.ProjectAccess) int64 { return answer.VisibilityRevision },
		func(ctx context.Context) (model.ProjectAccess, error) {
			return access.ReadProject(ctx, pool, key, visibility)
		})
	if err != nil {
		s.writeAccessError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}

// putProjectAccess answers PUT /projects/{key}/access: the project's new visibility, then its new
// owner, written in one transaction, and the project's access as the write left it.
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
			// A project its new owner owns already writes nothing and appends no event.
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

// writeProjectAccessPerson names the person the path's {email} names on the project's list, or,
// where remove is set, takes them off it, and answers the project's access as the write left it. A
// removal of a restricted member the list names owes the revocation of their machine logins, as
// access.RemovalOwes reads it under the project's lock: the record of it commits with the removal,
// and while an approval of theirs is being relayed to the secrets broker the removal is refused 409
// MACHINE_LOGIN_APPROVAL_IN_FLIGHT, writing nothing.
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

// projectAccessWriter is the person an access write of r's project acts for, where they may change
// it (mayChangeAccess); it writes the refusal and answers false where they may not. It reads the
// project's owner before any lock, so a refused write holds up no other write of the project;
// writeProjectAccess reads it again under the project's lock, and only that read decides.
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
	owner, err := access.ReadOwner(r.Context(), pool, r.PathValue("key"))
	return by, s.mayChangeAccess(w, r, by, owner, err)
}

// mayChangeAccess reports whether by changes the access of the project whose owner is owner, as a
// read that answered err read it, and writes the refusal where they do not: a key no project holds
// is 404 PROJECT_NOT_FOUND (the sight gate answered a project the caller does not see already), and
// a caller who is a restricted member, or neither an administrator nor the project's owner, is 403
// PROJECT_OWNER_REQUIRED. The caller's own member kind, as the request's viewer reads it, decides
// the first: a stored owner who is now a restricted member, as the access migration's fill may
// store one, is refused as any restricted caller is.
func (s *server) mayChangeAccess(w http.ResponseWriter, r *http.Request, by model.Actor, owner *string, err error) bool {
	if err != nil {
		s.writeAccessError(w, r, err)
		return false
	}
	viewer, err := s.callerViewer(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	if viewer.Restricted || !s.adminReaches(r, viewer, r.PathValue("key")) && (owner == nil || *owner != by.ID) {
		writeError(w, r, apicode.ProjectOwnerRequired,
			"only the project's owner or an administrator of this Dispatch changes who may see it")
		return false
	}
	return true
}

// writeProjectAccess runs write, one access write of r's project, in a transaction of its own, after
// the locks an access write takes (access.LockForAccessWrite; removed is the person a removal takes
// off the list, empty for any other write), under which it holds by to mayChangeAccess again. It
// begins once the process's start raise is done (startServedRevisions), and where write's answer
// holds a visibility revision below the highest this process answered for the project, which only
// a restore of the database leaves, it raises the project's revision above that before it commits,
// under the owner lock the write holds. Once the transaction commits it publishes the events write
// appended and answers what write answered.
func (s *server) writeProjectAccess(w http.ResponseWriter, r *http.Request, by model.Actor, removed string,
	write func(ctx context.Context, tx pgx.Tx, key string) (model.ProjectAccess, []model.Event, error)) {
	ctx, key := r.Context(), r.PathValue("key")
	if err := s.revisions.Await(ctx); err != nil {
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
	if !s.mayChangeAccess(w, r, by, owner, err) {
		return
	}
	answer, appended, err := write(ctx, tx, key)
	if err != nil {
		s.writeAccessError(w, r, err)
		return
	}
	if floor := s.revisions.Floor(key); answer.VisibilityRevision < floor {
		if answer.VisibilityRevision, err = access.RaiseVisibilityRevision(ctx, tx, key, floor); err != nil {
			s.writeAccessError(w, r, err)
			return
		}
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

// adminReaches reports whether r's caller acts as an administrator (DISPATCH_ADMINS) over project
// key: viewer, r's, is an administrator's who is a full member, and r carries either the person's
// own sign-in, which lists no project, or a credential whose own list names key. An agent's
// credential is so held to its list, and more tightly than an owner's is: an administrator writes
// through it only a project its list names, where a full member's credential writes any public
// project it reaches. It fails closed, and the read path is the gate's, which still admits a
// public project every full member's credential sees. key "" is the deployment's members
// (members.go), which reach every project, more than any list names, so only the person's own
// sign-in reaches them.
func (s *server) adminReaches(r *http.Request, viewer model.Viewer, key string) bool {
	if viewer.Restricted || viewer.Person == "" || !slices.Contains(s.deps.Admins, viewer.Person) {
		return false
	}
	caller, ownSignIn, err := s.optionalActor(r)
	if err != nil {
		return false
	}
	return ownSignIn || key != "" && caller.Credential != nil && slices.Contains(caller.Credential.Projects, key)
}
