package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type repositoryJoinInput struct {
	Repository json.RawMessage `json:"repository" required:"true"`
}

type repositoryJoinConfirmationInput struct {
	Repository  json.RawMessage `json:"repository" required:"true"`
	RequestedAt json.RawMessage `json:"requested_at" required:"true"`
	Count       json.RawMessage `json:"count" required:"true"`
}

type repositoryJoinConfirmationAnswer struct {
	Project     string    `json:"project"`
	Repository  string    `json:"repository"`
	RequestedAt string    `json:"requested_at"`
	Stopper     string    `json:"stopper"`
	Count       int32     `json:"count"`
	ConfirmedAt time.Time `json:"confirmed_at"`
}

func (s *server) postRepositoryJoin(w http.ResponseWriter, r *http.Request) {
	ctx, key := r.Context(), r.PathValue("key")
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// This read precedes every join lookup, including the repeated-request path.
	closed, err := access.ProjectClosed(ctx, pool, key)
	if err != nil {
		s.writePrivacyError(w, r, privacyProjectError(key, err))
		return
	}
	if !s.requireAuthenticated(w, r) {
		return
	}
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	repository, provided, err := parseIssueRepo(v2Body[repositoryJoinInput](r).Repository, "repository", apicode.RepositoryJoinInput)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !provided || repository == nil {
		writeError(w, r, apicode.RepositoryJoinInput, "repository must be one owner/name string")
		return
	}
	repository = s.renamedRepo(repository)
	if !closed {
		writeError(w, r, apicode.ProjectPublic, "a public project needs no repository join")
		return
	}
	id, err := s.verifiedRepositoryID(ctx, *repository)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	by := actor.ID
	if by == "" && actor.Owner != nil {
		by = *actor.Owner
	}
	if by == "" && actor.Service != nil {
		by = *actor.Service
	}
	status := http.StatusCreated
	var answer access.RepositoryJoin
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := access.LockForAccessWrite(ctx, tx, key, "", ""); err != nil {
			return privacyProjectError(key, err)
		}
		closed, err := access.ProjectClosed(ctx, tx, key)
		if err != nil {
			return err
		}
		if !closed {
			return errorf(apicode.ProjectPublic, "project %s returned to public; no join was recorded", key)
		}
		var admitted bool
		if err := tx.QueryRow(ctx, `select exists(select 1 from project_repository_admissions where project_key=$1 and repository=$2 and repository_id=$3)`, key, *repository, id).Scan(&admitted); err != nil {
			return err
		}
		if admitted {
			return errorf(apicode.RepositoryAlreadyAdmitted, "repository %s with id %d is already admitted to project %s", *repository, id, key)
		}
		var requested time.Time
		err = tx.QueryRow(ctx, `insert into project_repository_joins(project_key,repository,repository_id,requested_by)
			values($1,$2,$3,$4) on conflict(project_key,repository,repository_id) do nothing returning requested_at`, key, *repository, id, by).Scan(&requested)
		if errors.Is(err, pgx.ErrNoRows) {
			status = http.StatusOK
		} else if err != nil {
			return err
		}
		joins, err := access.RepositoryJoins(ctx, tx, key, s.repositoryStopperNames())
		if err != nil {
			return err
		}
		for _, join := range joins {
			if join.Repository == *repository && join.RepositoryID == id {
				answer = join
				answer.Project = key
				return nil
			}
		}
		return errors.New("inserted repository join was not readable in its transaction")
	})
	if err != nil {
		s.writePrivacyError(w, r, err)
		return
	}
	WriteJSON(w, status, answer)
}

func (s *server) putRepositoryJoinConfirmation(w http.ResponseWriter, r *http.Request) {
	by, err := s.confirmationSubject(r, "join")
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	input := v2Body[repositoryJoinConfirmationInput](r)
	repository, provided, err := parseIssueRepo(input.Repository, "repository", apicode.ClosingConfirmationInput)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !provided || repository == nil {
		writeError(w, r, apicode.ClosingConfirmationInput, "repository must be one owner/name string")
		return
	}
	repository = s.renamedRepo(repository)
	requested, err := privacyTimestamp(input.RequestedAt, "requested_at", true)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	count, err := privacyInventory(input.Count, "count")
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if s.deps.System == nil || s.deps.System.Pool == nil {
		writeError(w, r, apicode.DatabaseUnavailable, "database unavailable")
		return
	}
	ctx, key, stopper := r.Context(), r.PathValue("key"), r.PathValue("stopper")
	answer := repositoryJoinConfirmationAnswer{Project: key, Repository: *repository, RequestedAt: requested.Format(access.RepositoryTimeLayout), Stopper: stopper, Count: *count}
	err = pgx.BeginFunc(ctx, s.deps.System.Pool, func(tx pgx.Tx) error {
		if err := store.LockOwner(ctx, tx, store.ProjectOwner(key)); err != nil {
			return err
		}
		var exists bool
		if err := tx.QueryRow(ctx, `select exists(select 1 from project_repository_joins where project_key=$1 and repository=$2 and requested_at=$3)`, key, *repository, requested).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return errorf(apicode.RepositoryJoinNotFound, "no open join of repository %s in project %s was requested at %s", *repository, key, answer.RequestedAt)
		}
		return tx.QueryRow(ctx, `insert into project_repository_join_confirmations(project_key,repository,requested_at,stopper,count,confirmed_by)
			values($1,$2,$3,$4,$5,$6) on conflict(project_key,repository,requested_at,stopper) do update set count=excluded.count,
			confirmed_at=statement_timestamp(),confirmed_by=excluded.confirmed_by returning confirmed_at`, key, *repository, requested, stopper, *count, by).Scan(&answer.ConfirmedAt)
	})
	if err != nil {
		s.writePrivacyError(w, r, err)
		return
	}
	answer.ConfirmedAt = answer.ConfirmedAt.UTC()
	WriteJSON(w, http.StatusOK, answer)
}
