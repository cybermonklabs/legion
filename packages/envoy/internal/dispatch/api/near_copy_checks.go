package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	nearCopyRefused = "refused"
	nearCopyForced  = "forced"
	nearCopyNudged  = "nudged"
	nearCopyPassed  = "passed"
	nearCopyNotMade = "not_made"
)

var NearCopyOutcomes = []string{nearCopyRefused, nearCopyForced, nearCopyNudged, nearCopyPassed, nearCopyNotMade}

const (
	nearCopyNotMadeBound      = "bound"
	nearCopyNotMadeFailed     = "failed"
	nearCopyNotMadeUnrecorded = "unrecorded"
)

var NearCopyNotMadeReasons = []string{nearCopyNotMadeBound, nearCopyNotMadeFailed, nearCopyNotMadeUnrecorded}

const (
	nearCopyStageConnect = "connect"
	nearCopyStageTerms   = "terms"
	nearCopyStageKeys    = "keys"
	nearCopyStageScore   = "score"
)

var NearCopyReadStages = []string{nearCopyStageConnect, nearCopyStageTerms, nearCopyStageKeys, nearCopyStageScore}

const nearCopyRecordTimeout = time.Second

const nearCopyChecksPageMax = 1000

type nearCopyCheck struct {
	outcome    string
	reason     string
	force      bool
	candidates []scoredDuplicate
	readMS     *int
	readStage  string
}

type nearCopyCheckRow struct {
	id         string
	project    string
	actor      model.Actor
	title      string
	spec       string
	parent     string
	issue      string
	specSHA256 string
	candidates []byte
	encodeErr  error
}

func newNearCopyCheckRow(id, project string, actor model.Actor, title, spec, parent string, check *nearCopyCheck) nearCopyCheckRow {
	candidates := make([]model.NearCopyCheckCandidate, 0, len(check.candidates))
	for _, candidate := range check.candidates {
		candidates = append(candidates, model.NearCopyCheckCandidate{
			Key: candidate.Key, Title: candidate.Title, Score: candidate.Score,
		})
	}
	encoded, err := encodeJSON(candidates)
	sum := sha256.Sum256([]byte(spec))
	return nearCopyCheckRow{
		id: id, project: project, actor: actor, title: title, spec: spec, parent: parent,
		specSHA256: hex.EncodeToString(sum[:]), candidates: encoded, encodeErr: err,
	}
}

const nearCopyCheckInsert = `
	insert into near_copy_checks
		(id, project_key, actor_kind, actor_id, outcome, reason, force, title, spec, spec_sha256,
		 parent_key, issue_key, candidates, refuse_score, nudge_score, build_commit, read_ms, read_stage)
	values ($1::uuid, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18)
	on conflict (id) do update
	   set outcome = excluded.outcome, reason = excluded.reason, spec = excluded.spec,
	       issue_key = excluded.issue_key, candidates = excluded.candidates
	 where near_copy_checks.outcome = 'refused' and excluded.outcome <> 'refused'
	returning id::text
`

func (s *server) newNearCopyRowID() string {
	if s.nearCopyRowID != nil {
		return s.nearCopyRowID()
	}
	return uuid.NewString()
}

func (s *server) writeNearCopyCheck(ctx context.Context, q queryer, row nearCopyCheckRow, check *nearCopyCheck) error {
	if row.encodeErr != nil {
		return row.encodeErr
	}
	var spec any
	if check.outcome == nearCopyRefused {
		spec = row.spec
	}
	var written string
	err := q.QueryRow(ctx, nearCopyCheckInsert,
		row.id, row.project, row.actor.Kind, row.actor.ID, check.outcome, nullableText(check.reason),
		check.force, row.title, spec, row.specSHA256, nullableText(row.parent),
		nullableText(row.issue), row.candidates, duplicateRefuseScore, duplicateNudgeScore,
		nullableText(s.deps.BuildCommit), check.readMS, nullableText(check.readStage),
	).Scan(&written)
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	var outcome string
	var reason, issue *string
	if err := q.QueryRow(ctx, `
		select outcome, reason, issue_key from near_copy_checks where id = $1::uuid
	`, row.id).Scan(&outcome, &reason, &issue); err != nil {
		return fmt.Errorf("near_copy_checks row %s took no write and could not be read back: %w", row.id, err)
	}
	if outcome != check.outcome || deref(reason) != check.reason || deref(issue) != row.issue {
		return fmt.Errorf("near_copy_checks row %s already holds another answer (%s)", row.id, outcome)
	}
	return nil
}

func (s *server) writeNearCopyCheckApart(ctx context.Context, row nearCopyCheckRow, check *nearCopyCheck) error {
	tx, err := s.deps.Store.Pool.Begin(store.WithoutBeforeCommit(ctx))
	if err != nil {
		return fmt.Errorf("begin the near_copy_checks row %s: %w", row.id, err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if err := s.writeNearCopyCheck(ctx, tx, row, check); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *server) recordNearCopyRefusal(ctx context.Context, row nearCopyCheckRow, check *nearCopyCheck) bool {
	ctx, cancel := s.clock().WithTimeout(context.WithoutCancel(ctx), nearCopyRecordTimeout)
	defer cancel()
	if err := s.writeNearCopyCheckApart(ctx, row, check); err != nil {
		slog.Warn("dispatch: the near-copy refusal's record was not written, so the create goes in unrecorded",
			"project", row.project, "id", row.id, "error", err)
		return false
	}
	return true
}

func (s *server) recordNearCopyCheck(ctx context.Context, row nearCopyCheckRow, check *nearCopyCheck) {
	if check == nil {
		return
	}
	write := func(ctx context.Context) error { return s.writeNearCopyCheckApart(ctx, row, check) }
	first, cancel := s.clock().WithTimeout(context.WithoutCancel(ctx), nearCopyRecordTimeout)
	err := write(first)
	cancel()
	if err == nil {
		return
	}
	s.retryRecord(err, write, "dispatch: the near-copy check's record was not written",
		"project", row.project, "outcome", check.outcome, "issue", row.issue, "id", row.id)
}

const nearCopyCheckColumns = `id::text, created_at, project_key, actor_kind, actor_id, outcome, reason,
       force, title, spec_sha256, parent_key, issue_key, candidates, refuse_score, nudge_score,
       build_commit, read_ms, read_stage`

const nearCopyChecksPageQuery = `
select ` + nearCopyCheckColumns + `, null::text
  from near_copy_checks
 where project_key = $1
   and ($2::timestamptz is null or created_at >= $2)
   and ($3::timestamptz is null or created_at < $3)
   and ($4::timestamptz is null or (created_at, id) > ($4, $5::uuid))
 order by created_at, id
 limit $6`

func scanNearCopyCheck(row pgx.Row, check *model.NearCopyCheck) error {
	return row.Scan(
		&check.ID, &check.CreatedAt, &check.Project, &check.ActorKind, &check.ActorID,
		&check.Outcome, &check.Reason, &check.Force, &check.Title, &check.SpecSHA256,
		&check.Parent, &check.Issue, &check.Candidates, &check.RefuseScore, &check.NudgeScore,
		&check.BuildCommit, &check.ReadMS, &check.ReadStage, &check.Spec,
	)
}

func (s *server) getNearCopyChecks(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	page := model.NearCopyChecksPage{
		Project: strings.TrimSpace(query.Get("project")),
		Checks:  []model.NearCopyCheck{},
	}
	if !projectKeyPattern.MatchString(page.Project) {
		writeError(w, r, apicode.InvalidProject, projectKeyProblem("project", page.Project))
		return
	}
	from, to, err := parseOptionalWindow(query)
	if err != nil {
		writeError(w, r, apicode.InvalidQuery, err.Error())
		return
	}
	page.From, page.To = from, to
	limit, err := parseEventLimit(query.Get("limit"), nearCopyChecksPageMax)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var afterAt *time.Time
	var afterID *string
	if raw := strings.TrimSpace(query.Get("after")); raw != "" {
		parsed, err := uuid.Parse(raw)
		if err != nil {
			writeError(w, r, apicode.InvalidQuery, fmt.Sprintf("after %q is not a near-copy check id", raw))
			return
		}
		id := parsed.String()
		var at time.Time
		err = pool.QueryRow(r.Context(), `
			select created_at from near_copy_checks where id = $1::uuid and project_key = $2
		`, id, page.Project).Scan(&at)
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, r, apicode.InvalidQuery,
				fmt.Sprintf("after %s is no near-copy check of project %s", raw, page.Project))
			return
		}
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		afterAt, afterID = &at, &id
	}
	rows, err := pool.Query(r.Context(), nearCopyChecksPageQuery,
		page.Project, page.From, page.To, afterAt, afterID, limit+1)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var check model.NearCopyCheck
		if err := scanNearCopyCheck(rows, &check); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		page.Checks = append(page.Checks, check)
	}
	if err := rows.Err(); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if len(page.Checks) > limit {
		page.Checks = page.Checks[:limit]
		next := page.Checks[limit-1].ID
		page.NextAfter = &next
	}
	if err := s.projectNearCopyChecks(r.Context(), pool, page.Checks); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, page)
}

func (s *server) getNearCopyCheck(w http.ResponseWriter, r *http.Request) {
	if !requireUUIDPath(w, r, "near_copy_check", apicode.NearCopyCheckIDInput) {
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	id := r.PathValue("id")
	check, err := s.readNearCopyCheck(r.Context(), pool, id)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, r, apicode.NearCopyCheckNotFound, "near-copy check "+id+" not found")
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, check)
}

func (s *server) readNearCopyCheck(ctx context.Context, q store.Queryer, id string) (model.NearCopyCheck, error) {
	var checks [1]model.NearCopyCheck
	err := scanNearCopyCheck(q.QueryRow(ctx, `
		select `+nearCopyCheckColumns+`, spec from near_copy_checks where id = $1::uuid
	`, id), &checks[0])
	if err != nil {
		return model.NearCopyCheck{}, err
	}
	if err := s.projectNearCopyChecks(ctx, q, checks[:]); err != nil {
		return model.NearCopyCheck{}, err
	}
	return checks[0], nil
}

func (s *server) projectNearCopyChecks(ctx context.Context, q store.Queryer, checks []model.NearCopyCheck) error {
	if err := projectNearCopyParents(ctx, q, checks); err != nil {
		return err
	}
	var sessions []string
	for _, check := range checks {
		if check.ActorKind == "session" {
			sessions = append(sessions, check.ActorID)
		}
	}
	shown, err := s.shownSessions(ctx, sessions)
	if err != nil {
		return err
	}
	for i := range checks {
		if check := &checks[i]; check.ActorKind == "session" && !shown(check.ActorID) {
			check.ActorKind, check.ActorID = "system", contracts.DispatchHiddenWorkflowActorID
		}
	}
	return nil
}

func projectNearCopyParents(ctx context.Context, q store.Queryer, checks []model.NearCopyCheck) error {
	if !viewerHidesRows(ctx) {
		return nil
	}
	var keys []string
	for i := range checks {
		if parent := checks[i].Parent; parent != nil {
			keys = append(keys, *parent)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	hidden, err := hiddenIssueKeys(ctx, q, keys)
	if err != nil {
		return err
	}
	for i := range checks {
		if parent := checks[i].Parent; parent != nil && hidden[*parent] {
			checks[i].Parent = nil
		}
	}
	return nil
}
