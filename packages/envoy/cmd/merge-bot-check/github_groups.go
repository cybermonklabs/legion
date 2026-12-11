package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
)

const queueWriterAppID int64 = 5341240

// The head check and enqueue use the same immutable installation token.
func requiredEnqueueIdentity(pr pullRequest) bool {
	check := pr.EnqueueCheck
	return pr.Head != "" && check != nil && check.ID > 0 && check.Name == "merge-bot" && check.HeadSHA == pr.Head && check.App.ID == queueWriterAppID
}

func collectGithubGroups(ctx context.Context, c *apiClient, o options, data any) error {
	if strings.EqualFold(o.repo, "cybermonklabs/legion") {
		return fmt.Errorf("github-groups refuses the production repository")
	}
	if c.githubToken == "" {
		return fmt.Errorf("GH_TOKEN is required for scratch repository writes")
	}
	r := data.(*githubGroupsRecord)
	r.Repo = o.repo
	r.Entries = o.entries
	r.LastGroupDiffers = o.lastGroupDiffers
	var summaries []struct {
		ID int64 `json:"id"`
	}
	if err := c.pages(ctx, "/repos/"+o.repo+"/rulesets", "", func(raw json.RawMessage) error {
		var s struct {
			ID int64 `json:"id"`
		}
		if err := json.Unmarshal(raw, &s); err != nil {
			return err
		}
		summaries = append(summaries, s)
		return nil
	}); err != nil {
		return err
	}
	for _, summary := range summaries {
		var rules ruleset
		if err := c.get(ctx, fmt.Sprintf("/repos/%s/rulesets/%d", o.repo, summary.ID), &rules); err != nil {
			return err
		}
		for _, rule := range rules.Rules {
			if rule.Type == "merge_queue" {
				if r.Ruleset.ID != 0 {
					return fmt.Errorf("scratch repository has multiple merge queue rulesets")
				}
				r.Ruleset = rules
				settings := checkMergeQueueSettings(rules)
				if len(settings.unknown) > 0 || len(settings.failures) > 0 {
					return fmt.Errorf("scratch merge queue: %s", strings.Join(append(settings.unknown, settings.failures...), "; "))
				}
			}
		}
	}
	if r.Ruleset.ID == 0 {
		return fmt.Errorf("scratch repository has no merge queue ruleset")
	}
	var repo struct {
		DefaultBranch string `json:"default_branch"`
	}
	if err := c.get(ctx, "/repos/"+o.repo, &repo); err != nil {
		return err
	}
	if repo.DefaultBranch != "main" {
		return fmt.Errorf("scratch repository default branch must be main")
	}
	var ref struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := c.get(ctx, "/repos/"+o.repo+"/git/ref/heads/main", &ref); err != nil {
		return err
	}
	baseTree, err := c.tree(ctx, o.repo, ref.Object.SHA)
	if err != nil {
		return err
	}
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	prefix := "merge-bot-drill-" + hex.EncodeToString(nonce[:])
	var changes []map[string]any
	for n := 1; n <= o.entries; n++ {
		change := map[string]any{"path": fmt.Sprintf("%s/%d.txt", prefix, n), "mode": "100644", "type": "blob", "content": fmt.Sprintf("merge queue measurement %d\n", n)}
		changes = append(changes, change)
		var tree struct {
			SHA string `json:"sha"`
		}
		if err := c.send(ctx, http.MethodPost, "/repos/"+o.repo+"/git/trees", map[string]any{"base_tree": baseTree, "tree": []any{change}}, &tree); err != nil {
			return err
		}
		var commit struct {
			SHA string `json:"sha"`
		}
		if err := c.send(ctx, http.MethodPost, "/repos/"+o.repo+"/git/commits", map[string]any{"message": fmt.Sprintf("test: measure merge queue entry %d", n), "tree": tree.SHA, "parents": []string{ref.Object.SHA}}, &commit); err != nil {
			return err
		}
		branch := fmt.Sprintf("%s/%d", prefix, n)
		if err := c.send(ctx, http.MethodPost, "/repos/"+o.repo+"/git/refs", map[string]any{"ref": "refs/heads/" + branch, "sha": commit.SHA}, nil); err != nil {
			return err
		}
		var opened struct {
			Number int `json:"number"`
		}
		if err := c.send(ctx, http.MethodPost, "/repos/"+o.repo+"/pulls", map[string]any{"title": fmt.Sprintf("test: measure merge queue entry %d", n), "head": branch, "base": "main", "body": "One-file pull request for the merge queue measurement."}, &opened); err != nil {
			return err
		}
		pr, err := c.pullRequest(ctx, o.repo, opened.Number)
		if err != nil {
			return err
		}
		r.PullRequests = append(r.PullRequests, pr)
		for _, name := range []string{"pr-title", "merge-bot"} {
			check, err := c.postMeasurementCheck(ctx, o.repo, commit.SHA, name, "success")
			if err != nil {
				return err
			}
			if name == "merge-bot" {
				r.PullRequests[len(r.PullRequests)-1].EnqueueCheck = &check
				if !requiredEnqueueIdentity(r.PullRequests[len(r.PullRequests)-1]) {
					return fmt.Errorf("#%d enqueue App identity cannot be proved as %d", pr.Number, queueWriterAppID)
				}
			}
		}
	}
	if o.lastGroupDiffers {
		changes = append(changes, map[string]any{"path": prefix + "/different-tree.txt", "mode": "100644", "type": "blob", "content": "The tested tree differs from the final group.\n"})
	}
	var tested struct {
		SHA string `json:"sha"`
	}
	if err := c.send(ctx, http.MethodPost, "/repos/"+o.repo+"/git/trees", map[string]any{"base_tree": baseTree, "tree": changes}, &tested); err != nil {
		return err
	}
	r.TestedTree = tested.SHA
	for _, pr := range r.PullRequests {
		var answer json.RawMessage
		if err := c.graphql(ctx, `mutation($id:ID!){enqueuePullRequest(input:{pullRequestId:$id}){mergeQueueEntry{id}}}`, map[string]any{"id": pr.NodeID}, &answer); err != nil {
			return err
		}
	}
	bounded, cancel := context.WithTimeout(ctx, 20*time.Minute)
	defer cancel()
	posted := map[string]bool{}
	for {
		groups, err := c.queuedMeasurementGroups(bounded, o.repo)
		if err != nil {
			return err
		}
		finalBuilt := false
		for _, group := range groups {
			if len(group.Members) == o.entries {
				finalBuilt = true
			}
		}
		for _, group := range groups {
			if !finalBuilt {
				continue
			}
			if posted[group.HeadSHA] {
				continue
			}
			for _, number := range group.Members {
				found := false
				for _, pr := range r.PullRequests {
					if pr.Number == number {
						found = true
					}
				}
				if !found {
					return fmt.Errorf("scratch queue holds unrelated pull request #%d", number)
				}
			}
			group.Tree, err = c.tree(bounded, o.repo, group.HeadSHA)
			if err != nil {
				return err
			}
			group.CheckConclusion = "failure"
			if group.Tree == r.TestedTree {
				group.CheckConclusion = "success"
			}
			check, err := c.postMeasurementCheck(bounded, o.repo, group.HeadSHA, "merge-bot", group.CheckConclusion)
			if err != nil {
				return err
			}
			group.CheckAt = check.CompletedAt
			group.Checks, err = c.checks(bounded, o.repo, group.HeadSHA)
			if err != nil {
				return err
			}
			r.Groups = append(r.Groups, group)
			posted[group.HeadSHA] = true
		}
		allMerged := true
		for i, pr := range r.PullRequests {
			updated, err := c.pullRequest(bounded, o.repo, pr.Number)
			if err != nil {
				return err
			}
			updated.EnqueueCheck = pr.EnqueueCheck
			r.PullRequests[i] = updated
			if updated.MergedAt == nil {
				allMerged = false
			}
		}
		finalObserved := false
		for _, group := range r.Groups {
			if len(group.Members) == o.entries {
				finalObserved = true
			}
		}
		if allMerged || (o.lastGroupDiffers && finalObserved && len(groups) == 0) {
			break
		}
		if len(groups) == 0 && len(r.Groups) > 0 {
			break
		}
		select {
		case <-bounded.Done():
			return fmt.Errorf("merge queue measurement did not finish: %w", bounded.Err())
		case <-time.After(5 * time.Second):
		}
	}
	for _, pr := range r.PullRequests {
		events, err := c.timeline(ctx, o.repo, pr.Number)
		if err != nil {
			return err
		}
		for i := range events {
			events[i].Head = pr.Head
		}
		r.Timeline = append(r.Timeline, events...)
	}
	// Re-read checks after completion, since pr-title may finish after our post.
	for i := range r.Groups {
		checks, err := c.checks(ctx, o.repo, r.Groups[i].HeadSHA)
		if err != nil {
			return err
		}
		r.Groups[i].Checks = checks
	}
	return nil
}

func (c *apiClient) postMeasurementCheck(ctx context.Context, repo, sha, name, conclusion string) (checkRun, error) {
	at := time.Now().UTC()
	var answer checkRun
	err := c.send(ctx, http.MethodPost, "/repos/"+repo+"/check-runs", map[string]any{"name": name, "head_sha": sha, "status": "completed", "conclusion": conclusion, "completed_at": at.Format(time.RFC3339Nano), "output": map[string]string{"title": "Merge queue tree measurement", "summary": "The check compares this group's root tree with the recorded tested tree."}}, &answer)
	if err != nil {
		return checkRun{}, err
	}
	if answer.CompletedAt.IsZero() {
		answer.CompletedAt = at
	}
	return answer, nil
}

func (c *apiClient) checks(ctx context.Context, repo, sha string) ([]checkRun, error) {
	var checks []checkRun
	err := c.pages(ctx, "/repos/"+repo+"/commits/"+sha+"/check-runs", "check_runs", func(raw json.RawMessage) error {
		var check checkRun
		if err := json.Unmarshal(raw, &check); err != nil {
			return err
		}
		checks = append(checks, check)
		return nil
	})
	return checks, err
}

func (c *apiClient) queuedMeasurementGroups(ctx context.Context, repo string) ([]measuredGroup, error) {
	owner, name, _ := strings.Cut(repo, "/")
	var response struct {
		Repository struct {
			Queue *struct {
				Entries struct {
					PageInfo struct {
						Next bool `json:"hasNextPage"`
					} `json:"pageInfo"`
					Nodes []struct {
						Head *struct {
							OID string `json:"oid"`
						} `json:"headCommit"`
						PR struct {
							Number int `json:"number"`
						} `json:"pullRequest"`
						Position int `json:"position"`
					} `json:"nodes"`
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
	slices.SortFunc(nodes, func(a, b struct {
		Head *struct {
			OID string `json:"oid"`
		} `json:"headCommit"`
		PR struct {
			Number int `json:"number"`
		} `json:"pullRequest"`
		Position int `json:"position"`
	}) int {
		return a.Position - b.Position
	})
	var groups []measuredGroup
	var members []int
	for _, node := range nodes {
		members = append(members, node.PR.Number)
		if node.Head == nil || node.Head.OID == "" {
			continue
		}
		if len(groups) > 0 && groups[len(groups)-1].HeadSHA == node.Head.OID {
			groups[len(groups)-1].Members = slices.Clone(members)
		} else {
			groups = append(groups, measuredGroup{HeadSHA: node.Head.OID, Members: slices.Clone(members)})
		}
	}
	return groups, nil
}

func checkGithubGroups(data any, o options) result {
	r := data.(*githubGroupsRecord)
	var out result
	if len(r.PullRequests) == 0 || len(r.Groups) == 0 || len(r.Timeline) == 0 {
		out.unread("measurement enumerated no pull requests, merge groups or timeline events")
		return out
	}
	if r.TestedTree == "" || r.Entries <= 0 {
		out.unread("measurement has no tested tree or entry count")
		return out
	}
	if len(r.PullRequests) != r.Entries {
		out.fail("measurement has %d pull requests, expected %d", len(r.PullRequests), r.Entries)
	}
	if o.lastGroupDiffers != r.LastGroupDiffers {
		out.fail("record does not match --last-group-differs")
	}
	contexts, err := requiredContexts(r.Ruleset)
	if err != nil {
		out.unread("%v", err)
	} else {
		for _, name := range []string{"pr-title", "merge-bot"} {
			if !slices.Contains(contexts, name) {
				out.fail("ruleset does not require %s", name)
			}
		}
	}
	settings := checkMergeQueueSettings(r.Ruleset)
	out.unknown = append(out.unknown, settings.unknown...)
	out.failures = append(out.failures, settings.failures...)
	members := make([]int, len(r.PullRequests))
	for i, pr := range r.PullRequests {
		members[i] = pr.Number
		if !requiredEnqueueIdentity(pr) {
			out.unread("#%d enqueue App identity cannot be proved as %d", pr.Number, queueWriterAppID)
		}
	}
	var final *measuredGroup
	for i := range r.Groups {
		g := &r.Groups[i]
		if g.HeadSHA == "" || g.Tree == "" || g.CheckAt.IsZero() {
			out.unread("merge group has unreadable tree or check time")
			continue
		}
		want := "failure"
		if g.Tree == r.TestedTree {
			want = "success"
		}
		if g.CheckConclusion != want {
			out.fail("merge group %s check is %s, expected %s by its tree", g.HeadSHA, g.CheckConclusion, want)
		}
		if len(g.Members) == r.Entries {
			if final != nil && final.HeadSHA != g.HeadSHA {
				out.fail("measurement has multiple final merge groups")
			}
			final = g
		}
	}
	if final == nil {
		out.fail("measurement has no final merge group of all %d entries", r.Entries)
	} else if !slices.Equal(final.Members, members) {
		out.fail("final merge group does not hold every pull request in enqueue order")
	}
	for n := 1; n < len(members); n++ {
		observed := false
		for _, g := range r.Groups {
			if !slices.Equal(g.Members, members[:n]) || g.HeadSHA == "" || g.Tree == "" || g.CheckAt.IsZero() || g.CheckConclusion == "" {
				continue
			}
			observed = true
			if g.CheckConclusion != "failure" {
				out.fail("earlier merge group %s with %d members did not fail", g.HeadSHA, n)
			}
		}
		if !observed {
			out.unread("earlier merge group with %d members has no recorded result", n)
		}
	}
	var mergedAt *time.Time
	for _, pr := range r.PullRequests {
		added := false
		for _, event := range r.Timeline {
			if event.Number == pr.Number && event.Action == "add" {
				added = true
			}
		}
		if !added {
			out.unread("#%d has no AddedToMergeQueueEvent", pr.Number)
		}
		if r.LastGroupDiffers {
			if pr.MergedAt != nil {
				out.fail("#%d merged despite the different final tree", pr.Number)
			}
			continue
		}
		if pr.MergedAt == nil {
			out.fail("#%d did not merge with the group", pr.Number)
			continue
		}
		if final != nil && pr.MergedAt.Before(final.CheckAt) {
			out.fail("#%d merged before the last group passed", pr.Number)
		}
		if mergedAt != nil && !mergedAt.Equal(*pr.MergedAt) {
			out.fail("#%d merged separately from the group", pr.Number)
		}
		mergedAt = pr.MergedAt
		if final != nil && !slices.Contains(final.Members, pr.Number) {
			out.fail("#%d is absent from the final merge group", pr.Number)
		}
	}
	if final != nil {
		if r.LastGroupDiffers {
			if final.Tree == r.TestedTree {
				out.fail("last merge group did not differ from the tested tree")
			}
		} else {
			if final.Tree != r.TestedTree || final.CheckConclusion != "success" {
				out.fail("last merge group did not pass at the tested tree")
			}
			passed := false
			for _, check := range final.Checks {
				if check.Name == "pr-title" && check.Conclusion == "success" {
					passed = true
				}
			}
			if !passed {
				out.fail("last merge group has no passed pr-title check")
			}
		}
	}
	return out
}

func checkMergeQueueSettings(r ruleset) result {
	var out result
	count := 0
	for _, rule := range r.Rules {
		if rule.Type != "merge_queue" {
			continue
		}
		count++
		p := rule.Parameters
		for _, setting := range []struct {
			name  string
			value *int
			want  int
		}{
			{"max_entries_to_build", p.MaxBuild, 50},
			{"max_entries_to_merge", p.MaxMerge, 50},
			{"min_entries_to_merge", p.MinMerge, 1},
			{"min_entries_to_merge_wait_minutes", p.MinWaitMinutes, 0},
		} {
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
