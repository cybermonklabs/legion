package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cievidence"
)

const queueWriterAppID int64 = 5341240

// lastEntryToMerge bounds the time from a tested group's last queue entry to its merge (spec,
// "Measured GitHub behavior and the remaining proof"): a longer time adds more than a tenth to a
// 48-minute group run.
const lastEntryToMerge = 5 * time.Minute

// The measurement's bounds and poll interval; tests shorten them for a local stand-in.
var (
	// githubGroupsWait bounds the wait for the queue to build, merge or empty.
	githubGroupsWait = 20 * time.Minute
	// requiredChecksWait bounds the wait for each pull request's required checks.
	requiredChecksWait = 10 * time.Minute
	githubGroupsPoll   = 5 * time.Second
)

// The head check and enqueue use the same immutable installation token.
func requiredEnqueueIdentity(pr pullRequest) bool {
	check := pr.EnqueueCheck
	return pr.Head != "" && check != nil && check.ID > 0 && check.Name == "merge-bot" && check.HeadSHA == pr.Head && check.App.ID == queueWriterAppID
}

// scratchMergeQueueRuleset reads the scratch repository's one merge-queue ruleset, refused unless
// its queue settings are ruleset 12331919's. It answers what it found, also with an error, so a
// record keeps it.
func (c *apiClient) scratchMergeQueueRuleset(ctx context.Context, repo string) (ruleset, error) {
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
			if rule.Type == "merge_queue" {
				if found.ID != 0 {
					return found, fmt.Errorf("scratch repository has multiple merge queue rulesets")
				}
				found = rules
				settings := checkMergeQueueSettings(rules)
				if len(settings.unknown) > 0 || len(settings.failures) > 0 {
					return found, fmt.Errorf("scratch merge queue: %s", strings.Join(append(settings.unknown, settings.failures...), "; "))
				}
			}
		}
	}
	if found.ID == 0 {
		return found, fmt.Errorf("scratch repository has no merge queue ruleset")
	}
	return found, nil
}

// requireMainDefault refuses a scratch repository whose default branch is not main.
func (c *apiClient) requireMainDefault(ctx context.Context, repo string) error {
	var meta struct {
		DefaultBranch string `json:"default_branch"`
	}
	if err := c.get(ctx, "/repos/"+repo, &meta); err != nil {
		return err
	}
	if meta.DefaultBranch != "main" {
		return fmt.Errorf("scratch repository default branch must be main")
	}
	return nil
}

func collectGithubGroups(ctx context.Context, c *apiClient, o options, r *githubGroupsRecord) (retErr error) {
	if strings.EqualFold(o.repo, "cybermonklabs/legion") {
		return fmt.Errorf("github-groups refuses the production repository")
	}
	if c.githubToken == "" {
		return fmt.Errorf("GH_TOKEN is required for scratch repository writes")
	}
	r.Repo = o.repo
	r.Entries = o.entries
	r.LastGroupDiffers = o.lastGroupDiffers
	var err error
	if r.Ruleset, err = c.scratchMergeQueueRuleset(ctx, o.repo); err != nil {
		return err
	}
	if err := c.requireMainDefault(ctx, o.repo); err != nil {
		return err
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
		// The bot's own head check. pr-title comes from the repository's CI, as on main.
		check, err := c.postMeasurementCheck(ctx, o.repo, commit.SHA, "merge-bot", "success")
		if err != nil {
			return err
		}
		r.PullRequests[len(r.PullRequests)-1].EnqueueCheck = &check
		if !requiredEnqueueIdentity(r.PullRequests[len(r.PullRequests)-1]) {
			return fmt.Errorf("#%d enqueue App identity cannot be proved as %d", pr.Number, queueWriterAppID)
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
	if err := c.awaitRequiredChecks(ctx, o.repo, r.Ruleset, r.PullRequests); err != nil {
		return err
	}
	// Once entry begins, cleanup runs even after an ambiguous enqueue answer or a cancelled
	// measurement context. Never dequeue an entry outside this measurement.
	var entered []pullRequest
	defer func() {
		if len(entered) == 0 {
			return
		}
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		retErr = errors.Join(retErr, c.dequeueMeasurementEntries(cleanup, o.repo, entered))
	}()
	for _, pr := range r.PullRequests {
		entered = append(entered, pr)
		var answer json.RawMessage
		if err := c.graphql(ctx, `mutation($id:ID!){enqueuePullRequest(input:{pullRequestId:$id}){mergeQueueEntry{id}}}`, map[string]any{"id": pr.NodeID}, &answer); err != nil {
			return err
		}
	}
	bounded, cancel := context.WithTimeout(ctx, githubGroupsWait)
	defer cancel()
	measurementError := func(err error) error {
		if errors.Is(bounded.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
			return fmt.Errorf("merge queue measurement did not finish: %w", errors.Join(bounded.Err(), err))
		}
		return err
	}
	posted := map[string]bool{}
	finalBuilt := false
	for {
		groups, queued, err := c.queuedMeasurementGroups(bounded, o.repo)
		if err != nil {
			return measurementError(err)
		}
		r.FinalQueue = append([]int{}, queued...)
		for _, number := range queued {
			if !slices.ContainsFunc(r.PullRequests, func(pr pullRequest) bool { return pr.Number == number }) {
				return fmt.Errorf("scratch queue holds unrelated pull request #%d", number)
			}
		}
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
				return measurementError(err)
			}
			group.CheckConclusion = "failure"
			if !o.lastGroupDiffers && group.Tree == r.TestedTree {
				group.CheckConclusion = "success"
			}
			check, err := c.postMeasurementCheck(bounded, o.repo, group.HeadSHA, "merge-bot", group.CheckConclusion)
			if err != nil {
				return measurementError(err)
			}
			group.CheckAt = check.CompletedAt
			group.Checks, err = c.checks(bounded, o.repo, group.HeadSHA)
			if err != nil {
				return measurementError(err)
			}
			r.Groups = append(r.Groups, group)
			posted[group.HeadSHA] = true
		}
		allMerged := true
		for i, pr := range r.PullRequests {
			updated, err := c.pullRequest(bounded, o.repo, pr.Number)
			if err != nil {
				return measurementError(err)
			}
			updated.EnqueueCheck = pr.EnqueueCheck
			r.PullRequests[i] = updated
			if updated.MergedAt == nil {
				allMerged = false
			}
		}
		if !o.lastGroupDiffers && allMerged {
			break
		}
		if len(queued) == 0 && len(r.Groups) > 0 {
			break
		}
		select {
		case <-bounded.Done():
			return fmt.Errorf("merge queue measurement did not finish: %w", bounded.Err())
		case <-time.After(githubGroupsPoll):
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

// awaitRequiredChecks waits, within requiredChecksWait, until every required check but merge-bot
// has succeeded at each pull request's head, from the App the ruleset pins where it pins one.
// GitHub refuses to enter a pull request whose required check is missing or still running, so
// no entry is attempted before this holds; a timeout names the pull request and the check.
func (c *apiClient) awaitRequiredChecks(ctx context.Context, repo string, rules ruleset, prs []pullRequest) error {
	type required struct {
		context string
		app     int64
	}
	var checks []required
	for _, rule := range rules.Rules {
		if rule.Type != "required_status_checks" {
			continue
		}
		for _, check := range rule.Parameters.RequiredChecks {
			if check.Context != "merge-bot" {
				var app int64
				if check.IntegrationID != nil {
					app = *check.IntegrationID
				}
				checks = append(checks, required{check.Context, app})
			}
		}
	}
	bounded, cancel := context.WithTimeout(ctx, requiredChecksWait)
	defer cancel()
	for _, pr := range prs {
		for {
			missing := ""
			runs, err := c.checks(bounded, repo, pr.Head)
			if err != nil && bounded.Err() == nil {
				return err
			}
			for _, want := range checks {
				seen, allPassed := false, true
				for _, run := range runs {
					if run.Name != want.context || run.HeadSHA != pr.Head || (want.app != 0 && run.App.ID != want.app) {
						continue
					}
					seen = true
					allPassed = allPassed && run.Status == "completed" && cievidence.Conclusion(run.Conclusion).Class() == cievidence.ClassPass
				}
				if !seen || !allPassed {
					missing = want.context
					break
				}
			}
			if err == nil && missing == "" {
				break
			}
			select {
			case <-bounded.Done():
				return fmt.Errorf("#%d: required check %s did not succeed at head %s within %s, so it was not entered", pr.Number, missing, pr.Head, requiredChecksWait)
			case <-time.After(githubGroupsPoll):
			}
		}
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
	return pageList[checkRun](ctx, c, "/repos/"+repo+"/commits/"+sha+"/check-runs", "check_runs")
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

func (c *apiClient) queuedMeasurementGroups(ctx context.Context, repo string) ([]measuredGroup, []int, error) {
	entries, err := c.mergeQueueEntries(ctx, repo)
	if err != nil {
		return nil, nil, err
	}
	var groups []measuredGroup
	var members []int
	for _, entry := range entries {
		members = append(members, entry.Number)
		if entry.Group == "" {
			continue
		}
		if len(groups) > 0 && groups[len(groups)-1].HeadSHA == entry.Group {
			groups[len(groups)-1].Members = slices.Clone(members)
		} else {
			groups = append(groups, measuredGroup{HeadSHA: entry.Group, Members: slices.Clone(members)})
		}
	}
	return groups, members, nil
}

// dequeueMeasurementEntries removes only pull requests whose enqueue this command attempted.
// A separate context lets cleanup run when the measurement timed out. If the queue cannot be
// read, attempt all of those entries and report the unreadable queue and any refusals.
func (c *apiClient) dequeueMeasurementEntries(ctx context.Context, repo string, entered []pullRequest) error {
	_, queued, readErr := c.queuedMeasurementGroups(ctx, repo)
	var cleanupErr error
	if readErr != nil {
		cleanupErr = fmt.Errorf("read queue for cleanup: %w", readErr)
	}
	for _, pr := range entered {
		if readErr == nil && !slices.Contains(queued, pr.Number) {
			continue
		}
		var answer json.RawMessage
		if err := c.graphql(ctx, `mutation($id:ID!){dequeuePullRequest(input:{pullRequestId:$id}){clientMutationId}}`, map[string]any{"id": pr.NodeID}, &answer); err != nil {
			cleanupErr = errors.Join(cleanupErr, fmt.Errorf("dequeue #%d: %w", pr.Number, err))
		}
	}
	return cleanupErr
}

func checkGithubGroups(r *githubGroupsRecord, o options) result {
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
	if r.LastGroupDiffers {
		if r.FinalQueue == nil {
			out.unread("final queue is unreadable")
		} else if len(r.FinalQueue) != 0 {
			out.fail("final queue still has entries: %v", r.FinalQueue)
		}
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
			if !cievidence.Conclusion(g.CheckConclusion).IsExactFailure() {
				out.fail("earlier merge group %s with %d members did not fail", g.HeadSHA, n)
			}
		}
		if !observed {
			out.unread("earlier merge group with %d members has no recorded result", n)
		}
	}
	var mergedAt *time.Time
	var lastEntry, lastMerge time.Time
	entriesTimed := true
	for _, pr := range r.PullRequests {
		added := false
		for _, event := range r.Timeline {
			if event.Number != pr.Number || event.Action != "add" {
				continue
			}
			added = true
			if event.At.IsZero() {
				entriesTimed = false
				out.unread("#%d has an AddedToMergeQueueEvent with no time", pr.Number)
			} else if event.At.After(lastEntry) {
				lastEntry = event.At
			}
		}
		if !added {
			entriesTimed = false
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
		if pr.MergedAt.After(lastMerge) {
			lastMerge = *pr.MergedAt
		}
		if final != nil && !slices.Contains(final.Members, pr.Number) {
			out.fail("#%d is absent from the final merge group", pr.Number)
		}
	}
	if !r.LastGroupDiffers && entriesTimed && !lastMerge.IsZero() {
		if wait := lastMerge.Sub(lastEntry); wait > lastEntryToMerge {
			out.fail("the group merged %s from the last entry at %s, more than %s", wait, lastEntry.Format(time.RFC3339), lastEntryToMerge)
		}
	}
	if final != nil {
		if r.LastGroupDiffers {
			if final.Tree == r.TestedTree {
				out.fail("last merge group did not differ from the tested tree")
			}
		} else {
			if final.Tree != r.TestedTree || cievidence.Conclusion(final.CheckConclusion).Class() != cievidence.ClassPass {
				out.fail("last merge group did not pass at the tested tree")
			}
			passed := false
			for _, check := range final.Checks {
				if check.Name == "pr-title" && cievidence.Conclusion(check.Conclusion).Class() == cievidence.ClassPass {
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
