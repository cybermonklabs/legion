package record

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// TaskPullRequestAbsorption is the exact head Legion saw in the carrier's history before
// requesting a close. A queued candidate has no receipt. A later head cannot borrow it.
type TaskPullRequestAbsorption struct {
	Issue         string
	Generation    uint64
	Repo          string
	Number        int
	HeadSHA       string
	MergeRepo     string
	MergeNumber   int
	CarrierNumber int
	CarrierSHA    string
}

func (s *Postgres) PutTaskPullRequestAbsorption(ctx context.Context, tx pgx.Tx, r TaskPullRequestAbsorption) error {
	_, err := tx.Exec(ctx, `insert into task_pull_request_absorptions
		(issue, generation, repo, number, head_sha, merge_repo, merge_number, carrier_number, carrier_sha)
		values ($1, $2, lower($3), $4, $5, $6, $7, $8, $9)
		on conflict (issue, generation, repo, number, head_sha) do nothing`,
		r.Issue, int64(r.Generation), r.Repo, r.Number, r.HeadSHA, r.MergeRepo, r.MergeNumber, r.CarrierNumber, r.CarrierSHA)
	if err != nil {
		return fmt.Errorf("record the absorption of %s#%d for %s: %w", r.Repo, r.Number, r.Issue, err)
	}
	return nil
}

func (s *Postgres) TaskPullRequestAbsorption(ctx context.Context, tx pgx.Tx, issue string, generation uint64, repo string, number int, headSHA string) (*TaskPullRequestAbsorption, error) {
	if headSHA == "" {
		return nil, nil
	}
	r := TaskPullRequestAbsorption{Issue: issue, Generation: generation, Repo: repo, Number: number, HeadSHA: headSHA}
	err := tx.QueryRow(ctx, `select merge_repo, merge_number, carrier_number, carrier_sha from task_pull_request_absorptions
		where issue = $1 and generation = $2 and repo = lower($3) and number = $4 and head_sha = $5`,
		issue, int64(generation), repo, number, headSHA).Scan(&r.MergeRepo, &r.MergeNumber, &r.CarrierNumber, &r.CarrierSHA)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the absorption of %s#%d for %s: %w", repo, number, issue, err)
	}
	return &r, nil
}
