package record

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
)

type ReviewEvent string

const (
	ReviewApprove        ReviewEvent = "approve"
	ReviewRequestChanges ReviewEvent = "request_changes"
	ReviewComment        ReviewEvent = "comment"
)

type SubmittedReview struct {
	Request           string
	Issue             string
	Repo              string
	Number            int
	Head              string
	Event             ReviewEvent
	Claim             claim.Token
	Session           string
	Entry             int64
	ProcessGeneration uint64
	ReviewID          int64
	SubmittedAt       time.Time
	RecordedAt        time.Time
	Before            []int64
	AttemptedAt       *time.Time
}

func (s SubmittedReview) check() error {
	switch {
	case len(s.Request) != 64 || strings.Trim(s.Request, "0123456789abcdef") != "":
		return fmt.Errorf("its request %q is no hex SHA-256", s.Request)
	case s.Issue == "" || s.Claim == "":
		return errors.New("it names no issue or no claim")
	case strings.TrimSpace(s.Repo) == "" || s.Number <= 0:
		return errors.New("it names no pull request of a repository")
	case !reviewround.IsHead(s.Head):
		return fmt.Errorf("head %q is no full commit ID", s.Head)
	case s.Event != ReviewApprove && s.Event != ReviewRequestChanges && s.Event != ReviewComment:
		return fmt.Errorf("event %q is none of %s, %s and %s", s.Event, ReviewApprove, ReviewRequestChanges, ReviewComment)
	case s.Entry < 0 || s.ReviewID < 0 || s.RecordedAt.IsZero():
		return errors.New("it holds a negative entry or review id, or no time it was recorded")
	}
	return nil
}

const submittedReviewColumns = `request, issue, repo, number, head, event, claim, session, entry, coalesce(review_id, 0), submitted_at, recorded_at, before_reviews, attempted_at, coalesce(process_generation, 0)`

func scanSubmittedReview(row pgx.Row) (SubmittedReview, error) {
	var s SubmittedReview
	var submittedAt *time.Time
	if err := row.Scan(&s.Request, &s.Issue, &s.Repo, &s.Number, &s.Head, &s.Event, &s.Claim, &s.Session, &s.Entry, &s.ReviewID,
		&submittedAt, &s.RecordedAt, &s.Before, &s.AttemptedAt, &s.ProcessGeneration); err != nil {
		return SubmittedReview{}, err
	}
	if submittedAt != nil {
		s.SubmittedAt = submittedAt.UTC()
	}
	s.RecordedAt = s.RecordedAt.UTC()
	return s, nil
}

func nullTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	t = t.UTC()
	return &t
}

func (s *Postgres) StartSubmittedReview(ctx context.Context, tx pgx.Tx, submitted SubmittedReview) (SubmittedReview, error) {
	submitted.ReviewID, submitted.SubmittedAt = 0, time.Time{}
	if err := submitted.check(); err != nil {
		return SubmittedReview{}, fmt.Errorf("record the review submission of %s: %w", submitted.Issue, err)
	}
	if _, err := tx.Exec(ctx, `insert into submitted_reviews (request, issue, repo, number, head, event, claim, session, entry, recorded_at, before_reviews)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11) on conflict (request) do nothing`,
		submitted.Request, submitted.Issue, submitted.Repo, submitted.Number, submitted.Head, submitted.Event, string(submitted.Claim),
		submitted.Session, submitted.Entry, submitted.RecordedAt.UTC(), submitted.Before); err != nil {
		return SubmittedReview{}, fmt.Errorf("record the review submission of %s: %w", submitted.Issue, err)
	}
	stored, err := scanSubmittedReview(tx.QueryRow(ctx, `select `+submittedReviewColumns+` from submitted_reviews where request = $1`, submitted.Request))
	if err != nil {
		return SubmittedReview{}, fmt.Errorf("read the review submission of %s: %w", submitted.Issue, err)
	}
	return stored, nil
}

func (s *Postgres) SetSubmittedReviewAttempt(ctx context.Context, tx pgx.Tx, submitted SubmittedReview) error {
	if err := submitted.check(); err != nil {
		return err
	}
	if submitted.AttemptedAt != nil && submitted.Before == nil {
		return errors.New("a review create needs its pre-create list")
	}
	tag, err := tx.Exec(ctx, `update submitted_reviews set before_reviews = $2, attempted_at = $3, process_generation = nullif($4::bigint, 0)
		where request = $1 and review_id is null`, submitted.Request, submitted.Before, submitted.AttemptedAt, submitted.ProcessGeneration)
	if err != nil {
		return fmt.Errorf("record the review create attempt of %s: %w", submitted.Issue, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("record the review create attempt of %s: no pending submission holds its request", submitted.Issue)
	}
	return nil
}

func (s *Postgres) PutSubmittedReview(ctx context.Context, tx pgx.Tx, submitted SubmittedReview) error {
	if err := submitted.check(); err != nil {
		return fmt.Errorf("record the submitted review of %s: %w", submitted.Issue, err)
	}
	if submitted.ReviewID == 0 {
		return fmt.Errorf("record the submitted review of %s: it names no review of GitHub's", submitted.Issue)
	}
	tag, err := tx.Exec(ctx, `insert into submitted_reviews (request, issue, repo, number, head, event, claim, session, entry, review_id, submitted_at, recorded_at, before_reviews)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
		on conflict (request) do update set review_id = excluded.review_id, submitted_at = excluded.submitted_at
		where submitted_reviews.review_id is null or submitted_reviews.review_id = excluded.review_id`,
		submitted.Request, submitted.Issue, submitted.Repo, submitted.Number, submitted.Head, submitted.Event, string(submitted.Claim),
		submitted.Session, submitted.Entry, submitted.ReviewID, nullTime(submitted.SubmittedAt), submitted.RecordedAt.UTC(), submitted.Before)
	if err != nil {
		return fmt.Errorf("record the submitted review %d of %s: %w", submitted.ReviewID, submitted.Issue, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("record the submitted review %d of %s: its request is recorded with another review", submitted.ReviewID, submitted.Issue)
	}
	return nil
}

func (s *Postgres) CompletedSubmittedReviewID(ctx context.Context, tx pgx.Tx, issue, request string) (int64, error) {
	var id int64
	err := tx.QueryRow(ctx, `select review_id from submitted_reviews
		where issue = $1 and request = $2 and review_id is not null`, issue, request).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read the completed review submission: %w", err)
	}
	return id, nil
}

func (s *Postgres) SubmittedReviewOf(ctx context.Context, tx pgx.Tx, repo string, id int64) (*SubmittedReview, error) {
	if id == 0 {
		return nil, nil
	}
	stored, err := scanSubmittedReview(tx.QueryRow(ctx, `select `+submittedReviewColumns+` from submitted_reviews
		where lower(repo) = lower($1) and review_id = $2`, repo, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the submitted review %d of %s: %w", id, repo, err)
	}
	return &stored, nil
}

func (s *Postgres) SubmittedReviewsOf(ctx context.Context, tx pgx.Tx, issues []string) (map[string][]SubmittedReview, error) {
	if len(issues) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `select `+submittedReviewColumns+` from submitted_reviews
		where issue = any($1) and review_id is not null
		order by issue, coalesce(submitted_at, recorded_at) desc, review_id desc`, issues)
	if err != nil {
		return nil, fmt.Errorf("read the submitted reviews: %w", err)
	}
	defer rows.Close()
	byIssue := map[string][]SubmittedReview{}
	for rows.Next() {
		stored, err := scanSubmittedReview(rows)
		if err != nil {
			return nil, fmt.Errorf("read a submitted review: %w", err)
		}
		byIssue[stored.Issue] = append(byIssue[stored.Issue], stored)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the submitted reviews: %w", err)
	}
	return byIssue, nil
}
