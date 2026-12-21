package dispatch

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
)

type BlockerEvidence struct {
	Issue        Issue
	Plan         []PlanTask
	PullRequests []BlockerPull
}

type BlockerPull struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	Task   string `json:"task,omitempty"`
}

func (c *HTTPClient) BlockerEvidence(ctx context.Context, key string) (BlockerEvidence, error) {
	var response struct {
		issueResponse
		Evidence *struct {
			Plan *struct {
				Tasks []PlanTask `json:"tasks"`
			} `json:"plan"`
			PullRequests []BlockerPull `json:"pull_requests"`
		} `json:"blocker_evidence"`
	}
	path := "/api/v2/issues/" + url.PathEscape(key) + "?exclude=artifacts&include=blocker_evidence"
	if err := c.request(ctx, http.MethodGet, path, nil, &response); err != nil {
		return BlockerEvidence{}, err
	}
	issue := response.issue()
	if issue.Key != key || issue.LastSeq <= 0 || !issue.LinksKnown || response.Evidence == nil || response.Evidence.PullRequests == nil {
		return BlockerEvidence{}, fmt.Errorf("incomplete blocker evidence for %s", key)
	}
	answer := BlockerEvidence{Issue: issue, PullRequests: response.Evidence.PullRequests}
	if response.Evidence.Plan != nil {
		answer.Plan = response.Evidence.Plan.Tasks
		if answer.Plan == nil {
			return BlockerEvidence{}, fmt.Errorf("blocker %s's plan has no task list", key)
		}
	}
	return answer, nil
}
