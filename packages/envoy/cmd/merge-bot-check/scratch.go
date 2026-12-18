package main

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
)

// The scratch-repository operations handover uses beside the guard in scratch_repository.go: the
// merge-queue ruleset read, the queue read and opening a pull request.

// scratchMergeQueueRuleset reads the scratch repository's one merge-queue ruleset, refused unless it
// is active and check passes it. It answers what it found, also with an error, so a record keeps it.
func (c *apiClient) scratchMergeQueueRuleset(ctx context.Context, repo string, check func(ruleset) result) (ruleset, error) {
	var found ruleset
	summaries, err := pageList[struct {
		ID int64 `json:"id"`
	}](ctx, c, "/repos/"+repo+"/rulesets", "")
	if err != nil {
		return found, err
	}
	for _, summary := range summaries {
		var rules ruleset
		if err := c.get(ctx, fmt.Sprintf("/repos/%s/rulesets/%d", repo, summary.ID), &rules); err != nil {
			return found, err
		}
		for _, rule := range rules.Rules {
			if rule.Type != "merge_queue" {
				continue
			}
			if found.ID != 0 {
				return found, fmt.Errorf("scratch repository has multiple merge queue rulesets")
			}
			found = rules
			var settings result
			checkScratchEnforcement(rules, &settings)
			more := check(rules)
			settings.unknown = append(settings.unknown, more.unknown...)
			settings.failures = append(settings.failures, more.failures...)
			if len(settings.unknown) > 0 || len(settings.failures) > 0 {
				return found, fmt.Errorf("scratch merge queue: %s", strings.Join(append(settings.unknown, settings.failures...), "; "))
			}
		}
	}
	if found.ID == 0 {
		return found, fmt.Errorf("scratch repository has no merge queue ruleset")
	}
	return found, nil
}

// openScratchPull commits entries (git tree entries) on base and its tree baseTree, pushes the
// commit to branch, and opens a pull request of it against the branch target (main, or the layer
// below for a stack's upper layer), answered as GitHub reads it. It refuses a pull request whose
// head is not that commit, so a run measures only its own commits.
func (c *apiClient) openScratchPull(ctx context.Context, repo, base, baseTree, branch, target, title, body string, entries []any) (pullRequest, error) {
	var tree, commit struct {
		SHA string `json:"sha"`
	}
	if err := c.send(ctx, http.MethodPost, "/repos/"+repo+"/git/trees", map[string]any{"base_tree": baseTree, "tree": entries}, &tree); err != nil {
		return pullRequest{}, err
	}
	if err := c.send(ctx, http.MethodPost, "/repos/"+repo+"/git/commits", map[string]any{"message": title, "tree": tree.SHA, "parents": []string{base}}, &commit); err != nil {
		return pullRequest{}, err
	}
	if err := c.send(ctx, http.MethodPost, "/repos/"+repo+"/git/refs", map[string]any{"ref": "refs/heads/" + branch, "sha": commit.SHA}, nil); err != nil {
		return pullRequest{}, err
	}
	var opened struct {
		Number int `json:"number"`
	}
	if err := c.send(ctx, http.MethodPost, "/repos/"+repo+"/pulls", map[string]any{"title": title, "head": branch, "base": target, "body": body}, &opened); err != nil {
		return pullRequest{}, err
	}
	pr, err := c.pullRequest(ctx, repo, opened.Number)
	if err != nil {
		return pullRequest{}, err
	}
	if pr.Head != commit.SHA {
		return pullRequest{}, fmt.Errorf("#%d's head %s is not the commit %s the run created", pr.Number, pr.Head, commit.SHA)
	}
	return pr, nil
}

// queuedEntry is one entry of the merge queue and the head commit of its merge group, empty while
// GitHub has not built it.
type queuedEntry struct {
	Number int    `json:"number"`
	Group  string `json:"group,omitempty"`
}

// mergeQueueEntries reads the merge queue whole, in queue order. An empty queue is an empty list.
func (c *apiClient) mergeQueueEntries(ctx context.Context, repo string) ([]queuedEntry, error) {
	owner, name, _ := strings.Cut(repo, "/")
	type queueNode struct {
		Head *struct {
			OID string `json:"oid"`
		} `json:"headCommit"`
		PR struct {
			Number int `json:"number"`
		} `json:"pullRequest"`
		Position int `json:"position"`
	}
	var response struct {
		Repository struct {
			Queue *struct {
				Entries struct {
					PageInfo struct {
						Next bool `json:"hasNextPage"`
					} `json:"pageInfo"`
					Nodes []queueNode `json:"nodes"`
				} `json:"entries"`
			} `json:"mergeQueue"`
		} `json:"repository"`
	}
	if err := c.graphql(ctx, `query($owner:String!,$name:String!){repository(owner:$owner,name:$name){mergeQueue{entries(first:100){pageInfo{hasNextPage} nodes{headCommit{oid} position pullRequest{number}}}}}}`, map[string]any{"owner": owner, "name": name}, &response); err != nil {
		return nil, err
	}
	if response.Repository.Queue == nil {
		return nil, fmt.Errorf("scratch merge queue is unreadable")
	}
	if response.Repository.Queue.Entries.PageInfo.Next {
		return nil, fmt.Errorf("scratch merge queue exceeds one page")
	}
	nodes := response.Repository.Queue.Entries.Nodes
	if nodes == nil {
		return nil, fmt.Errorf("scratch merge queue entry list is unreadable")
	}
	slices.SortFunc(nodes, func(a, b queueNode) int {
		return a.Position - b.Position
	})
	entries := make([]queuedEntry, 0, len(nodes))
	for _, node := range nodes {
		entry := queuedEntry{Number: node.PR.Number}
		if node.Head != nil {
			entry.Group = node.Head.OID
		}
		entries = append(entries, entry)
	}
	return entries, nil
}
