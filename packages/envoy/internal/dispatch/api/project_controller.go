package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const projectControllerChanged = "project.controller_changed"

type projectControllerRecord struct {
	Session   *string    `json:"session"`
	WrittenAt *time.Time `json:"written_at"`
}

type projectControllerInput struct {
	Session json.RawMessage `json:"session" required:"true"`
	Actor   *model.Actor    `json:"actor"`
}

type projectControllerChange struct {
	PreviousSession *string    `json:"previous_session"`
	Session         *string    `json:"session"`
	WrittenAt       *time.Time `json:"written_at"`
}

func readProjectController(ctx context.Context, q queryer, key string) (projectControllerRecord, bool, error) {
	var record projectControllerRecord
	var private bool
	err := q.QueryRow(ctx, `
		select p.visibility = 'private', c.session, c.written_at
		from projects p left join project_controllers c on c.project_key = p.key
		where p.key = $1
	`, key).Scan(&private, &record.Session, &record.WrittenAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return projectControllerRecord{}, false, errProjectNotFound()
	}
	return record, private, err
}

func (s *server) getProjectController(w http.ResponseWriter, r *http.Request) {
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	ctx := r.Context()
	// Resolve visibility and read the binding from the same fresh snapshot.
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	key := r.PathValue("key")
	viewer, err := access.Resolve(ctx, tx, actor)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !slices.Contains(viewer.Sees, key) {
		s.writeHandlerError(w, r, errProjectNotFound())
		return
	}
	record, _, err := readProjectController(ctx, tx, key)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	WriteJSON(w, http.StatusOK, record)
}

func (s *server) putProjectController(w http.ResponseWriter, r *http.Request) {
	input := v2Body[projectControllerInput](r)
	var session *string
	if len(input.Session) == 0 || json.Unmarshal(input.Session, &session) != nil ||
		(session != nil && (strings.TrimSpace(*session) == "" || strings.TrimSpace(*session) != *session)) {
		writeError(w, r, apicode.InvalidProject, "session must be a non-empty session ID or null")
		return
	}

	writer, err := s.requestWriter(r, input.Actor)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	key := r.PathValue("key")
	if session != nil && (!writer.actor.Proven || !credentialProvesSession(writer.actor) ||
		writer.actor.ID != legionDaemonSessionPrefix+key || writer.callerProject != key ||
		!writer.credential.Holds(model.ScopeLegionStatus)) {
		writeError(w, r, apicode.RoleHolderForbidden,
			"only this project's Legion daemon can publish a controller, with its own broker credential holding legion-status")
		return
	}

	ctx := r.Context()
	stored, err := s.storeProjectController(ctx, key, writer, session)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, stored)
}

func (s *server) storeProjectController(ctx context.Context, key string, writer issueWriter, session *string) (projectControllerRecord, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return projectControllerRecord{}, err
	}
	defer tx.Rollback(ctx)
	if err := store.LockOwner(ctx, tx, store.ProjectOwner(key)); err != nil {
		return projectControllerRecord{}, err
	}
	before, private, err := readProjectController(ctx, tx, key)
	if err != nil {
		return projectControllerRecord{}, err
	}
	// Match the project write gate under the owner's lock as well: a visibility change
	// between the gate and this write must not allow a foreign scoped credential to clear it.
	if writer.callerProject != "" && !access.CredentialCovers(access.Credential{Listed: []string{writer.callerProject}}, key, private) {
		return projectControllerRecord{}, outsideProjectScopeError(writer.callerProject)
	}
	if stringPointersEqual(before.Session, session) {
		return before, nil
	}
	stored := projectControllerRecord{Session: session}
	if err := tx.QueryRow(ctx, `
		insert into project_controllers (project_key, session, written_at)
		values ($1, $2, clock_timestamp())
		on conflict (project_key) do update
		set session = excluded.session, written_at = excluded.written_at
		returning written_at
	`, key, session).Scan(&stored.WrittenAt); err != nil {
		return projectControllerRecord{}, fmt.Errorf("store the controller of %s: %w", key, err)
	}
	event, err := s.appendEvent(ctx, tx, projectOwner(key).event(projectControllerChanged, writer.actor, projectControllerChange{
		PreviousSession: before.Session, Session: stored.Session, WrittenAt: stored.WrittenAt,
	}))
	if err != nil {
		return projectControllerRecord{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return projectControllerRecord{}, err
	}
	s.publish(ctx, event)
	return stored, nil
}

func canUseControllerRole(writer issueWriter, project string) bool {
	return writer.actor.Proven && credentialProvesSession(writer.actor) &&
		(writer.callerProject == "" || writer.callerProject == project)
}

// controllerP0Select is indexed by the written issue's project ($1). The session ($2)
// is the credential's own. In a transaction the row lock orders a grant against
// replacement and clear. Preflight takes no lock and grants no authority to a write.
func controllerP0Select(q queryer) string {
	const statement = `select 1 from project_controllers where project_key = $1 and session = $2`
	if _, committing := q.(pgx.Tx); committing {
		return statement + ` for share`
	}
	return statement
}
