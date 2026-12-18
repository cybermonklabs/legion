package main

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
)

// The scratch-repository operations github-groups and handover share beside the guard in
// scratch_repository.go: the queue read, the queue settings and opening a pull request.

// openScratchPull commits entries (git tree entries) on base and its tree baseTree, pushes the
// commit to branch, and opens a pull request of it against main, answered as GitHub reads it. It
// refuses a pull request whose head is not that commit, so a run measures only its own commits.
func (c *apiClient) openScratchPull(ctx context.Context, repo, base, baseTree, branch, title, body string, entries []any) (pullRequest, error) {
	return c.openScratchPullOn(ctx, repo, base, baseTree, branch, "main", title, body, entries)
}

// openScratchPullOn is openScratchPull against the branch target, as a stack's upper layer targets
// the layer below it.
func (c *apiClient) openScratchPullOn(ctx context.Context, repo, base, baseTree, branch, target, title, body string, entries []any) (pullRequest, error) {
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

// checkMergeQueueSettings checks the queue settings of ruleset 12331919 after the cutover: 50
// entries to build and to merge, HEADGREEN, SQUASH, a minimum of 1 with no wait, and a positive
// check-response timeout.
func checkMergeQueueSettings(r ruleset) result {
	var out result
	count := 0
	for _, rule := range r.Rules {
		if rule.Type != "merge_queue" {
			continue
		}
		count++
		p := rule.Parameters
		type intSetting struct {
			name  string
			value *int
			want  int
		}
		ints := []intSetting{{"max_entries_to_build", p.MaxBuild, 50}, {"max_entries_to_merge", p.MaxMerge, 50}, {"min_entries_to_merge", p.MinMerge, 1}, {"min_entries_to_merge_wait_minutes", p.MinWaitMinutes, 0}}
		for _, setting := range ints {
			if setting.value == nil {
				out.unread("merge queue %s is unreadable", setting.name)
			} else if *setting.value != setting.want {
				out.fail("merge queue %s is %d, want %d", setting.name, *setting.value, setting.want)
			}
		}
		for _, setting := range []struct {
			name  string
			value *string
			want  string
		}{
			{"grouping_strategy", p.GroupingStrategy, "HEADGREEN"},
			{"merge_method", p.MergeMethod, "SQUASH"},
		} {
			if setting.value == nil {
				out.unread("merge queue %s is unreadable", setting.name)
			} else if *setting.value != setting.want {
				out.fail("merge queue %s is %q, want %s", setting.name, *setting.value, setting.want)
			}
		}
		if p.CheckTimeoutMinutes == nil {
			out.unread("merge queue check_response_timeout_minutes is unreadable")
		} else if *p.CheckTimeoutMinutes <= 0 {
			out.fail("merge queue check_response_timeout_minutes must be positive")
		}
	}
	if count != 1 {
		out.unread("measurement records %d merge queue rules, want one", count)
	}
	return out
}
