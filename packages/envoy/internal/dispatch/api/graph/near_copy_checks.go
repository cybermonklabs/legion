package graph

import (
	"context"

	"errors"
	"fmt"

	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const nearCopyChecksPageQuery = `
select ` + graphkit.NearCopyCheckColumns + `, null::text
  from near_copy_checks
 where project_key = $1
   and ($2::timestamptz is null or created_at >= $2)
   and ($3::timestamptz is null or created_at < $3)
   and ($4::timestamptz is null or (created_at, id) > ($4, $5::uuid))
 order by created_at, id
 limit $6`

func (s *Server) getNearCopyChecks(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	page := model.NearCopyChecksPage{
		Project: strings.TrimSpace(query.Get("project")),
		Checks:  []model.NearCopyCheck{},
	}
	if !core.ProjectKeyPattern.MatchString(page.Project) {
		core.WriteError(w, r, apicode.InvalidProject, core.ProjectKeyProblem("project", page.Project))
		return
	}
	from, to, err := core.ParseOptionalWindow(query)
	if err != nil {
		core.WriteError(w, r, apicode.InvalidQuery, err.Error())
		return
	}
	page.From, page.To = from, to
	project := page.Project
	if !core.ProjectSeen(r.Context())(project) {
		project = ""
	}
	limit, err := core.ParseEventLimit(query.Get("limit"), graphkit.NearCopyChecksPageMax)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var afterAt *time.Time
	var afterID *string
	if raw := strings.TrimSpace(query.Get("after")); raw != "" {
		parsed, err := uuid.Parse(raw)
		if err != nil {
			core.WriteError(w, r, apicode.InvalidQuery, fmt.Sprintf("after %q is not a near-copy check id", raw))
			return
		}
		id := parsed.String()
		var at time.Time
		err = pool.QueryRow(r.Context(), `
			select created_at from near_copy_checks where id = $1::uuid and project_key = $2
		`, id, project).Scan(&at)
		if errors.Is(err, pgx.ErrNoRows) {
			core.WriteError(w, r, apicode.InvalidQuery,
				fmt.Sprintf("after %s is no near-copy check of project %s", raw, page.Project))
			return
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		afterAt, afterID = &at, &id
	}
	rows, err := pool.Query(r.Context(), nearCopyChecksPageQuery,
		project, page.From, page.To, afterAt, afterID, limit+1)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var check model.NearCopyCheck
		if err := graphkit.ScanNearCopyCheck(rows, &check); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		page.Checks = append(page.Checks, check)
	}
	if err := rows.Err(); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if len(page.Checks) > limit {
		page.Checks = page.Checks[:limit]
		next := page.Checks[limit-1].ID
		page.NextAfter = &next
	}
	if err := graphkit.ProjectNearCopyParents(r.Context(), pool, page.Checks); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, page)
}

func (s *Server) getNearCopyCheck(w http.ResponseWriter, r *http.Request) {
	if !core.RequireUUIDPath(w, r, "near_copy_check", apicode.NearCopyCheckIDInput) {
		return
	}
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	id := r.PathValue("id")
	check, err := readNearCopyCheck(r.Context(), pool, id)
	if errors.Is(err, pgx.ErrNoRows) {
		core.WriteError(w, r, apicode.NearCopyCheckNotFound, "near-copy check "+id+" not found")
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, check)
}

func readNearCopyCheck(ctx context.Context, q store.Queryer, id string) (model.NearCopyCheck, error) {
	var checks [1]model.NearCopyCheck
	err := graphkit.ScanNearCopyCheck(q.QueryRow(ctx, `
		select `+graphkit.NearCopyCheckColumns+`, spec from near_copy_checks where id = $1::uuid
	`, id), &checks[0])
	if err != nil {
		return model.NearCopyCheck{}, err
	}
	if !core.ProjectSeen(ctx)(checks[0].Project) {
		return model.NearCopyCheck{}, pgx.ErrNoRows
	}
	if err := graphkit.ProjectNearCopyParents(ctx, q, checks[:]); err != nil {
		return model.NearCopyCheck{}, err
	}
	return checks[0], nil
}

var NearCopyOutcomes = []string{graphkit.NearCopyRefused, graphkit.NearCopyForced, graphkit.NearCopyNudged, graphkit.NearCopyPassed, graphkit.NearCopyNotMade}

var NearCopyNotMadeReasons = []string{graphkit.NearCopyNotMadeBound, graphkit.NearCopyNotMadeFailed, graphkit.NearCopyNotMadeUnrecorded}

var NearCopyReadStages = []string{graphkit.NearCopyStageConnect, graphkit.NearCopyStageTerms, graphkit.NearCopyStageKeys, graphkit.NearCopyStageScore}
