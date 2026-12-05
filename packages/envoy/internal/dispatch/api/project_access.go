package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/privatebucket"
)

// projectAccessInput names the changes a project owner can make in one PATCH.
type projectAccessInput struct {
	Owner      *string `json:"owner,omitempty"`
	Visibility *string `json:"visibility,omitempty" enum:"public,private"`
}

// getProjectAccess reads the project's access through the caller's request pool.
func (s *server) getProjectAccess(w http.ResponseWriter, r *http.Request) {
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answer, err := access.ReadVisibleProject(r.Context(), pool, r.PathValue("key"))
	if err != nil {
		s.writeAccessError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}

// patchProjectAccess transfers ownership or makes a project public. Both changes commit together.
func (s *server) patchProjectAccess(w http.ResponseWriter, r *http.Request) {
	by, ok := s.projectAccessWriter(w, r)
	if !ok {
		return
	}
	var input projectAccessInput
	if r.ContentLength != 0 {
		if err := decodeJSON(r, &input); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	s.putProjectAccessFrom(w, r, by, input)
}

func (s *server) putProjectAccessV2(w http.ResponseWriter, r *http.Request) {
	by, ok := s.projectAccessWriter(w, r)
	if !ok {
		return
	}
	s.putProjectAccessFrom(w, r, by, v2Body[projectAccessInput](r))
}

func (s *server) putProjectAccessFrom(w http.ResponseWriter, r *http.Request, by model.Actor, input projectAccessInput) {
	if input.Owner == nil && input.Visibility == nil {
		writeError(w, r, apicode.ProjectAccessInput, "name the owner, the visibility, or both")
		return
	}
	s.writeProjectAccess(w, r, by, "", "", func(ctx context.Context, tx pgx.Tx, bucket *access.BucketWrite, key string) (model.ProjectAccess, []model.Event, error) {
		var answer model.ProjectAccess
		var appended []model.Event
		if input.Visibility != nil {
			if *input.Visibility == model.ProjectPrivate {
				return model.ProjectAccess{}, nil, errorf(apicode.PrivateProjectsOff, "a project cannot be made private until the private-project switch ships")
			}
			// OwnerAllowed takes the new owner's people row for share, which SetOwner's own check
			// below takes again at once. It is taken here, before SetVisibility takes the bucket's
			// lock, since every access write takes that lock after its row locks: a member-kind
			// change of that person takes the row and then the bucket's lock, so the row taken
			// after the bucket's lock would wait on that change while it waited on this write.
			if input.Owner != nil {
				if _, err := access.OwnerAllowed(ctx, tx, *input.Owner); err != nil {
					return model.ProjectAccess{}, nil, err
				}
			}
			written, event, err := access.SetVisibility(ctx, tx, bucket, s.deps.Events, key, *input.Visibility, by)
			if err != nil {
				return model.ProjectAccess{}, nil, err
			}
			answer, appended = written, append(appended, event)
		}
		if input.Owner != nil {
			written, event, err := access.SetOwner(ctx, tx, bucket, s.deps.Events, key, *input.Owner, by)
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

func (s *server) writeProjectAccessPerson(w http.ResponseWriter, r *http.Request) {
	s.writeProjectPrincipal(w, r, access.PrincipalPerson, r.PathValue("email"))
}

func (s *server) writeProjectAccessGroup(w http.ResponseWriter, r *http.Request) {
	s.writeProjectPrincipal(w, r, access.PrincipalGroup, r.PathValue("name"))
}

// writeProjectPrincipal tells the access lock which group or removed person the write names.
func (s *server) writeProjectPrincipal(w http.ResponseWriter, r *http.Request, kind, principal string) {
	by, ok := s.projectAccessWriter(w, r)
	if !ok {
		return
	}
	var group, removed string
	if kind == access.PrincipalGroup {
		name, err := access.GroupPrincipal(principal)
		if err != nil {
			s.writeAccessError(w, r, err)
			return
		}
		group, principal = name, name
	} else if r.Method == http.MethodDelete {
		var err error
		removed, err = access.PersonPrincipal(principal)
		if err != nil {
			s.writeAccessError(w, r, err)
			return
		}
		principal = removed
	}
	s.writeProjectAccess(w, r, by, group, removed, func(ctx context.Context, tx pgx.Tx, bucket *access.BucketWrite, key string) (model.ProjectAccess, []model.Event, error) {
		var answer model.ProjectAccess
		var event model.Event
		var err error
		if r.Method == http.MethodPut {
			answer, event, err = access.AddPrincipal(ctx, tx, bucket, s.deps.Events, key, kind, principal, by)
		} else {
			answer, event, err = access.RemovePrincipal(ctx, tx, bucket, s.deps.Events, key, kind, principal, by)
		}
		return answer, []model.Event{event}, err
	})
}

// projectAccessWriter refuses callers who do not own a visible project before taking any lock.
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
	return by, s.checkProjectAccessOwner(w, r, by, owner, err)
}

// checkProjectAccessOwner answers a hidden or missing project as 404 and a visible non-owner as 403.
func (s *server) checkProjectAccessOwner(w http.ResponseWriter, r *http.Request, by model.Actor, owner *string, err error) bool {
	if refusal := projectAccessOwnerRefusal(by, owner, err); refusal != nil {
		s.writeAccessError(w, r, refusal)
		return false
	}
	return true
}

// projectAccessOwnerRefusal is checkProjectAccessOwner's refusal, nil when by owns the project.
func projectAccessOwnerRefusal(by model.Actor, owner *string, err error) error {
	if err != nil {
		return err
	}
	return projectOwnerRequired(by, owner)
}

// projectOwnerRequired refuses access changes unless the caller is the project's owner.
func projectOwnerRequired(by model.Actor, owner *string) error {
	if owner == nil || *owner != by.ID {
		return errorf(apicode.ProjectOwnerRequired, "only the project's owner can change its access")
	}
	return nil
}

// writeProjectAccess checks the owner again after the access locks, writes the bucket
// envoy_private_projects before the commit (access.WriteWithBucket), and publishes only after it.
func (s *server) writeProjectAccess(w http.ResponseWriter, r *http.Request, by model.Actor, group, removed string,
	write func(context.Context, pgx.Tx, *access.BucketWrite, string) (model.ProjectAccess, []model.Event, error)) {
	ctx, key := r.Context(), r.PathValue("key")
	var answer model.ProjectAccess
	var appended []model.Event
	if err := access.WriteWithBucket(ctx, s.begin, s.deps.PrivateBucket, func(tx pgx.Tx, bucket *access.BucketWrite) error {
		if group != "" && r.Method == http.MethodDelete {
			if err := access.LockGroupRemovalApprovals(ctx, tx, group, key, nil); err != nil {
				return err
			}
		}
		owner, err := access.LockForAccessWrite(ctx, tx, key, group, removed)
		if err := projectAccessOwnerRefusal(by, owner, err); err != nil {
			return err
		}
		answer, appended, err = write(ctx, tx, bucket, key)
		return err
	}); err != nil {
		s.writeAccessError(w, r, err)
		return
	}
	s.publish(ctx, appended...)
	WriteJSON(w, http.StatusOK, answer)
}

// accessGroupInput replaces all members and can transfer an existing group to another owner.
type accessGroupInput struct {
	Members []string `json:"members" required:"true"`
	Owner   *string  `json:"owner,omitempty"`
}

const maxAccessGroupPage = 100

// listAccessGroups answers one page by name. Limited members cannot read the deployment's groups.
func (s *server) listAccessGroups(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	viewer, _ := store.ViewerFrom(ctx)
	if !viewer.Open {
		writeError(w, r, apicode.FullMemberRequired, "only full members can list access groups")
		return
	}
	query := v2Query[pageQuery](r)
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	groups, total, err := access.ListGroups(ctx, pool, query.Limit, query.Offset)
	if err != nil {
		s.writeAccessError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, newPage(groups, total, query))
}

// checkAccessGroupOwner allows the caller to create a missing group, or to edit a group they own.
func checkAccessGroupOwner(ctx context.Context, q access.Querier, name, caller string, creating bool) (exists bool, err error) {
	owner, err := access.ReadGroupOwner(ctx, q, name)
	if creating && errors.Is(err, access.ErrGroupNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if owner != caller {
		return true, errorf(apicode.GroupOwnerRequired, "only the group's owner can change it")
	}
	return true, nil
}

// writeAccessGroup rechecks ownership under the group-name lock before a write can touch hidden lists.
func (s *server) writeAccessGroup(w http.ResponseWriter, r *http.Request) {
	by, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	viewer, _ := store.ViewerFrom(ctx)
	if !viewer.Open {
		writeError(w, r, apicode.FullMemberRequired, "only full members can change access groups")
		return
	}
	name, err := access.GroupPrincipal(r.PathValue("name"))
	if err != nil {
		s.writeAccessError(w, r, err)
		return
	}
	put := r.Method == http.MethodPut
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if _, err := checkAccessGroupOwner(ctx, pool, name, by.ID, put); err != nil {
		s.writeAccessError(w, r, err)
		return
	}
	var input accessGroupInput
	if put {
		input = v2Body[accessGroupInput](r)
		if input.Members == nil {
			writeError(w, r, apicode.ProjectAccessInput, "members is required; use [] for an empty group")
			return
		}
	}
	var answer model.AccessGroup
	var appended []model.Event
	if err := access.WriteWithBucket(ctx, s.begin, s.deps.PrivateBucket, func(tx pgx.Tx, bucket *access.BucketWrite) error {
		// A group's owner can change the group even when another owner's private project lists it.
		return store.AsOwner(ctx, tx, store.OwnerAccessGroupWrite, func(tx pgx.Tx) error {
			if err := access.LockGroupRemovalApprovals(ctx, tx, name, "", input.Members); err != nil {
				return err
			}
			if err := access.LockGroupName(ctx, tx, name); err != nil {
				return err
			}
			exists, err := checkAccessGroupOwner(ctx, tx, name, by.ID, put)
			if err != nil {
				return err
			}
			owner := by.ID
			if input.Owner != nil {
				owner = model.CanonicalLogin(*input.Owner)
				if !exists && owner != by.ID {
					return errorf(apicode.ProjectAccessInput, "create the group before transferring it to another owner")
				}
			}
			if !put {
				events, err := access.DeleteGroup(ctx, tx, bucket, s.deps.Events, name, by)
				appended = events
				return err
			}
			group, events, err := access.PutGroup(ctx, tx, bucket, s.deps.Events, name, owner, input.Members, by)
			answer, appended = group, events
			return err
		})
	}); err != nil {
		s.writeAccessError(w, r, err)
		return
	}
	s.publish(ctx, appended...)
	if !put {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}

// writeAccessError maps refusals from the access store to their public codes. A refusal with no
// message answers err's own text. The bucket's refusals, last, name the key the write reached, and
// a value too large its size: a group's owner writes the key of a private project they need not
// see (writeAccessGroup), so each has a message, a fixed sentence it answers, and the whole error
// goes to the log.
func (s *server) writeAccessError(w http.ResponseWriter, r *http.Request, err error) {
	for _, refusal := range []struct {
		match   error
		code    apicode.Code
		message string
	}{
		{access.ErrProjectNotFound, apicode.ProjectNotFound, ""},
		{access.ErrGroupNotFound, apicode.GroupNotFound, ""},
		{access.ErrOwnerNotAllowed, apicode.OwnerNotAllowed, ""},
		{access.ErrPrincipalInput, apicode.ProjectAccessInput, ""},
		{access.ErrVisibilityInput, apicode.ProjectAccessInput, ""},
		{access.ErrListFull, apicode.AccessListFull, ""},
		{access.ErrGroupFull, apicode.GroupFull, ""},
		{access.ErrGroupsPerOwnerFull, apicode.CapExceeded, ""},
		{store.ErrMachineLoginApprovalInFlight, apicode.MachineLoginApprovalInFlight, ""},
		{access.ErrSlackChannelShared, apicode.SlackChannelShared, ""},
		{privatebucket.ErrValueTooLarge, apicode.PrivateBucketValueTooLarge, bucketValueTooLargeMessage},
		{access.ErrBucketUnavailable, apicode.PrivateBucketUnavailable, bucketUnavailableMessage},
	} {
		if !errors.Is(err, refusal.match) {
			continue
		}
		if refusal.message == "" {
			writeError(w, r, refusal.code, err.Error())
			return
		}
		slog.Warn("dispatch: the bucket "+privatebucket.Bucket+" did not take an access write",
			"code", refusal.code.Name(), "method", r.Method, "path", r.URL.Path, "error", err)
		writeError(w, r, refusal.code, refusal.message)
		return
	}
	s.writeHandlerError(w, r, err)
}

// bucketUnavailableMessage and bucketValueTooLargeMessage are the answers of the bucket's two
// refusals (writeAccessError), which name no project.
const (
	bucketUnavailableMessage   = "the bucket " + privatebucket.Bucket + " did not take this access change, so nothing was changed; try again"
	bucketValueTooLargeMessage = "this access change would leave a value of the bucket " + privatebucket.Bucket + " larger than the hub's max payload, so nothing was changed"
)
