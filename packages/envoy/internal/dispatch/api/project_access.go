package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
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
		s.writeHandlerError(w, err)
		return
	}
	answer, err := access.ReadVisibleProject(r.Context(), pool, r.PathValue("key"))
	if err != nil {
		s.writeAccessError(w, err)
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
			s.writeHandlerError(w, err)
			return
		}
	}
	if input.Owner == nil && input.Visibility == nil {
		writeError(w, "PROJECT_ACCESS_INPUT", http.StatusBadRequest, "name the owner, the visibility, or both")
		return
	}
	s.writeProjectAccess(w, r, by, "", "", func(ctx context.Context, tx pgx.Tx, bucket *access.BucketWrite, key string) (model.ProjectAccess, []model.Event, error) {
		var answer model.ProjectAccess
		var appended []model.Event
		if input.Visibility != nil {
			if *input.Visibility == model.ProjectPrivate {
				return model.ProjectAccess{}, nil, errorf(http.StatusConflict, "PRIVATE_PROJECTS_OFF", "a project cannot be made private until the private-project switch ships")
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
	s.writeProjectPrincipal(w, r, access.PrincipalGroup, strings.TrimSpace(r.PathValue("name")))
}

// writeProjectPrincipal tells the access lock which group or removed person the write names.
func (s *server) writeProjectPrincipal(w http.ResponseWriter, r *http.Request, kind, principal string) {
	by, ok := s.projectAccessWriter(w, r)
	if !ok {
		return
	}
	var group, removed string
	if kind == access.PrincipalGroup {
		group = principal
	} else if r.Method == http.MethodDelete {
		var err error
		removed, err = access.PersonPrincipal(principal)
		if err != nil {
			s.writeAccessError(w, err)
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
			var owes bool
			if removed != "" {
				// This check under the project lock decides whether the removal owes a revocation.
				owes, err = access.RemovalOwes(ctx, tx, key, removed)
				if err != nil {
					return model.ProjectAccess{}, nil, err
				}
			}
			answer, event, err = access.RemovePrincipal(ctx, tx, bucket, s.deps.Events, key, kind, principal, by)
			if err == nil && owes {
				err = store.RecordMachineLoginRevocation(ctx, tx, removed)
			}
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
		s.writeHandlerError(w, err)
		return model.Actor{}, false
	}
	owner, err := access.ReadOwner(r.Context(), pool, r.PathValue("key"))
	return by, s.checkProjectAccessOwner(w, by, owner, err)
}

// checkProjectAccessOwner answers a hidden or missing project as 404 and a visible non-owner as 403.
func (s *server) checkProjectAccessOwner(w http.ResponseWriter, by model.Actor, owner *string, err error) bool {
	if refusal := projectAccessOwnerRefusal(by, owner, err); refusal != nil {
		s.writeAccessError(w, refusal)
		return false
	}
	return true
}

// projectAccessOwnerRefusal is checkProjectAccessOwner's refusal, nil when by owns the project.
func projectAccessOwnerRefusal(by model.Actor, owner *string, err error) error {
	if err != nil {
		return err
	}
	if owner == nil || *owner != by.ID {
		return errorf(http.StatusForbidden, "PROJECT_OWNER_REQUIRED", "only the project's owner can change its access")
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
	if err := access.WriteWithBucket(ctx, s.begin, s.privateBucket(), func(tx pgx.Tx, bucket *access.BucketWrite) error {
		owner, err := access.LockForAccessWrite(ctx, tx, key, group, removed)
		if err := projectAccessOwnerRefusal(by, owner, err); err != nil {
			return err
		}
		answer, appended, err = write(ctx, tx, bucket, key)
		return err
	}); err != nil {
		s.writeAccessError(w, err)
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

type accessGroupsQuery struct {
	Limit int    `query:"limit"`
	After string `query:"after"`
}

const maxAccessGroupPage = 100

// listAccessGroups answers one page by name. Limited members cannot read the deployment's groups.
func (s *server) listAccessGroups(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	viewer, _ := store.ViewerFrom(ctx)
	if !viewer.Open {
		writeError(w, "FULL_MEMBER_REQUIRED", http.StatusForbidden, "only full members can list access groups")
		return
	}
	query := r.URL.Query()
	limit := maxAccessGroupPage
	if value, present, valid := parseQueryInt(query, "limit", 1, maxAccessGroupPage); present {
		if !valid {
			writeError(w, "INVALID_QUERY", http.StatusBadRequest, "limit must be one integer from 1 to 100")
			return
		}
		limit = value
	}
	after := query.Get("after")
	if values, present := query["after"]; present && (len(values) != 1 || !access.ValidGroupName(after)) {
		writeError(w, "INVALID_QUERY", http.StatusBadRequest, "after must be one group name")
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, err)
		return
	}
	page, err := access.ListGroups(ctx, pool, after, limit)
	if err != nil {
		s.writeAccessError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, page)
}

// checkAccessGroupOwner allows the caller to create a missing group, or to edit a group they own.
func checkAccessGroupOwner(ctx context.Context, q access.Querier, name, caller string, creating bool) (exists bool, err error) {
	var owner string
	err = q.QueryRow(ctx, `select owner from access_groups where name = $1`, name).Scan(&owner)
	if errors.Is(err, pgx.ErrNoRows) {
		if creating {
			return false, nil
		}
		return false, fmt.Errorf("%w: %s", access.ErrGroupNotFound, name)
	}
	if err != nil {
		return false, fmt.Errorf("read the owner of group %s: %w", name, err)
	}
	if owner != caller {
		return true, errorf(http.StatusForbidden, "GROUP_OWNER_REQUIRED", "only the group's owner can change it")
	}
	return true, nil
}

// writeAccessGroup rechecks ownership under the group-name lock before a write can touch hidden lists.
func (s *server) writeAccessGroup(w http.ResponseWriter, r *http.Request) {
	by, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	ctx, name := r.Context(), strings.TrimSpace(r.PathValue("name"))
	if !access.ValidGroupName(name) {
		s.writeAccessError(w, fmt.Errorf("%w: %q is no group name", access.ErrPrincipalInput, name))
		return
	}
	put := r.Method == http.MethodPut
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, err)
		return
	}
	if _, err := checkAccessGroupOwner(ctx, pool, name, by.ID, put); err != nil {
		s.writeAccessError(w, err)
		return
	}
	var input accessGroupInput
	if put {
		if err := decodeJSON(r, &input); err != nil {
			s.writeHandlerError(w, err)
			return
		}
		if input.Members == nil {
			writeError(w, "PROJECT_ACCESS_INPUT", http.StatusBadRequest, "members is required; use [] for an empty group")
			return
		}
	}
	var answer model.AccessGroup
	var appended []model.Event
	if err := access.WriteWithBucket(ctx, s.begin, s.privateBucket(), func(tx pgx.Tx, bucket *access.BucketWrite) error {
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
				return errorf(http.StatusBadRequest, "PROJECT_ACCESS_INPUT", "create the group before transferring it to another owner")
			}
		}
		// A group's owner can change the group even when another owner's private project lists it.
		return store.AsOwner(ctx, tx, func(tx pgx.Tx) error {
			if !put {
				events, err := access.DeleteGroup(ctx, tx, bucket, s.deps.Events, name, by)
				appended = events
				return err
			}
			group, event, err := access.PutGroup(ctx, tx, bucket, s.deps.Events, name, owner, input.Members, by)
			answer, appended = group, []model.Event{event}
			return err
		})
	}); err != nil {
		s.writeAccessError(w, err)
		return
	}
	s.publish(ctx, appended...)
	if !put {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}

// writeAccessError maps refusals from the access store to their public codes.
func (s *server) writeAccessError(w http.ResponseWriter, err error) {
	for _, refusal := range []struct {
		match  error
		code   string
		status int
	}{
		{access.ErrProjectNotFound, "PROJECT_NOT_FOUND", http.StatusNotFound},
		{access.ErrGroupNotFound, "GROUP_NOT_FOUND", http.StatusNotFound},
		{access.ErrOwnerNotAllowed, "OWNER_NOT_ALLOWED", http.StatusBadRequest},
		{access.ErrPrincipalInput, "PROJECT_ACCESS_INPUT", http.StatusBadRequest},
		{access.ErrVisibilityInput, "PROJECT_ACCESS_INPUT", http.StatusBadRequest},
		{access.ErrListFull, "ACCESS_LIST_FULL", http.StatusConflict},
		{access.ErrGroupFull, "GROUP_FULL", http.StatusConflict},
		{access.ErrGroupsPerOwnerFull, "CAP_EXCEEDED", http.StatusBadRequest},
		{store.ErrMachineLoginApprovalInFlight, "MACHINE_LOGIN_APPROVAL_IN_FLIGHT", http.StatusConflict},
		{access.ErrSlackChannelShared, "SLACK_CHANNEL_SHARED", http.StatusConflict},
		{privatebucket.ErrValueTooLarge, "PRIVATE_BUCKET_VALUE_TOO_LARGE", http.StatusUnprocessableEntity},
		{access.ErrBucketUnavailable, "PRIVATE_BUCKET_UNAVAILABLE", http.StatusServiceUnavailable},
	} {
		if errors.Is(err, refusal.match) {
			writeError(w, refusal.code, refusal.status, err.Error())
			return
		}
	}
	s.writeHandlerError(w, err)
}
