package api

import (
	"context"
	"fmt"
	"maps"
	"net/url"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
)

const linkedQueueRead = `query($owner: String!, $repo: String!, $number: Int!, $after: String) {
  repository(owner: $owner, name: $repo) {
    pullRequest(number: $number) {
      id fullDatabaseId number state isDraft isCrossRepository headRefName headRefOid baseRefName reviewDecision mergeStateStatus
      mergeQueueEntry { id }
      mergeQueue { id }
      labels(first: 100) { pageInfo { hasNextPage } nodes { name } }
      baseRef { branchProtectionRule {
        requiresApprovingReviews requiresCodeOwnerReviews requiresStatusChecks requiredStatusCheckContexts
      } }
      commits(last: 1) { nodes { commit { oid statusCheckRollup { contexts(first: 100, after: $after) {
        pageInfo { hasNextPage endCursor }
        nodes {
          __typename
          ... on CheckRun {
            name status conclusion databaseId isRequired(pullRequestNumber: $number)
            checkSuite { app { databaseId } }
          }
          ... on StatusContext { context state isRequired(pullRequestNumber: $number) }
        }
      } } } } }
    }
  }
}`

type linkedQueueEntry struct {
	ID string `json:"id"`
}

type linkedQueuePull struct {
	Labels struct {
		Page struct {
			More bool `json:"hasNextPage"`
		} `json:"pageInfo"`
		Nodes []struct {
			Name string `json:"name"`
		} `json:"nodes"`
	} `json:"labels"`
	ID              string           `json:"id"`
	GitHubID        int64            `json:"fullDatabaseId,string"`
	Number          int              `json:"number"`
	State           string           `json:"state"`
	Draft           bool             `json:"isDraft"`
	CrossRepository bool             `json:"isCrossRepository"`
	Branch          string           `json:"headRefName"`
	Head            string           `json:"headRefOid"`
	Base            string           `json:"baseRefName"`
	Review          string           `json:"reviewDecision"`
	MergeState      string           `json:"mergeStateStatus"`
	QueueEntry      linkedQueueEntry `json:"mergeQueueEntry"`
	Queue           linkedQueueEntry `json:"mergeQueue"`
	BaseRef         struct {
		Protection *struct {
			Approvals  bool     `json:"requiresApprovingReviews"`
			CodeOwners bool     `json:"requiresCodeOwnerReviews"`
			Checks     bool     `json:"requiresStatusChecks"`
			Contexts   []string `json:"requiredStatusCheckContexts"`
		} `json:"branchProtectionRule"`
	} `json:"baseRef"`
	Commits struct {
		Nodes []struct {
			Commit struct {
				OID    string `json:"oid"`
				Rollup *struct {
					Contexts struct {
						Page struct {
							More bool   `json:"hasNextPage"`
							Next string `json:"endCursor"`
						} `json:"pageInfo"`
						Nodes []linkedQueueCheck `json:"nodes"`
					} `json:"contexts"`
				} `json:"statusCheckRollup"`
			} `json:"commit"`
		} `json:"nodes"`
	} `json:"commits"`
}

type linkedQueueCheck struct {
	Kind       string `json:"__typename"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	DatabaseID int64  `json:"databaseId"`
	Context    string `json:"context"`
	State      string `json:"state"`
	Required   bool   `json:"isRequired"`
	Suite      struct {
		App struct {
			ID int64 `json:"databaseId"`
		} `json:"app"`
	} `json:"checkSuite"`
}

func (c linkedQueueCheck) name() string {
	if c.Kind == "StatusContext" {
		return c.Context
	}
	return c.Name
}

func (c linkedQueueCheck) passed() bool {
	switch c.Kind {
	case "StatusContext":
		return c.State == "SUCCESS"
	case "CheckRun":
		return c.Status == "COMPLETED" && (c.Conclusion == "SUCCESS" || c.Conclusion == "NEUTRAL" || c.Conclusion == "SKIPPED")
	default:
		return false
	}
}

func readLinkedQueuePull(ctx context.Context, gh githubrest.Client, repo ghrepo.Repository, number int, head string) (*linkedQueuePull, []linkedQueueCheck, error) {
	vars := map[string]any{"owner": repo.Owner(), "repo": repo.Name(), "number": number}
	var checks []linkedQueueCheck
	for {
		var read struct {
			Repository struct {
				Pull *linkedQueuePull `json:"pullRequest"`
			} `json:"repository"`
		}
		if err := gh.GraphQL(ctx, linkedQueueRead, vars, &read); err != nil {
			return nil, nil, err
		}
		pull := read.Repository.Pull
		if pull == nil || pull.Head != head || pull.State != "OPEN" || pull.Draft {
			return pull, nil, nil
		}
		if len(pull.Commits.Nodes) != 1 || pull.Commits.Nodes[0].Commit.OID != head {
			return nil, nil, fmt.Errorf("GitHub did not report checks for head %s", head)
		}
		rollup := pull.Commits.Nodes[0].Commit.Rollup
		if rollup == nil && vars["after"] == nil {
			return pull, nil, nil
		}
		if rollup == nil || rollup.Contexts.Nodes == nil {
			return nil, nil, fmt.Errorf("GitHub did not finish reporting the checks at head %s", head)
		}
		checks = append(checks, rollup.Contexts.Nodes...)
		page := rollup.Contexts.Page
		if !page.More {
			return pull, checks, nil
		}
		if page.Next == "" || vars["after"] == page.Next {
			return nil, nil, fmt.Errorf("GitHub did not name a new page of checks at head %s", head)
		}
		vars["after"] = page.Next
	}
}

type linkedQueuePolicy struct {
	native, review bool
	checks         map[string]bool
}

func linkedQueueRules(ctx context.Context, client githubrest.Client, pull *linkedQueuePull) (linkedQueuePolicy, error) {
	type rule struct {
		Type       string `json:"type"`
		Parameters struct {
			Approvals        int  `json:"required_approving_review_count"`
			CodeOwners       bool `json:"require_code_owner_review"`
			LastPushApproval bool `json:"require_last_push_approval"`
			Reviewers        []struct {
				Approvals int `json:"minimum_approvals"`
			} `json:"required_reviewers"`
			Checks []struct {
				Context string `json:"context"`
			} `json:"required_status_checks"`
		} `json:"parameters"`
	}
	rules, err := githubrest.GetPages[rule](ctx, client, "/rules/branches/"+url.PathEscape(pull.Base)+"?per_page=100")
	if err != nil {
		return linkedQueuePolicy{}, err
	}
	policy := linkedQueuePolicy{native: pull.Queue.ID != "", checks: make(map[string]bool)}
	if protection := pull.BaseRef.Protection; protection != nil {
		policy.review = protection.Approvals || protection.CodeOwners
		if protection.Checks {
			for _, name := range protection.Contexts {
				policy.checks[name] = true
			}
		}
	}
	for _, rule := range rules {
		switch rule.Type {
		case "merge_queue":
			policy.native = true
		case "pull_request":
			p := rule.Parameters
			policy.review = policy.review || p.Approvals > 0 || p.CodeOwners || p.LastPushApproval || len(p.Reviewers) > 0
		case "required_status_checks":
			for _, check := range rule.Parameters.Checks {
				policy.checks[check.Context] = true
			}
		}
	}
	return policy, nil
}

func (p linkedQueuePolicy) permits(pull *linkedQueuePull, checks []linkedQueueCheck) (code, reason string) {
	if p.checks["merge-bot"] {
		return "NATIVE_QUEUE_REQUIRED", "the base branch requires merge-bot, which submits its own pull requests"
	}
	if !p.native {
		return "NATIVE_QUEUE_REQUIRED", "GitHub does not require a native queue on the base branch"
	}
	if (p.review && pull.Review != "APPROVED") || pull.Review == "CHANGES_REQUESTED" || pull.Review == "REVIEW_REQUIRED" {
		return "REQUIRED_REVIEW", "GitHub's review requirements are not met for this pull request"
	}
	if pull.Labels.Nodes == nil || pull.Labels.Page.More {
		return "GITHUB_MERGE_HELD", "GitHub did not report every pull request label"
	}
	for _, label := range pull.Labels.Nodes {
		if label.Name == "merge-window:held" {
			return "MERGE_WINDOW_HELD", "the merge window holds the pull request"
		}
	}
	seen := make(map[string]bool)
	windows := make(map[int64]linkedQueueCheck)
	for _, check := range checks {
		name := check.name()
		if name == "merge-window" && (!p.checks[name] || check.Required) {
			app := check.Suite.App.ID
			if app == 0 && !check.windowPassed() {
				return "MERGE_WINDOW_HELD", "the merge-window check holds the requested head"
			}
			if previous, found := windows[app]; !found || check.DatabaseID > previous.DatabaseID {
				windows[app] = check
			}
		}
		if !check.Required {
			continue
		}
		if !check.passed() {
			return "REQUIRED_CHECK", "a required GitHub check has not passed at the requested head"
		}
		seen[name] = true
	}
	for _, window := range windows {
		if !window.windowPassed() {
			return "MERGE_WINDOW_HELD", "the merge-window check holds the requested head"
		}
	}
	for _, name := range slices.Sorted(maps.Keys(p.checks)) {
		if !seen[name] {
			return "REQUIRED_CHECK", "GitHub did not report all required checks at the requested head"
		}
	}
	if pull.MergeState != "CLEAN" && pull.MergeState != "UNSTABLE" && pull.QueueEntry.ID == "" {
		return "GITHUB_MERGE_HELD", "GitHub reports that the pull request is not ready to merge"
	}
	return "", ""
}

func (c linkedQueueCheck) windowPassed() bool {
	return c.Conclusion == "SUCCESS" && c.Status == "COMPLETED" || c.Kind == "StatusContext" && c.State == "SUCCESS"
}

func linkedQueuePositionStillStands(ctx context.Context, gh githubrest.Client, pull *linkedQueuePull) (bool, error) {
	const query = `query LinkedQueuePosition($id: ID!) {
  node(id: $id) { ... on PullRequest { id state isDraft baseRefName headRefOid mergeQueueEntry { id } } }
}`
	var answer struct {
		Node *linkedQueuePull `json:"node"`
	}
	if err := gh.GraphQL(ctx, query, map[string]any{"id": pull.ID}, &answer); err != nil {
		return false, err
	}
	node := answer.Node
	if node == nil || node.ID != pull.ID {
		return false, fmt.Errorf("GitHub did not return the requested pull request")
	}
	return node.State == "OPEN" && !node.Draft && node.Base == pull.Base && node.Head == pull.Head &&
		(pull.QueueEntry.ID == "" || node.QueueEntry.ID == pull.QueueEntry.ID), nil
}

func enqueueLinkedPull(ctx context.Context, gh githubrest.Client, id, head string) (string, error) {
	const mutation = `mutation($id: ID!, $head: GitObjectID!) {
  enqueuePullRequest(input: {pullRequestId: $id, expectedHeadOid: $head}) { mergeQueueEntry { id } }
}`
	var response struct {
		Queued struct {
			Entry linkedQueueEntry `json:"mergeQueueEntry"`
		} `json:"enqueuePullRequest"`
	}
	if err := gh.GraphQL(ctx, mutation, map[string]any{"id": id, "head": head}, &response); err != nil {
		return "", err
	}
	if response.Queued.Entry.ID == "" {
		return "", fmt.Errorf("GitHub did not return a merge queue entry")
	}
	return response.Queued.Entry.ID, nil
}
