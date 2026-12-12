package api

import (
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The access test hook, mounted only under Deps.TestHooksEnabled. POST
// /api/v1/live/_test/access runs one write of who may see what, the access package's own (no
// route of the API writes these yet), in one transaction with the process's event broker, and
// publishes the event it appended once it commits: a project's visibility (op visibility), a
// person or a group on its access list (add, remove), a group made or written again with its
// members (group_put), a group deleted (group_delete), and the two rows the session clause reads
// (access.SessionClause): the pair that places a session in a project (session_project) and the
// row that says those pairs are filled (session_projects_filled), which append no event and
// announce the change on events.SessionAccessChannel as every writer of a session's access does.
// A browser row and a Go test change a reader's access through it, as a person's write would.
//
// Each op takes the locks its write's own rule names before it reads what it would change - a
// group's name, then the project's owner lock (access.LockForAccessWrite), the lock every append
// of a project event takes (events.Broker.LockOwners) - and writes only where the store differs
// from what it asks, answering written false and appending nothing where it does not. So the
// harness's proxy, which copies each /_test/ request to the second process (e2e), appends no
// second event: the copy finds the change made. The hook acts on the process the request lands on
// and is not fanned out (runTestHookEverywhere): the store is every process's.

// The ops of the access test hook.
const (
	accessHookVisibility    = "visibility"
	accessHookAdd           = "add"
	accessHookRemove        = "remove"
	accessHookSessionProj   = "session_project"
	accessHookSessionFilled = "session_projects_filled"
	accessHookGroupPut      = "group_put"
	accessHookGroupDelete   = "group_delete"
)

// accessHookInput is the body of POST /api/v1/live/_test/access: the op, and what it names.
type accessHookInput struct {
	// Op is visibility, add, remove, session_project, session_projects_filled, group_put or
	// group_delete.
	Op string `json:"op" required:"true"`
	// Project is the project of visibility, add, remove and session_project.
	Project string `json:"project,omitempty"`
	// Visibility is visibility's new visibility: public or private.
	Visibility string `json:"visibility,omitempty"`
	// Kind and Principal are what add and remove name on the project's access list: a person by
	// their email, or a group by its name.
	Kind      string `json:"kind,omitempty"`
	Principal string `json:"principal,omitempty"`
	// Session is the session session_project places in the project.
	Session string `json:"session,omitempty"`
	// Group is the group group_put writes and group_delete deletes, and Members group_put's
	// members, each a person's email; a group group_put makes is owned by the caller.
	Group   string   `json:"group,omitempty"`
	Members []string `json:"members,omitempty"`
}

// accessHookAnswer is what POST /api/v1/live/_test/access answers: whether it wrote, which it does
// only where the store differed from what the op asks.
type accessHookAnswer struct {
	Written bool `json:"written"`
}

// postAccessHook is POST /api/v1/live/_test/access: it runs the op its body names on this process,
// as the person who calls it, and answers whether it wrote. Test-only: mounted only under
// Deps.TestHooksEnabled.
func (s *server) postAccessHook(w http.ResponseWriter, r *http.Request) {
	caller, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	var input accessHookInput
	if err := decodeJSONTestHook(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(r.Context()) }()
	written, err := s.writeAccessHook(r, tx, caller, input)
	if err == nil {
		err = tx.Commit(r.Context())
	}
	if err != nil {
		writeAccessHookError(w, r, s, err)
		return
	}
	s.publish(r.Context(), written...)
	WriteJSON(w, http.StatusOK, accessHookAnswer{Written: written != nil})
}

// errAccessHookInput refuses a body that names no op, or an op without what it needs.
var errAccessHookInput = errors.New("want {op: visibility, add, remove, session_project, session_projects_filled, group_put or group_delete, and what it names}")

// writeAccessHook runs input's op in tx as caller, and answers the events it appended, nil where it
// wrote nothing, and an empty list where it wrote a row that appends no event.
func (s *server) writeAccessHook(r *http.Request, tx pgx.Tx, caller model.Actor, input accessHookInput) ([]model.Event, error) {
	ctx := r.Context()
	broker := s.deps.Events
	switch input.Op {
	case accessHookVisibility:
		if _, err := access.LockForAccessWrite(ctx, tx, input.Project, "", ""); err != nil {
			return nil, err
		}
		var visibility string
		if err := tx.QueryRow(ctx, `select visibility from projects where key = $1`, input.Project).Scan(&visibility); err != nil {
			return nil, err
		}
		if visibility == input.Visibility {
			return nil, nil
		}
		_, event, err := access.SetVisibility(ctx, tx, broker, input.Project, input.Visibility, caller)
		return []model.Event{event}, err
	case accessHookAdd, accessHookRemove:
		name, err := accessHookPrincipal(input.Kind, input.Principal)
		if err != nil {
			return nil, err
		}
		group, removed := "", ""
		if input.Kind == access.PrincipalGroup {
			group = name
		} else if input.Op == accessHookRemove {
			removed = name
		}
		if _, err := access.LockForAccessWrite(ctx, tx, input.Project, group, removed); err != nil {
			return nil, err
		}
		var listed bool
		if err := tx.QueryRow(ctx, `
			select exists (select 1 from project_access where project_key = $1 and principal_kind = $2 and principal = $3)
		`, input.Project, input.Kind, name).Scan(&listed); err != nil {
			return nil, err
		}
		if listed == (input.Op == accessHookAdd) {
			return nil, nil
		}
		write := access.AddPrincipal
		if input.Op == accessHookRemove {
			write = access.RemovePrincipal
		}
		_, event, err := write(ctx, tx, broker, input.Project, input.Kind, name, caller)
		return []model.Event{event}, err
	case accessHookSessionProj:
		if input.Session == "" || input.Project == "" {
			return nil, errAccessHookInput
		}
		return accessHookRow(r, tx, `
			insert into session_projects (session_id, project_key)
			select $1, $2 where not exists (
				select 1 from session_projects where session_id = $1 and project_key = $2)
			returning 1`, input.Session, input.Project)
	case accessHookSessionFilled:
		return accessHookRow(r, tx, `
			insert into session_projects_filled (filled_at)
			select now() where not exists (select 1 from session_projects_filled)
			returning 1`)
	case accessHookGroupPut:
		if err := access.LockGroupName(ctx, tx, input.Group); err != nil {
			return nil, err
		}
		owner := caller.ID
		if caller.Owner != nil {
			owner = *caller.Owner
		}
		held, err := access.ReadGroup(ctx, tx, input.Group)
		switch {
		case errors.Is(err, access.ErrGroupNotFound):
		case err != nil:
			return nil, err
		default:
			members := make([]string, 0, len(input.Members))
			for _, member := range input.Members {
				members = append(members, model.CanonicalLogin(member))
			}
			slices.Sort(members)
			if slices.Equal(slices.Compact(members), held.Members) {
				return nil, nil
			}
			owner = held.Owner
		}
		_, event, err := access.PutGroup(ctx, tx, broker, input.Group, owner, input.Members, caller)
		return []model.Event{event}, err
	case accessHookGroupDelete:
		if err := access.LockGroupName(ctx, tx, input.Group); err != nil {
			return nil, err
		}
		if _, err := access.ReadGroup(ctx, tx, input.Group); errors.Is(err, access.ErrGroupNotFound) {
			return nil, nil
		} else if err != nil {
			return nil, err
		}
		return access.DeleteGroup(ctx, tx, broker, input.Group, caller)
	}
	return nil, errAccessHookInput
}

// accessHookPrincipal is the stored form of the principal add and remove name: a person's
// canonical email (access.PersonPrincipal), or a group's name.
func accessHookPrincipal(kind, principal string) (string, error) {
	switch kind {
	case access.PrincipalPerson:
		return access.PersonPrincipal(principal)
	case access.PrincipalGroup:
		name := strings.TrimSpace(principal)
		if !access.ValidGroupName(name) {
			return "", access.ErrPrincipalInput
		}
		return name, nil
	}
	return "", access.ErrPrincipalInput
}

// accessHookRow runs statement, an insert that returns a row only where it wrote one, and, where
// it wrote, announces the change of a session's access in tx (events.SessionAccessChannel), as
// every writer of what the session clause reads does. It answers an empty list where it wrote and
// nil where it did not.
func accessHookRow(r *http.Request, tx pgx.Tx, statement string, args ...any) ([]model.Event, error) {
	rows, err := tx.Query(r.Context(), statement, args...)
	if err != nil {
		return nil, err
	}
	wrote := rows.Next()
	rows.Close()
	if err := rows.Err(); err != nil || !wrote {
		return nil, err
	}
	if _, err := tx.Exec(r.Context(), `select `+events.AnnounceSessionAccess); err != nil {
		return nil, err
	}
	return []model.Event{}, nil
}

// writeAccessHookError answers err: a project or group the op names that no row holds is 404, a
// refusal of what the op names 400 INVALID_BODY naming it, anything else the handler's error.
func writeAccessHookError(w http.ResponseWriter, r *http.Request, s *server, err error) {
	switch {
	case errors.Is(err, access.ErrProjectNotFound), errors.Is(err, pgx.ErrNoRows):
		writeError(w, r, apicode.ProjectNotFound, err.Error())
	case errors.Is(err, access.ErrGroupNotFound):
		writeError(w, r, apicode.NotFound, err.Error())
	case errors.Is(err, errAccessHookInput), errors.Is(err, access.ErrPrincipalInput), errors.Is(err, access.ErrVisibilityInput),
		errors.Is(err, access.ErrOwnerNotAllowed), errors.Is(err, access.ErrGroupMemberRestricted), errors.Is(err, access.ErrListFull),
		errors.Is(err, access.ErrGroupFull), errors.Is(err, access.ErrGroupsPerOwnerFull):
		writeError(w, r, apicode.InvalidBody, err.Error())
	default:
		s.writeHandlerError(w, r, err)
	}
}
