package api

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
)

type linkedQueueScopePage struct {
	More bool   `json:"hasNextPage"`
	Next string `json:"endCursor"`
}

func (p linkedQueueScopePage) advance(variables map[string]any) error {
	if p.Next == "" || p.Next == variables["after"] {
		return fmt.Errorf("GitHub did not return a new page cursor for the native queue policy")
	}
	variables["after"] = p.Next
	return nil
}

// GitHub pins the head during enqueue but selects the queue from the current base. On a
// deployment-managed branch without a native queue, GitHub itself refuses that enqueue.
func linkedQueueScope(ctx context.Context, client, rest githubrest.Client, repo ghrepo.Repository, base string, allowed func(string) bool) (string, error) {
	if refusal, err := linkedRulesetQueueScope(ctx, client, repo, allowed); err != nil || refusal != "" {
		return refusal, err
	}
	return linkedClassicQueueScope(ctx, client, rest, repo, base, allowed)
}

func linkedRulesetQueueScope(ctx context.Context, client githubrest.Client, repo ghrepo.Repository, allowed func(string) bool) (string, error) {
	const query = `query LinkedQueueRulesets($owner: String!, $repo: String!, $after: String) {
  repository(owner: $owner, name: $repo) {
    defaultBranchRef { name }
    rulesets(first: 100, after: $after, includeParents: true, targets: [BRANCH]) {
      pageInfo { hasNextPage endCursor }
      nodes { name enforcement conditions { refName { include } }
        rules(first: 1, type: MERGE_QUEUE) { totalCount }
      }
    }
  }
}`
	vars := map[string]any{"owner": repo.Owner(), "repo": repo.Name()}
	for {
		var answer struct {
			Repository struct {
				Default struct {
					Name string `json:"name"`
				} `json:"defaultBranchRef"`
				Rulesets struct {
					Page  linkedQueueScopePage `json:"pageInfo"`
					Nodes []struct {
						Name        string `json:"name"`
						Enforcement string `json:"enforcement"`
						Conditions  struct {
							Ref struct {
								Include []string `json:"include"`
							} `json:"refName"`
						} `json:"conditions"`
						Rules struct {
							Count *int `json:"totalCount"`
						} `json:"rules"`
					} `json:"nodes"`
				} `json:"rulesets"`
			} `json:"repository"`
		}
		if err := client.GraphQL(ctx, query, vars, &answer); err != nil {
			return "", err
		}
		rulesets := answer.Repository.Rulesets
		if rulesets.Nodes == nil {
			return "", fmt.Errorf("GitHub did not report the applicable branch rulesets for %s", repo)
		}
		for _, rule := range rulesets.Nodes {
			if rule.Rules.Count == nil || rule.Enforcement == "" {
				return "", fmt.Errorf("GitHub did not report the native queue rule or enforcement of ruleset %q", rule.Name)
			}
			if rule.Enforcement != "ACTIVE" || *rule.Rules.Count == 0 {
				continue
			}
			include := rule.Conditions.Ref.Include
			if len(include) == 0 {
				return fmt.Sprintf("the native queue ruleset %q on %s has no explicit target branch", rule.Name, repo), nil
			}
			for _, ref := range include {
				branch, literal := strings.CutPrefix(ref, "refs/heads/")
				if ref == "~DEFAULT_BRANCH" {
					branch, literal = answer.Repository.Default.Name, true
				}
				if !literal || branch == "" || strings.ContainsAny(branch, "*?[\\") || !allowed(branch) {
					return fmt.Sprintf("GitHub's native queue ruleset %q on %s includes %q outside the configured branches", rule.Name, repo, ref), nil
				}
			}
		}
		if !rulesets.Page.More {
			return "", nil
		}
		if err := rulesets.Page.advance(vars); err != nil {
			return "", err
		}
	}
}

func linkedClassicQueueScope(ctx context.Context, client, rest githubrest.Client, repo ghrepo.Repository, base string, allowed func(string) bool) (string, error) {
	type protectedBranch struct {
		Name string `json:"name"`
	}
	// The branch list is readable by the installation token. GitHub's separate classic
	// branch protection inventory requires a permission this operation does not use.
	branches, err := githubrest.GetPages[protectedBranch](ctx, rest, "/branches?protected=true&per_page=100")
	if err != nil {
		return "", err
	}
	if !slices.ContainsFunc(branches, func(branch protectedBranch) bool { return branch.Name == base }) {
		return "", fmt.Errorf("GitHub did not report %s@%s among its protected branches", repo, base)
	}
	var candidates []string
	for _, branch := range branches {
		if branch.Name == "" {
			return "", fmt.Errorf("GitHub returned an unnamed protected branch in %s", repo)
		}
		if !allowed(branch.Name) {
			candidates = append(candidates, branch.Name)
		}
	}
	for batch := range slices.Chunk(candidates, 20) {
		if refusal, err := linkedQueuesOutsideScope(ctx, client, repo, batch); err != nil || refusal != "" {
			return refusal, err
		}
	}
	return "", nil
}

func linkedQueuesOutsideScope(ctx context.Context, client githubrest.Client, repo ghrepo.Repository, branches []string) (string, error) {
	var args, fields strings.Builder
	vars := map[string]any{"owner": repo.Owner(), "repo": repo.Name()}
	for i, branch := range branches {
		fmt.Fprintf(&args, ", $base%d: String!", i)
		fmt.Fprintf(&fields, " q%d: mergeQueue(branch: $base%d) { id }", i, i)
		vars[fmt.Sprintf("base%d", i)] = branch
	}
	query := `query LinkedClassicQueues($owner: String!, $repo: String!` + args.String() +
		`) { repository(owner: $owner, name: $repo) {` + fields.String() + ` } }`
	var answer struct {
		Queues map[string]*linkedQueueEntry `json:"repository"`
	}
	if err := client.GraphQL(ctx, query, vars, &answer); err != nil {
		return "", err
	}
	for i, branch := range branches {
		queue, reported := answer.Queues[fmt.Sprintf("q%d", i)]
		if !reported {
			return "", fmt.Errorf("GitHub did not report the native queue of %s@%s", repo, branch)
		}
		if queue != nil {
			return fmt.Sprintf("GitHub has a classic native queue on %s@%s outside the configured branches", repo, branch), nil
		}
	}
	return "", nil
}
