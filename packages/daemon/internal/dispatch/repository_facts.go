package dispatch

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// RepositoryFactsQuery names one repository of the daemon's project, and optionally its GitHub ID
// and one of its branches.
type RepositoryFactsQuery struct {
	Repository   string
	RepositoryID string
	Branch       string
}

// RepositoryFacts is what Dispatch learned from GitHub's webhooks about one repository: the head
// the latest push left the asked branch at, and the repository's latest default branch. Either is
// nil where Dispatch holds none.
type RepositoryFacts struct {
	Repository    string                       `json:"repository"`
	Branch        *RepositoryBranchFact        `json:"branch"`
	DefaultBranch *RepositoryDefaultBranchFact `json:"default_branch"`
}

// RepositoryBranchFact is one push: Commit is empty where the push deleted the branch, and Before is
// empty where the push made it. PushedAt is GitHub's time of the push, zero where the webhook named
// none, and ReceivedAt the webhook listener's.
type RepositoryBranchFact struct {
	Name       string `json:"name"`
	Commit     string `json:"commit"`
	Before     string `json:"before"`
	Delivery   string `json:"delivery"`
	PushedAt   int64  `json:"pushed_at"`
	ReceivedAt int64  `json:"received_at"`
}

// RepositoryDefaultBranchFact is one repository event: Repository is the repository's name after it,
// and Previous the default branch an edit changed from, empty for a rename or a transfer.
type RepositoryDefaultBranchFact struct {
	Repository   string `json:"repository"`
	RepositoryID string `json:"repository_id"`
	Name         string `json:"name"`
	Previous     string `json:"previous"`
	Delivery     string `json:"delivery"`
	ReceivedAt   int64  `json:"received_at"`
}

// Holds reports whether this push is the delivery or later than a notice issued at issued.
func (f RepositoryBranchFact) Holds(delivery string, issued time.Time) bool {
	return f.Delivery == delivery || time.UnixMilli(f.ReceivedAt).After(issued)
}

// Holds reports whether this event is the delivery or later than a notice issued at issued.
func (f RepositoryDefaultBranchFact) Holds(delivery string, issued time.Time) bool {
	return f.Delivery == delivery || time.UnixMilli(f.ReceivedAt).After(issued)
}

// RepositoryFacts reads the facts of one repository of project. Dispatch answers them to the
// project's own daemon alone; an older Dispatch has no route for it (NoRoute).
func (c *HTTPClient) RepositoryFacts(ctx context.Context, project string, query RepositoryFactsQuery) (RepositoryFacts, error) {
	values := url.Values{"repository": {query.Repository}}
	if query.RepositoryID != "" {
		values.Set("repository_id", query.RepositoryID)
	}
	if query.Branch != "" {
		values.Set("branch", query.Branch)
	}
	path := "/api/v2/projects/" + url.PathEscape(project) + "/repository-facts?" + values.Encode()
	var facts RepositoryFacts
	if err := c.request(ctx, http.MethodGet, path, nil, &facts); err != nil {
		return RepositoryFacts{}, err
	}
	invalid := !strings.EqualFold(facts.Repository, query.Repository) ||
		facts.Branch != nil && (query.Branch == "" || facts.Branch.Name != query.Branch || facts.Branch.Delivery == "" || facts.Branch.ReceivedAt <= 0) ||
		facts.DefaultBranch != nil && (facts.DefaultBranch.Name == "" || facts.DefaultBranch.Repository == "" || facts.DefaultBranch.Delivery == "" ||
			facts.DefaultBranch.ReceivedAt <= 0 || query.RepositoryID != "" && facts.DefaultBranch.RepositoryID != query.RepositoryID)
	if invalid {
		return RepositoryFacts{}, fmt.Errorf("Dispatch answered facts of another repository, branch or event for %s in project %s", query.Repository, project)
	}
	return facts, nil
}
