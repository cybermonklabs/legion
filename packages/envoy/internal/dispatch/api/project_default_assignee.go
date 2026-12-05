package api

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/inboxwrite"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A project's default assignee is the last step of the chain that decides who a question
// reaches (askedOfPersonExpression and defaultAssignee, issue_assignee.go): it names a person by
// lowercase email, and every project names one — the column refuses nothing
// (store/migrations/20261111210103_projects_default_assignee_not_null.up.sql) — so both routes
// below need the `person` scope, the gate GET /api/v1/users uses. That is deliberate and not an
// oversight to be tidied away: no credential the deployment configured — the shared token, a
// pod's — gains the power to move a project's default, however the architecture-source
// routes beside it are shaped. Such a credential acts for a machine and for no person; choosing
// which person a project's unowned work lands on is a person's call, which their own credential
// makes, and the only agent-visible effect is the assignee a create comes back with.
//
// Nothing here clears a default: a project always names somebody, so the write below moves the
// default from one person to another and refuses a body that names none.

type projectDefaultAssignee struct {
	Project  string `json:"project"`
	Assignee string `json:"assignee"`
}

// projectDefaultAssigneeUpdated is the payload of settings.project_default_assignee.updated:
// the stored row, plus the people whose lists the move changed. A project's default is the last
// step of the chain that decides who a question reaches (askedOfPersonExpression), so moving it
// takes every question on an issue nobody holds out of one person's Inbox and puts it into the
// other's, exactly as handing one question on moves a single row (api/ask_asked_of.go, which
// names its pair through movedLogins). ThreadLogins is the previous default and the new one,
// sorted and named once, and never null: a write that moved nothing between two people - a PUT
// naming the person the project already defaults to - names that one person once, since
// movedLogins carries each login no more than once.
type projectDefaultAssigneeUpdated struct {
	projectDefaultAssignee
	ThreadLogins []string `json:"thread_logins"`
}

// listProjectDefaultAssignees answers every project with the person it defaults to, by project
// key: the Settings page's one read. Every project is listed, because every project names a
// default, and no project at all is an empty list, never null.
func (s *server) listProjectDefaultAssignees(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.actingPerson(w, r); !ok {
		return
	}
	rows, err := s.deps.Store.Pool.Query(r.Context(), `
		select key, default_assignee
		from projects
		order by key
	`)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defaults, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (projectDefaultAssignee, error) {
		var entry projectDefaultAssignee
		err := row.Scan(&entry.Project, &entry.Assignee)
		return entry, err
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, defaults)
}

// projectDefaultAssigneeInput is the body of PUT /api/v1/projects/{key}/default-assignee.
type projectDefaultAssigneeInput struct {
	// Assignee is required and names a person: a body whose assignee is absent, null or blank
	// is refused (400 INVALID_PROJECT, putProjectDefaultAssignee below), because a project
	// always names the person its unowned work lands on.
	Assignee string `json:"assignee" required:"true"`
}

// putProjectDefaultAssignee moves a project's default assignee to another person. It needs the
// `person` scope, as the file's head says. Nothing clears a default: a body whose assignee is
// absent, null or blank is refused (400 INVALID_PROJECT), so neither a PUT of `{}` nor one of
// `{"assignee": null}` can leave a project naming nobody. A login that is not a person who has
// signed in is refused here (400 ASSIGNEE_NOT_ALLOWED) so a typo never becomes a stored
// default; a default left stale later by a restore or a direct write is still what a create
// and a question read, since the chain's last step reads the column as it stands.
//
// The event it appends names both people the move carried rows between
// (projectDefaultAssigneeUpdated), so each of their open Inboxes refreshes.
func (s *server) putProjectDefaultAssignee(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	key := r.PathValue("key")
	var input projectDefaultAssigneeInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	assignee, ok := s.allowedDefaultAssignee(w, r, "assignee", input.Assignee)
	if !ok {
		return
	}

	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	event, err := s.writeProjectDefaultAssignee(r.Context(), tx, actor, key, assignee)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(r.Context(), event)
	WriteJSON(w, http.StatusOK, projectDefaultAssignee{Project: key, Assignee: assignee})
}

// allowedDefaultAssignee is the login a write of a project's default assignee stores for the
// value it was sent in member, or false once it has written the refusal: a value that is blank is
// 400 INVALID_PROJECT, and one that is no person who has signed in 400 ASSIGNEE_NOT_ALLOWED
// (allowedLogin). PUT /api/v1/projects/{key}/default-assignee (assignee) and PATCH
// /api/v2/projects/{key} (default_assignee) hold the value to it alike.
func (s *server) allowedDefaultAssignee(w http.ResponseWriter, r *http.Request, member, sent string) (string, bool) {
	// encoding/json leaves the string empty for an absent key and for a null alike, and both
	// are the same refusal: a project names a person or the write does not happen.
	if strings.TrimSpace(sent) == "" {
		writeError(w, r, apicode.InvalidProject,
			member+" is required: a project always names the person its unowned work lands on, "+
				"so give a person's email; the default cannot be cleared")
		return "", false
	}
	assignee, err := s.allowedLogin(r.Context(), sent)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return "", false
	}
	return assignee, true
}

// writeProjectDefaultAssignee moves the project key's default assignee to assignee in tx and
// appends settings.project_default_assignee.updated, and under it the move of every open ask that
// falls through to the default (inboxwrite.QueueMoveWaiting), answering the event for the caller
// to publish once tx commits. An unknown project is pgx.ErrNoRows, before anything is written.
func (s *server) writeProjectDefaultAssignee(ctx context.Context, tx pgx.Tx, actor model.Actor, key, assignee string) (model.Event, error) {
	// The project's owner lock before its row's update, as every projects writer takes them
	// (createIssue, lockEventOwner): taking the row first and the lock at the append below would
	// wait, holding the row, on a create that holds the lock and waits for the row. The default
	// this write moves from is read under that lock, in the statement after it
	// (store.LockOwnerAndRead), in the transaction that replaces it: every writer of the default
	// takes this lock first, so two of these at once name the pair each really moved, and no row
	// lock is taken for it - the lock assigns no transaction id, and the update below is the
	// first statement that writes. An unknown project is 404 NOT_FOUND on /api/v1 (pgx.ErrNoRows,
	// writeHandlerError); PATCH /api/v2/projects/{key} reads the project before it calls this
	// (patchProjectV2) and refuses an unknown one there. Beside the default the read answers the
	// transaction's now(), the moment the event below is appended at, which the move's tuples
	// are dated at.
	var previous string
	var at time.Time
	if err := store.LockOwnerAndRead(ctx, tx, store.ProjectOwner(key), `
		select default_assignee, now() from projects where key = $1
	`, []any{key}, &previous, &at); err != nil {
		return model.Event{}, err
	}
	if _, err := tx.Exec(ctx, `update projects set default_assignee = $2 where key = $1`, key, assignee); err != nil {
		return model.Event{}, err
	}
	// Every open ask that falls through to the default now reaches the new default, who takes
	// part in its thread, and whoever its delivery stood to loses it - and their part in the
	// thread, where nothing of their own holds them there - under this write's event, queued in
	// that event's batch right after it, in the same statements however many asks it moves
	// (inboxwrite.QueueMoveWaiting). The project's owner lock is held exclusively since the first
	// read above, so a create that falls through to the default, which takes that lock shared
	// (inboxwrite.HoldDefault), committed before this write read anything or waits for it.
	return s.appendEventThen(ctx, tx, projectOwner(key).event(
		"settings.project_default_assignee.updated", actor, projectDefaultAssigneeUpdated{
			projectDefaultAssignee: projectDefaultAssignee{Project: key, Assignee: assignee},
			ThreadLogins:           movedLogins(nil, previous, assignee),
		},
	), func(b *store.WriteBatch) error {
		if previous == assignee {
			return nil
		}
		return inboxwrite.QueueMoveWaiting(b, inboxwrite.DefaultMoved(key, at, actor), graphstore.LatestEvent)
	})
}
