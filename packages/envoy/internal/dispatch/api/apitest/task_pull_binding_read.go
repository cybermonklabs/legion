//go:build testhooks

package apitest

import (
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

const OriginalPullBaseCommit = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

type OriginalPullSnapshot struct {
	Repository     string `json:"repository"`
	Number         int    `json:"number"`
	Head           string `json:"head"`
	Merge          string `json:"merge"`
	Base           string `json:"base"`
	BaseCommit     string `json:"base_commit"`
	HeadRepository string `json:"head_repository"`
	OriginalAuthor string `json:"original_author"`
	OriginalBranch string `json:"original_branch"`
	Protected      bool   `json:"protected"`
}

type OriginalPullWorkflow struct {
	Plan                   *model.PlanRecord         `json:"plan"`
	PullRequests           []OriginalPullSnapshot    `json:"pull_requests"`
	OpeningPullRequest     *report.ResultPullRequest `json:"opening_pull_request"`
	OpeningGitHubReference *struct {
		Repository string `json:"repository"`
		Number     int    `json:"number"`
		Kind       string `json:"kind"`
	} `json:"opening_github_reference"`
}
