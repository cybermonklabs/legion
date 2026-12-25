package api

import (
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type issueSelectedPullRequest struct {
	PullRequest *issuePullRequest `json:"pull_request"`
}

type issuePullRequestHeads struct {
	PullRequestHeads []issuePullRequestHead `json:"pull_request_heads" nullable:"false"`
}

type issuePullRequestHead struct {
	Repo    string `json:"repo"`
	Number  int    `json:"number" minimum:"1"`
	State   string `json:"state" enum:"open,merged,closed"`
	HeadSHA string `json:"head_sha" pattern:"^(?:[0-9a-f]{40}|[0-9a-f]{64})$"`
	HeadRef string `json:"head_ref" minLength:"1"`
}

const issueSelectedPullRequestStatement = `
		select repo, number, state, url from (
			select h.repo, h.number, h.state, h.url, h.merged_at, ` + store.ProtectedPullRequestMerge + ` as protected
			from pull_request_heads h left join merge_window_repositories r on r.repo = lower(h.repo)
			where h.issue_key = $1 and h.attribution_complete
		) pull
		order by case state when 'open' then 0 when 'merged' then 1 else 2 end, protected desc, ` + delivery.NewestMergeFirst + `
		limit 1
	`

const issuePullRequestHeadsStatement = `
		select repo, number, state, head_sha, head_ref from pull_request_heads
		where issue_key = $1 and attribution_complete and head_ref <> ''
			and head_sha ~ '^([0-9a-f]{40}|[0-9a-f]{64})$'
		order by repo collate "C", number
	`

func scanIssuePullRequestHeads(rows pgx.Rows) ([]issuePullRequestHead, error) {
	heads, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (issuePullRequestHead, error) {
		var head issuePullRequestHead
		return head, row.Scan(&head.Repo, &head.Number, &head.State, &head.HeadSHA, &head.HeadRef)
	})
	if heads == nil {
		heads = []issuePullRequestHead{}
	}
	return heads, err
}
