//go:build testhooks

package api

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// githubAgeInput changes only a durable timestamp. It never updates a process's hot caches.
type githubAgeInput struct {
	Kind         string `json:"kind" enum:"visibility,proof,denial,token,pending_link,read_claim"`
	Repository   string `json:"repository,omitempty"`
	GitHubUserID string `json:"github_user_id,omitempty"`
	Person       string `json:"person,omitempty"`
	AgeMS        *int64 `json:"age_ms,omitempty"`
	ExpiresInMS  *int64 `json:"expires_in_ms,omitempty"`
}

type githubAuthorityQuery struct {
	Kind         string `query:"kind" enum:"visibility,proof,generation"`
	Repository   string `query:"repository"`
	GitHubUserID string `query:"github_user_id"`
}

type githubAuthorityAnswer struct {
	ValidatedAtMS *int64  `json:"validated_at_ms,omitempty"`
	Generation    *string `json:"generation,omitempty"`
}

func (s *server) ageGitHubState(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	var input githubAgeInput
	if err := decodeJSONTestHook(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var statement string
	var args []any
	id, idErr := strconv.ParseInt(input.GitHubUserID, 10, 64)
	age := input.AgeMS
	invalid := func() {
		writeError(w, r, apicode.InvalidBody, "supply the kind and its repository, user, person and time fields")
	}
	if input.Kind != "token" && input.Kind != "read_claim" && (age == nil || *age < 0) {
		invalid()
		return
	}
	switch input.Kind {
	case "visibility":
		if input.Repository == "" {
			invalid()
			return
		}
		statement = `update github_repository_visibility set validated_at = now() - ($2::double precision / 1000) * interval '1 second' where repository = $1`
		args = []any{input.Repository, *age}
	case "proof", "denial":
		if input.Repository == "" {
			invalid()
			return
		}
		if input.GitHubUserID == "" && input.Kind == "denial" {
			statement = `update github_repository_visibility set validated_at = now() - ($2::double precision / 1000) * interval '1 second' where repository = $1 and visibility = ''`
			args = []any{input.Repository, *age}
		} else {
			if idErr != nil || id <= 0 {
				invalid()
				return
			}
			statement = `update github_reader_proofs set validated_at = now() - ($3::double precision / 1000) * interval '1 second'
				where repository = $1 and github_user_id = $2 and granted = $4`
			args = []any{input.Repository, id, *age, input.Kind == "proof"}
		}
	case "token":
		if idErr != nil || id <= 0 || input.ExpiresInMS == nil {
			invalid()
			return
		}
		statement = `update github_connections set access_expires_at = now() + ($2::double precision / 1000) * interval '1 second'
			where github_user_id = $1 and state = 'connected'`
		args = []any{id, *input.ExpiresInMS}
	case "pending_link":
		if input.Person == "" {
			invalid()
			return
		}
		statement = `update github_pending_links set created_at = now() - ($2::double precision / 1000) * interval '1 second' where person = $1`
		args = []any{input.Person, *age}
	case "read_claim":
		if input.Repository == "" {
			invalid()
			return
		}
		statement = `update github_read_claims set lease_until = now() where repository = $1`
		args = []any{input.Repository}
	default:
		invalid()
		return
	}
	// In a transaction of the shared pool, as every write a keyed request makes is, so the
	// request's commit mark hooks it (markRequestKeyCommitted).
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	tag, err := tx.Exec(r.Context(), statement, args...)
	if err == nil {
		err = tx.Commit(r.Context())
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		writeError(w, r, apicode.NothingToAge, "no matching durable GitHub state exists")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) getGitHubAuthority(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	query := r.URL.Query()
	repository, kind := query.Get("repository"), query.Get("kind")
	if repository == "" {
		writeError(w, r, apicode.InvalidQuery, "repository is required")
		return
	}
	if kind == "generation" {
		var generation string
		err := pool.QueryRow(r.Context(), `select coalesce((select generation from github_repository_generations where repository = $1), 0)::text`, repository).Scan(&generation)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, githubAuthorityAnswer{Generation: &generation})
		return
	}
	var validated time.Time
	switch kind {
	case "visibility":
		err = pool.QueryRow(r.Context(), `select validated_at from github_repository_visibility where repository = $1`, repository).Scan(&validated)
	case "proof":
		id, parseErr := strconv.ParseInt(query.Get("github_user_id"), 10, 64)
		if parseErr != nil || id <= 0 {
			writeError(w, r, apicode.InvalidQuery, "github_user_id must be a positive decimal id")
			return
		}
		err = pool.QueryRow(r.Context(), `select p.validated_at from github_reader_proofs p
			join github_connections c on c.issuer = p.issuer and c.subject = p.subject and c.github_user_id = p.github_user_id
			and c.connection_generation = p.connection_generation and c.token_generation = p.token_generation
			where p.repository = $1 and p.github_user_id = $2 and p.granted order by p.validated_at desc limit 1`, repository, id).Scan(&validated)
	default:
		writeError(w, r, apicode.InvalidQuery, "kind must be visibility, proof or generation")
		return
	}
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, r, apicode.NotFound, "no matching durable GitHub authority exists")
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	ms := validated.UnixMilli()
	WriteJSON(w, http.StatusOK, githubAuthorityAnswer{ValidatedAtMS: &ms})
}
