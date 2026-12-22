package contracts

import (
	"fmt"
	"strconv"
)

type pullRequestEvent struct {
	GithubEventFields
	PullRequest githubPullRequest `json:"pull_request"`
	// Number is the body's own number, which the summary of its CI copy names (githubCIDeliveryOf).
	Number GithubNumber `json:"number"`
	Before string       `json:"before"`
	// Reason is GitHub's top-level reason for the action, which it sends with dequeued (why the
	// pull request left the merge queue, MERGE where it left by merging) and with the auto-merge
	// actions; payloadJSON drops it where GitHub sent none.
	Reason string `json:"reason"`
}

var _ = declareMapper(mapperDecl{Event: "pull_request", Actions: everyAction(), Text: pullRequestText, Map: envelopeMapper(mapPullRequest), Decode: decodeGithub[pullRequestEvent], Kinds: []string{"pr"}})

func mapPullRequest(d githubDelivery) ([]Envelope, error) {
	e, err := typedGithub[pullRequestEvent](d)
	if err != nil {
		return nil, err
	}
	p, r := e.PullRequest, e.Repository
	number := p.Number.Whole()
	owner, repo := r.names()
	summary := fmt.Sprintf("pr %s: %s/%s#%s %s", e.Action, owner, repo, number, first(p.Title, 90))
	if e.Action == "closed" && p.Merged {
		summary = fmt.Sprintf("pr merged: %s/%s#%s by %s → %s", owner, repo, number, p.MergedBy.Login, shortSHA(p.MergeCommitSHA))
	}
	data := map[string]string{"kind": "pr", "action": e.Action, "repo": r.fullName(), "number": number, "title": p.Title, "url": p.HTMLURL, "head_sha": p.Head.SHA, "before": e.Before, "sender": e.Sender.Login, "head_ref": p.Head.Ref, "head_repo": p.Head.Repo.FullName, "base_ref": p.Base.Ref, "state": p.State, "draft": strconv.FormatBool(p.Draft), "stack_read": "true", "merged": strconv.FormatBool(p.Merged), "merge_commit_sha": p.MergeCommitSHA, "merged_at": p.MergedAt, "merged_by": p.MergedBy.Login, "updated_at": p.UpdatedAt, "reason": e.Reason}
	GithubTextAuthor{Author: p.User.Login, AuthorAssociation: p.AuthorAssociation}.addTo(data)
	addCappedBody(data, p.Body, maxEnvelopeTextRunes)
	if s := p.Stack; s != nil {
		data["stack_number"] = s.Number.Text()
		data["stack_base_ref"] = s.Base.Ref
		data["stack_position"] = s.Position.Text()
		data["stack_size"] = s.Size.Text()
	}
	return []Envelope{githubItem(d, resourceTopic(r, "pr", "pr", number), summary, data)}, nil
}
