package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"

	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	NearCopyRefused = "refused"
	NearCopyForced  = "forced"
	NearCopyNudged  = "nudged"
	NearCopyPassed  = "passed"
	NearCopyNotMade = "not_made"
)

const (
	NearCopyNotMadeBound      = "bound"
	NearCopyNotMadeFailed     = "failed"
	NearCopyNotMadeUnrecorded = "unrecorded"
)

const (
	NearCopyStageConnect = "connect"
	NearCopyStageTerms   = "terms"
	NearCopyStageKeys    = "keys"
	NearCopyStageScore   = "score"
)

const NearCopyRecordTimeout = time.Second

const NearCopyChecksPageMax = 1000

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
	encoded, err := EncodeJSON(candidates)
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

func (s *Server) newNearCopyRowID() string {
	if s.NearCopyRowID != nil {
		return s.NearCopyRowID()
	}
	return uuid.NewString()
}

func (s *Server) WriteNearCopyCheck(ctx context.Context, q Queryer, row nearCopyCheckRow, check *nearCopyCheck) error {
	if row.encodeErr != nil {
		return row.encodeErr
	}
	var spec any
	if check.outcome == NearCopyRefused {
		spec = row.spec
	}
	var written string
	err := q.QueryRow(ctx, nearCopyCheckInsert,
		row.id, row.project, row.actor.Kind, row.actor.ID, check.outcome, NullableText(check.reason),
		check.force, row.title, spec, row.specSHA256, NullableText(row.parent),
		NullableText(row.issue), row.candidates, duplicateRefuseScore, duplicateNudgeScore,
		NullableText(s.Deps.BuildCommit), check.readMS, NullableText(check.readStage),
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
	if outcome != check.outcome || Deref(reason) != check.reason || Deref(issue) != row.issue {
		return fmt.Errorf("near_copy_checks row %s already holds another answer (%s)", row.id, outcome)
	}
	return nil
}

func (s *Server) writeNearCopyCheckApart(ctx context.Context, row nearCopyCheckRow, check *nearCopyCheck) error {
	tx, err := s.Deps.Store.Pool.Begin(store.WithoutBeforeCommit(ctx))
	if err != nil {
		return fmt.Errorf("begin the near_copy_checks row %s: %w", row.id, err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if err := s.WriteNearCopyCheck(ctx, tx, row, check); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Server) recordNearCopyRefusal(ctx context.Context, row nearCopyCheckRow, check *nearCopyCheck) bool {
	ctx, cancel := s.Clock().WithTimeout(context.WithoutCancel(ctx), NearCopyRecordTimeout)
	defer cancel()
	if err := s.writeNearCopyCheckApart(ctx, row, check); err != nil {
		slog.Warn("dispatch: the near-copy refusal's record was not written, so the create goes in unrecorded",
			"project", row.project, "id", row.id, "error", err)
		return false
	}
	return true
}

func (s *Server) recordNearCopyCheck(ctx context.Context, row nearCopyCheckRow, check *nearCopyCheck) {
	if check == nil {
		return
	}
	write := func(ctx context.Context) error { return s.writeNearCopyCheckApart(ctx, row, check) }
	first, cancel := s.Clock().WithTimeout(context.WithoutCancel(ctx), NearCopyRecordTimeout)
	err := write(first)
	cancel()
	if err == nil {
		return
	}
	s.retryRecord(err, write, "dispatch: the near-copy check's record was not written",
		"project", row.project, "outcome", check.outcome, "issue", row.issue, "id", row.id)
}

const NearCopyCheckColumns = `id::text, created_at, project_key, actor_kind, actor_id, outcome, reason,
       force, title, spec_sha256, parent_key, issue_key, candidates, refuse_score, nudge_score,
       build_commit, read_ms, read_stage`

func ScanNearCopyCheck(row pgx.Row, check *model.NearCopyCheck) error {
	return row.Scan(
		&check.ID, &check.CreatedAt, &check.Project, &check.ActorKind, &check.ActorID,
		&check.Outcome, &check.Reason, &check.Force, &check.Title, &check.SpecSHA256,
		&check.Parent, &check.Issue, &check.Candidates, &check.RefuseScore, &check.NudgeScore,
		&check.BuildCommit, &check.ReadMS, &check.ReadStage, &check.Spec,
	)
}

func ProjectNearCopyParents(ctx context.Context, q store.Queryer, checks []model.NearCopyCheck) error {
	if !ViewerHidesRows(ctx) {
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
	hidden, err := HiddenIssueKeys(ctx, q, keys)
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

// ProjectNearCopyChecks leaves out of each check the parent and the asker that ctx's reader may not see.
func ProjectNearCopyChecks(ctx context.Context, q store.Queryer, checks []model.NearCopyCheck) error {
	if err := ProjectNearCopyParents(ctx, q, checks); err != nil {
		return err
	}
	actors := make([]model.Actor, len(checks))
	for index, check := range checks {
		actors[index] = model.Actor{Kind: check.ActorKind, ID: check.ActorID}
	}
	hides, err := HiddenActorsOf(ctx, q, actors...)
	if err != nil {
		return err
	}
	for i := range checks {
		if check := &checks[i]; hides(actors[i]) {
			check.ActorKind, check.ActorID = "system", contracts.DispatchHiddenWorkflowActorID
		}
	}
	return nil
}
