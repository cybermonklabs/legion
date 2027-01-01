package graphkit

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

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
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

type NearCopyCheck struct {
	Outcome    string            `json:"-" dispatch:"private"`
	Reason     string            `json:"-" dispatch:"private"`
	Force      bool              `json:"-" dispatch:"private"`
	Candidates []scoredDuplicate `json:"-" dispatch:"private"`
	ReadMS     *int              `json:"-" dispatch:"private"`
	ReadStage  string            `json:"-" dispatch:"private"`
}

type NearCopyCheckRow struct {
	id         string
	project    string
	actor      model.Actor
	title      string
	spec       string
	parent     string
	Issue      string `json:"-" dispatch:"private"`
	specSHA256 string
	candidates []byte
	encodeErr  error
}

func NewNearCopyCheckRow(id, project string, actor model.Actor, title, spec, parent string, check *NearCopyCheck) NearCopyCheckRow {
	candidates := make([]model.NearCopyCheckCandidate, 0, len(check.Candidates))
	for _, candidate := range check.Candidates {
		candidates = append(candidates, model.NearCopyCheckCandidate{
			Key: candidate.Key, Title: candidate.Title, Score: candidate.Score,
		})
	}
	encoded, err := core.EncodeJSON(candidates)
	sum := sha256.Sum256([]byte(spec))
	return NearCopyCheckRow{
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
	       issue_key = excluded.issue_key, candidates = excluded.candidates,
	       read_ms = excluded.read_ms, read_stage = excluded.read_stage
	 where near_copy_checks.outcome = 'refused' and excluded.outcome <> 'refused'
	returning id::text
`

func (s *Server) NewNearCopyRowID() string {
	if s.NearCopyRowID != nil {
		return s.NearCopyRowID()
	}
	return uuid.NewString()
}

func (s *Server) WriteNearCopyCheck(ctx context.Context, q core.Queryer, row NearCopyCheckRow, check *NearCopyCheck) error {
	if row.encodeErr != nil {
		return row.encodeErr
	}
	var spec any
	if check.Outcome == NearCopyRefused {
		spec = row.spec
	}
	var written string
	err := q.QueryRow(ctx, nearCopyCheckInsert,
		row.id, row.project, row.actor.Kind, row.actor.ID, check.Outcome, searchkit.NullableText(check.Reason),
		check.Force, row.title, spec, row.specSHA256, searchkit.NullableText(row.parent),
		searchkit.NullableText(row.Issue), row.candidates, duplicateRefuseScore, duplicateNudgeScore,
		searchkit.NullableText(s.Deps.BuildCommit), check.ReadMS, searchkit.NullableText(check.ReadStage),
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
	if outcome != check.Outcome || core.Deref(reason) != check.Reason || core.Deref(issue) != row.Issue {
		return fmt.Errorf("near_copy_checks row %s already holds another answer (%s)", row.id, outcome)
	}
	return nil
}

func (s *Server) writeNearCopyCheckApart(ctx context.Context, row NearCopyCheckRow, check *NearCopyCheck) error {
	tx, err := s.Deps.Store.Pool.Begin(store.AsideFromRequest(ctx))
	if err != nil {
		return fmt.Errorf("begin the near_copy_checks row %s: %w", row.id, err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if err := s.WriteNearCopyCheck(ctx, tx, row, check); err != nil {
		return err
	}
	err = tx.Commit(ctx)
	if store.CommitHadNoAnswer(err) {
		store.AttemptFrom(ctx).RecordDurable("the near-copy check's record may be stored: its COMMIT had no answer")
		answerConflictWith(ctx, core.NearCopyConflict)
	}
	return err
}

func (s *Server) RecordNearCopyRefusal(ctx context.Context, row NearCopyCheckRow, check *NearCopyCheck) bool {
	ctx, cancel := s.Clock().WithTimeout(context.WithoutCancel(ctx), NearCopyRecordTimeout)
	defer cancel()
	if err := s.writeNearCopyCheckApart(ctx, row, check); err != nil {
		slog.Warn("dispatch: the near-copy refusal's record was not written, so the create goes in unrecorded",
			"project", row.project, "id", row.id, "error", err)
		return false
	}
	return true
}

func (s *Server) RecordNearCopyCheck(ctx context.Context, row NearCopyCheckRow, check *NearCopyCheck) {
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
	searchkit.Of(s.Server).RetryRecord(ctx, err, write, "dispatch: the near-copy check's record was not written",
		"project", row.project, "outcome", check.Outcome, "issue", row.Issue, "id", row.id)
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
	if !core.ViewerHidesRows(ctx) {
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
	hidden, err := core.HiddenIssueKeys(ctx, q, keys)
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
