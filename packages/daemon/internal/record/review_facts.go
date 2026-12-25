package record

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// ReviewFact is what GitHub reported about a review of one pull request. State is empty
// until its submission is known; a dismissal never changes back to an active review.
// AppClaim, AppEntry and AppHead are only filled on reads, from submitted_reviews.
type ReviewFact struct {
	Repo                      string
	Number                    int
	ReviewID                  int64
	Author, State, Head, Body string
	SubmittedAt, RecordedAt   time.Time
	CanWrite, Dismissed       bool
	BodyTruncated             bool
	AppClaim                  claim.Token
	AppEntry                  int64
	AppHead                   string
}

// HeldReviewApproval carries one person's approval into a rejoined round on the task's
// own pull request. An empty Head means the round holds no approval.
type HeldReviewApproval struct {
	Author string `json:"author"`
	Head   string `json:"head"`
}

// These are not GitHub logins. They identify a legacy decision known only from its display.
const (
	LegacyAppReviewAuthor          = ":legacy-app:"
	LegacyUnattributedReviewAuthor = ":legacy-unattributed:"
)

func (s *Postgres) UpsertReviewFact(ctx context.Context, tx pgx.Tx, fact ReviewFact) (bool, error) {
	if fact.State == "" {
		fact.Body, fact.BodyTruncated = "", false
	}
	// A submission wins over a dismissal snapshot or a legacy row. Among conflicting
	// deliveries of a submission, use GitHub's time, not the receipt time. At the same
	// GitHub time prefer a request, then no write permission, then a complete body.
	// The remaining fields break ties without using delivery order.
	const newerSnapshot = `(
		coalesce(excluded.submitted_at, '-infinity'::timestamptz), excluded.state collate "C",
		not excluded.can_write, not excluded.body_truncated,
		excluded.author collate "C", excluded.commit_id collate "C", excluded.body collate "C"
	) > (
		coalesce(prior.submitted_at, '-infinity'::timestamptz), prior.state collate "C",
		not prior.can_write, not prior.body_truncated,
		prior.author collate "C", prior.commit_id collate "C", prior.body collate "C"
	)`
	const fillsReview = `((excluded.state <> '' and (prior.state = '' or prior.legacy or ` + newerSnapshot + `))
		or (prior.state = '' and excluded.state = '' and (prior.legacy or ` + newerSnapshot + `)))`
	// Use the stored spelling of the pull request's key. The foreign key follows changes to
	// that spelling and rejects a fact for a pull request that the record does not hold.
	tag, err := tx.Exec(ctx, `insert into pull_request_reviews as prior
		(repo, number, review_id, author, state, commit_id, body, submitted_at, recorded_at, can_write, dismissed, body_truncated)
		values (coalesce((select repo from pull_requests where lower(repo) = lower($1::text) and number = $2 for key share), $1),
			$2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
		on conflict ((lower(repo)), number, review_id) do update set
			(author, state, commit_id, body, submitted_at, can_write, body_truncated, legacy) = (
				select excluded.author, excluded.state, excluded.commit_id, excluded.body, excluded.submitted_at,
					excluded.can_write, excluded.body_truncated, false where `+fillsReview+`
				union all
				select prior.author, prior.state, prior.commit_id, prior.body, prior.submitted_at,
					prior.can_write, prior.body_truncated, prior.legacy where not `+fillsReview+`),
			dismissed = prior.dismissed or excluded.dismissed,
			recorded_at = least(prior.recorded_at, excluded.recorded_at)
		where (excluded.dismissed and not prior.dismissed) or `+fillsReview,
		fact.Repo, fact.Number, fact.ReviewID, strings.ToLower(fact.Author), fact.State, fact.Head, fact.Body,
		nullTime(fact.SubmittedAt), fact.RecordedAt.UTC(), fact.CanWrite, fact.Dismissed, fact.BodyTruncated)
	if err != nil {
		return false, fmt.Errorf("record review %d of %s#%d: %w", fact.ReviewID, fact.Repo, fact.Number, err)
	}
	noteRowsWritten(ctx, tag)
	if tag.RowsAffected() != 0 {
		return true, nil
	}
	// A kept delivery can correct the original receipt time without supplying a new fact.
	// Save the earlier time without telling the caller to apply the review's effects again.
	tag, err = tx.Exec(ctx, `update pull_request_reviews set recorded_at = $4
		where lower(repo) = lower($1) and number = $2 and review_id = $3 and recorded_at > $4`,
		fact.Repo, fact.Number, fact.ReviewID, fact.RecordedAt.UTC())
	if err != nil {
		return false, fmt.Errorf("correct receipt of review %d of %s#%d: %w", fact.ReviewID, fact.Repo, fact.Number, err)
	}
	noteRowsWritten(ctx, tag)
	return false, nil
}

func (s *Postgres) ReviewFacts(ctx context.Context, tx pgx.Tx, prs []StepPullRequest) ([]ReviewFact, error) {
	if len(prs) == 0 {
		return nil, nil
	}
	repos, numbers := make([]string, len(prs)), make([]int, len(prs))
	for i, pr := range prs {
		repos[i], numbers[i] = pr.Repo, pr.Number
	}
	rows, err := tx.Query(ctx, `select f.repo, f.number, f.review_id, f.author, f.state, f.commit_id, f.body,
		f.submitted_at, f.recorded_at, f.can_write, f.dismissed, f.body_truncated,
		coalesce(s.claim, ''), coalesce(s.entry, 0), coalesce(s.head, '')
		from pull_request_reviews f left join submitted_reviews s
			on lower(s.repo) = lower(f.repo) and s.review_id = f.review_id and s.number = f.number
		where exists (select 1 from unnest($1::text[], $2::int[]) as named(repo, number)
			where lower(f.repo) = lower(named.repo) and f.number = named.number)
		order by lower(f.repo), f.number, f.review_id`, repos, numbers)
	if err != nil {
		return nil, fmt.Errorf("read the review facts of %d pull requests: %w", len(prs), err)
	}
	facts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ReviewFact, error) {
		var fact ReviewFact
		var submittedAt *time.Time
		err := row.Scan(&fact.Repo, &fact.Number, &fact.ReviewID, &fact.Author, &fact.State, &fact.Head, &fact.Body,
			&submittedAt, &fact.RecordedAt, &fact.CanWrite, &fact.Dismissed, &fact.BodyTruncated,
			&fact.AppClaim, &fact.AppEntry, &fact.AppHead)
		fact.SubmittedAt, fact.RecordedAt = utcOrZero(submittedAt), fact.RecordedAt.UTC()
		return fact, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the review facts of %d pull requests: %w", len(prs), err)
	}
	return facts, nil
}

func (s *Postgres) AdoptLegacyReviewFacts(ctx context.Context, tx pgx.Tx, pr StepPullRequest, decision *ReviewDecision, start time.Time) error {
	var state, author, head, body string
	var id int64
	if decision != nil && (decision.State == "approved" || decision.State == "changes_requested") {
		state, author, head, body, id = decision.State, strings.ToLower(decision.Author), decision.Head, decision.Body, decision.ReviewID
		if author == "" {
			if decision.Person {
				author = LegacyUnattributedReviewAuthor
			} else {
				author = LegacyAppReviewAuthor
			}
		}
	}
	// Claim the conversion even when there is no old display or dismissal. A later recount may
	// put a copied decision on a pull request whose own review facts are still empty; that
	// display must not turn into a direct review on a later conversion attempt.
	_, err := tx.Exec(ctx, `with adopted as (
		update pull_requests p set review_facts_adopted = true
		where lower(p.repo) = lower($1) and p.number = $2 and not p.review_facts_adopted
			and not exists (select 1 from pull_request_reviews r where lower(r.repo) = lower(p.repo) and r.number = p.number)
		returning p.repo, p.number, p.review_applied, p.review_applied_at, p.dismissed_review_ids
	)
	insert into pull_request_reviews
		(repo, number, review_id, author, state, commit_id, body, submitted_at, recorded_at, can_write, dismissed, legacy)
		select repo, number, $6::bigint, $5::text, $4::text, $7::text, $8::text,
			case when review_applied = $6 then nullif(review_applied_at, '0001-01-01 00:00:00+00') end,
			$3::timestamptz, true, coalesce($6 = any(dismissed_review_ids), false), true
		from adopted where $4 <> ''
		union all
		select distinct a.repo, a.number, d.id, '', '', '', '', null::timestamptz, $3, false, true, true
		from adopted a cross join lateral unnest(a.dismissed_review_ids) as d(id)
		where d.id > 0 and ($4 = '' or d.id <> $6)
		on conflict ((lower(repo)), number, review_id) do nothing`,
		pr.Repo, pr.Number, start.UTC(), state, author, id, head, body)
	if err != nil {
		return fmt.Errorf("adopt the former review state of %s#%d: %w", pr.Repo, pr.Number, err)
	}
	return nil
}
