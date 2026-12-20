package main

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
)

func collectWriter(ctx context.Context, c *apiClient, o options, r *writerRecord) error {
	r.Repo = o.repo
	r.Day = o.day
	if err := c.get(ctx, "/repos/"+o.repo+"/rulesets/12331919", &r.Ruleset); err != nil {
		return err
	}
	var journal struct {
		Entries []journalEntry `json:"entries"`
	}
	if err := c.dispatchGet(ctx, "journal", o.repo, o.day, &journal); err != nil {
		return err
	}
	r.Journal = journal.Entries
	day, _ := time.Parse(time.DateOnly, o.day)
	prs, err := c.searchPRs(ctx, o.repo, "updated:>="+o.day+" created:<"+day.AddDate(0, 0, 1).Format(time.DateOnly))
	if err != nil {
		return err
	}
	for _, pr := range prs {
		events, err := c.timeline(ctx, o.repo, pr.Number)
		if err != nil {
			return err
		}
		r.Events = append(r.Events, events...)
	}
	for _, offset := range []int{-1, 0, 1} {
		var shadow struct {
			QueueReads []queueRead `json:"queue_reads"`
		}
		if err := c.dispatchGet(ctx, "shadow", o.repo, day.AddDate(0, 0, offset).Format(time.DateOnly), &shadow); err != nil {
			return err
		}
		r.QueueReads = append(r.QueueReads, shadow.QueueReads...)
	}
	return nil
}

func checkWriter(r *writerRecord, _ options) result {
	var out result
	if len(r.Events) == 0 {
		out.unread("queue timeline enumerated no events")
		return out
	}
	if r.Ruleset.ID == 0 || len(r.Ruleset.Rules) == 0 {
		out.unread("ruleset enumerated no rules")
	}
	checkBypassActors(&out, r.Ruleset)
	used := make([]bool, len(r.Journal))
	events := slices.Clone(r.Events)
	slices.SortStableFunc(events, func(a, b queueEvent) int { return a.At.Compare(b.At) })
	day, err := time.Parse(time.DateOnly, r.Day)
	if err != nil {
		out.unread("writer day is unreadable")
		return out
	}
	count := 0
	for _, event := range events {
		if event.At.Before(day) || !event.At.Before(day.AddDate(0, 0, 1)) {
			continue
		}
		count++
		head, err := boundEventHead(event, events, r.QueueReads)
		if err != nil {
			out.unread("%v", err)
			continue
		}
		event.Head = head
		if event.Head == "" || event.Number <= 0 || event.At.IsZero() {
			out.unread("queue event for #%d at %s has no bound head or time", event.Number, event.At.Format(time.RFC3339))
			continue
		}
		action := "enqueue"
		if event.Action == "remove" {
			if event.Reason == "" {
				out.unread("queue removal for #%d has no reason", event.Number)
				continue
			}
			action = "removed"
			if strings.EqualFold(event.Reason, "MANUAL") {
				action = "dequeue"
			}
		} else if event.Action != "add" {
			out.unread("queue event for #%d has unknown action %q", event.Number, event.Action)
			continue
		}
		match := -1
		for i, entry := range r.Journal {
			if used[i] || entry.Number != event.Number || entry.Head != event.Head || entry.Action != action {
				continue
			}
			if action == "removed" && !strings.EqualFold(entry.Reason, event.Reason) {
				continue
			}
			delta := entry.ConfirmedAt.Sub(event.At)
			if !entry.ConfirmedAt.IsZero() && delta >= -2*time.Minute && delta <= 2*time.Minute {
				match = i
				break
			}
		}
		if match < 0 {
			out.fail("#%d@%s %s %s has no matching %s confirmed within 2 minutes", event.Number, event.Head, event.Action, event.Reason, action)
		} else {
			used[match] = true
		}
	}
	if count == 0 {
		out.unread("queue timeline enumerated no events on %s", r.Day)
	}
	return out
}

// repositoryAdminRole is the actor_id of GitHub's repository Admin role in a ruleset's bypass list.
const repositoryAdminRole int64 = 5

// checkBypassActors lets only the repository Admin role bypass the ruleset, and only through a pull
// request: each entry must be RepositoryRole 5 in mode pull_request. GitHub returns bypass_actors
// only to a caller with write access to the ruleset, so a null or missing list is unread, not empty.
func checkBypassActors(out *result, rules ruleset) {
	if rules.BypassActors == nil {
		out.unread("ruleset bypass_actors is unreadable")
		return
	}
	for _, actor := range rules.BypassActors {
		if actor.ActorType == "RepositoryRole" && actor.ActorID != nil && *actor.ActorID == repositoryAdminRole && actor.BypassMode == "pull_request" {
			continue
		}
		id := "with no id"
		if actor.ActorID != nil {
			id = fmt.Sprint(*actor.ActorID)
		}
		out.fail("ruleset bypass actor %s %s in mode %q is not RepositoryRole %d in mode %q", actor.ActorType, id, actor.BypassMode, repositoryAdminRole, "pull_request")
	}
}

// The queue's commit is not a pull-request head. Only recorded queue reads bind
// an event to a head, within that pull request's add/remove interval.
func boundEventHead(event queueEvent, events []queueEvent, reads []queueRead) (string, error) {
	start, end := time.Time{}, time.Time{}
	if event.Action == "add" {
		start = event.At
		for _, other := range events {
			if other.Number == event.Number && other.Action == "remove" && !other.At.Before(start) && (end.IsZero() || other.At.Before(end)) {
				end = other.At
			}
		}
	} else {
		end = event.At
		for _, other := range events {
			if other.Number == event.Number && other.Action == "add" && !other.At.After(end) && (start.IsZero() || other.At.After(start)) {
				start = other.At
			}
		}
	}
	head := ""
	for _, read := range reads {
		if read.ReadAt.IsZero() || (!start.IsZero() && !read.ReadAt.After(start)) || (!end.IsZero() && !read.ReadAt.Before(end)) {
			continue
		}
		for _, group := range read.Groups {
			for _, entry := range group.Entries {
				if entry.Number == event.Number {
					if entry.Head == "" {
						return "", fmt.Errorf("queue read has no head for #%d", event.Number)
					}
					if head != "" && head != entry.Head {
						return "", fmt.Errorf("queue reads disagree on #%d at %s", event.Number, event.At.Format(time.RFC3339))
					}
					head = entry.Head
				}
			}
		}
	}
	if head == "" {
		return "", fmt.Errorf("queue event #%d at %s has no queue read in its window", event.Number, event.At.Format(time.RFC3339))
	}
	return head, nil
}

// searchPRs checks GitHub's search cap, since a truncated population cannot pass. Each page carries
// total_count, so no separate count request spends GitHub's search budget, 30 calls a minute.
func (c *apiClient) searchPRs(ctx context.Context, repo, qualifiers string) ([]pullRequest, error) {
	query := "repo:" + repo + " is:pr " + qualifiers
	path := "/search/issues?q=" + url.QueryEscape(query)
	var prs []pullRequest
	for page := 1; ; page++ {
		var result struct {
			Total      int           `json:"total_count"`
			Incomplete bool          `json:"incomplete_results"`
			Items      []pullRequest `json:"items"`
		}
		if err := c.get(ctx, fmt.Sprintf("%s&per_page=100&page=%d", path, page), &result); err != nil {
			return nil, err
		}
		if result.Incomplete || result.Total > 1000 {
			return nil, fmt.Errorf("pull-request search is incomplete (%d results)", result.Total)
		}
		if result.Items == nil {
			return nil, fmt.Errorf("pull-request search page %d has no items", page)
		}
		prs = append(prs, result.Items...)
		if len(prs) >= result.Total || len(result.Items) == 0 {
			if len(prs) != result.Total {
				return nil, fmt.Errorf("pull-request search enumerated %d of %d", len(prs), result.Total)
			}
			return prs, nil
		}
	}
}

func (c *apiClient) timeline(ctx context.Context, repo string, number int) ([]queueEvent, error) {
	owner, name, _ := strings.Cut(repo, "/")
	const query = `query($owner:String!,$repo:String!,$number:Int!,$after:String){repository(owner:$owner,name:$repo){pullRequest(number:$number){timelineItems(first:100,after:$after,itemTypes:[ADDED_TO_MERGE_QUEUE_EVENT,REMOVED_FROM_MERGE_QUEUE_EVENT]){pageInfo{hasNextPage endCursor} nodes{__typename ... on AddedToMergeQueueEvent{createdAt} ... on RemovedFromMergeQueueEvent{createdAt reason beforeCommit{oid}}}}}}}`
	var after *string
	var events []queueEvent
	for {
		var response struct {
			Repository struct {
				PullRequest *struct {
					Timeline struct {
						PageInfo struct {
							Next   bool   `json:"hasNextPage"`
							Cursor string `json:"endCursor"`
						} `json:"pageInfo"`
						Nodes []struct {
							Type         string    `json:"__typename"`
							CreatedAt    time.Time `json:"createdAt"`
							Reason       string    `json:"reason"`
							BeforeCommit *struct {
								OID string `json:"oid"`
							} `json:"beforeCommit"`
						} `json:"nodes"`
					} `json:"timelineItems"`
				} `json:"pullRequest"`
			} `json:"repository"`
		}
		if err := c.graphql(ctx, query, map[string]any{"owner": owner, "repo": name, "number": number, "after": after}, &response); err != nil {
			return nil, err
		}
		if response.Repository.PullRequest == nil {
			return nil, fmt.Errorf("timeline for #%d is unreadable", number)
		}
		page := response.Repository.PullRequest.Timeline
		for _, node := range page.Nodes {
			action := "add"
			if node.Type == "RemovedFromMergeQueueEvent" {
				action = "remove"
			}
			event := queueEvent{Number: number, Action: action, Reason: strings.ToUpper(node.Reason), At: node.CreatedAt}
			if node.BeforeCommit != nil {
				event.BeforeCommit = node.BeforeCommit.OID
			}
			events = append(events, event)
		}
		if !page.PageInfo.Next {
			return events, nil
		}
		if page.PageInfo.Cursor == "" || (after != nil && *after == page.PageInfo.Cursor) {
			return nil, fmt.Errorf("timeline for #%d has no advancing cursor", number)
		}
		cursor := page.PageInfo.Cursor
		after = &cursor
	}
}
