package keptapproval

import (
	"cmp"
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	GivenSource            = "kept-approval-given"
	WithdrawnSource        = "approval-withdrawn"
	CarriedWithdrawnSource = "carried-approval-withdrawn"
)

// CarriedTakenBack matches a named review against Dispatch's exact carried review identity.
const CarriedTakenBack = `exists (select 1 from processed_events withdrawal where withdrawal.source = '` + CarriedWithdrawnSource + `'
		and withdrawal.event_id::jsonb->>'issue' = kept.issue
		and withdrawal.event_id::jsonb->>'artifact' = kept.artifact
		and (withdrawal.event_id::jsonb->>'version')::integer = kept.version
		and withdrawal.event_id::jsonb->>'actor' = kept.actor
		and (withdrawal.event_id::jsonb->>'at')::timestamptz = kept.at)`

// Approval is the stored identity of a person's approval named by a readmission.
type Approval[S ~string] struct {
	Step        S         `json:"step,omitempty"`
	Artifact    string    `json:"artifact,omitempty"`
	Approved    int       `json:"approved,omitempty"`
	Latest      int       `json:"latest,omitempty"`
	AnswerAt    time.Time `json:"answer_at,omitzero"`
	Ask         string    `json:"ask,omitempty"`
	ReviewIssue string    `json:"review_issue,omitempty"`
	Reviewer    string    `json:"reviewer,omitempty"`
}

// NamesAnswer reports whether the approval names an answer time.
func (a Approval[S]) NamesAnswer() bool {
	return !a.AnswerAt.IsZero()
}

// RememberGiven records the answer for root's current readmission approval.
func RememberGiven[S ~string](ctx context.Context, tx pgx.Tx, root string, approval Approval[S]) error {
	if _, err := tx.Exec(ctx, `delete from processed_events where source = $1 and event_id::jsonb->>'issue' = $2`,
		GivenSource, root); err != nil {
		return fmt.Errorf("forget when the approval kept for %s was given: %w", root, err)
	}
	if !approval.NamesAnswer() {
		return nil
	}
	if _, err := tx.Exec(ctx, `insert into processed_events (source, event_id)
		values ($1, jsonb_build_object('issue', $2::text, 'step', $3::text, 'artifact', $4::text, 'approved', $5::integer,
			'at', $6::timestamptz, 'ask', $7::text, 'review_issue', $8::text, 'reviewer', $9::text)::text)
		on conflict do nothing`,
		GivenSource, root, cmp.Or(string(approval.Step), "spec"), approval.Artifact, approval.Approved, approval.AnswerAt,
		approval.Ask, approval.ReviewIssue, approval.Reviewer); err != nil {
		return fmt.Errorf("remember when the approval kept for %s was given: %w", root, err)
	}
	return nil
}

// OweAgain restores a previously consumed approval if it still stands and root owes no other pair.
func OweAgain[S ~string](ctx context.Context, tx pgx.Tx, root string, approval Approval[S]) error {
	withdrawn, err := Withdrawn(ctx, tx, approval)
	if err != nil || withdrawn {
		return err
	}
	step := cmp.Or(string(approval.Step), "spec")
	owed, err := tx.Exec(ctx, `insert into readmitted_approvals (issue, step, artifact, approved_version, latest_version)
		values ($1, $2, $3, $4, $5)
		on conflict (issue) do nothing`, root, step, approval.Artifact, approval.Approved, approval.Latest)
	if err != nil {
		return fmt.Errorf("owe the approval of %s's %s step at version %d again: %w", root, step, approval.Approved, err)
	}
	if owed.RowsAffected() == 0 {
		return nil
	}
	return RememberGiven(ctx, tx, root, approval)
}

// Withdrawn reports whether the original answer or carried review was taken back.
func Withdrawn[S ~string](ctx context.Context, tx pgx.Tx, approval Approval[S]) (bool, error) {
	if approval.Approved <= 0 {
		return false, nil
	}
	var answerAt *time.Time
	if approval.NamesAnswer() {
		answerAt = &approval.AnswerAt
	}
	var withdrawn bool
	err := tx.QueryRow(ctx, `select exists (select 1 from processed_events where source = $1
		and case when $2::timestamptz is not null
			then (event_id::jsonb->>'at')::timestamptz = $2::timestamptz
				and ($3::text = '' or event_id::jsonb->>'artifact' = $3::text)
				and ($4::text = '' or coalesce(event_id::jsonb->>'ask', '') in ('', $4::text))
			else $3::text <> '' and event_id::jsonb->>'artifact' = $3::text
				and coalesce((event_id::jsonb->>'version')::integer, 0) = $5::integer end)
		or `+CarriedTakenBack+`
		from (values ($6::text, $3::text, $2::timestamptz, $5::integer, $7::text)) as kept(issue, artifact, at, version, actor)`,
		WithdrawnSource, answerAt, approval.Artifact, approval.Ask, approval.Approved, approval.ReviewIssue, approval.Reviewer).Scan(&withdrawn)
	if err != nil {
		return false, fmt.Errorf("read whether a person took back the approval of version %d of %q: %w", approval.Approved, approval.Artifact, err)
	}
	return withdrawn, nil
}
