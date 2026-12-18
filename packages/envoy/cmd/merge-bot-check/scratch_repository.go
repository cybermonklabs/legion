package main

import (
	"context"
	"fmt"
	"strings"
)

// scratchRepository refuses repo unless GitHub names it repo and it is not cybermonklabs/legion:
// GitHub answers a renamed repository's old name with the repository it names now, and re-sends a
// write there. It reads nothing else before that. It then needs main as the default branch and one
// merge-queue ruleset with ruleset 12331919's queue settings after the cutover, and answers that
// ruleset (also with an error, so a record keeps it) and main's head and tree.
func (c *apiClient) scratchRepository(ctx context.Context, repo string) (ruleset, string, string, error) {
	var found ruleset
	var meta struct {
		FullName      string `json:"full_name"`
		DefaultBranch string `json:"default_branch"`
	}
	if err := c.get(ctx, "/repos/"+repo, &meta); err != nil {
		return found, "", "", err
	}
	if !strings.EqualFold(meta.FullName, repo) || strings.EqualFold(meta.FullName, "cybermonklabs/legion") {
		return found, "", "", fmt.Errorf("GitHub answers --repo %s as %q, which is not a scratch repository", repo, meta.FullName)
	}
	if meta.DefaultBranch != "main" {
		return found, "", "", fmt.Errorf("scratch repository default branch must be main")
	}
	summaries, err := pageList[struct {
		ID int64 `json:"id"`
	}](ctx, c, "/repos/"+repo+"/rulesets", "")
	if err != nil {
		return found, "", "", err
	}
	for _, summary := range summaries {
		var rules ruleset
		if err := c.get(ctx, fmt.Sprintf("/repos/%s/rulesets/%d", repo, summary.ID), &rules); err != nil {
			return found, "", "", err
		}
		queue := false
		for _, rule := range rules.Rules {
			queue = queue || rule.Type == "merge_queue"
		}
		if !queue {
			continue
		}
		if found.ID != 0 {
			return found, "", "", fmt.Errorf("scratch repository has multiple merge queue rulesets")
		}
		found = rules
		if settings := checkMergeQueueSettings(rules); len(settings.unknown) > 0 || len(settings.failures) > 0 {
			return found, "", "", fmt.Errorf("scratch merge queue: %s", strings.Join(append(settings.unknown, settings.failures...), "; "))
		}
	}
	if found.ID == 0 {
		return found, "", "", fmt.Errorf("scratch repository has no merge queue ruleset")
	}
	base, baseTree, err := c.scratchMainHead(ctx, repo)
	return found, base, baseTree, err
}

func (c *apiClient) scratchMainHead(ctx context.Context, repo string) (string, string, error) {
	var ref struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := c.get(ctx, "/repos/"+repo+"/git/ref/heads/main", &ref); err != nil {
		return "", "", err
	}
	tree, err := c.tree(ctx, repo, ref.Object.SHA)
	return ref.Object.SHA, tree, err
}
