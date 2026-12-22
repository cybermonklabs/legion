package contracts

import (
	"fmt"
	"strconv"
)

type issueCommentEvent struct {
	GithubEventFields
	Issue   githubIssue   `json:"issue"`
	Comment githubComment `json:"comment"`
	// Changes is what an edited delivery says the edit changed: GitHub writes changes.body, the
	// body before the edit, only when the edit changed the body.
	Changes struct {
		Body jsonPresent `json:"body"`
	} `json:"changes"`
}

var _ = declareMapper(mapperDecl{Event: "issue_comment", Actions: everyAction(), Text: commentText, Map: envelopeMapper(mapIssueComment), Decode: decodeGithub[issueCommentEvent], Kinds: []string{"issue", "pr", "comment"}})

func mapIssueComment(d githubDelivery) ([]Envelope, error) {
	e, err := typedGithub[issueCommentEvent](d)
	if err != nil {
		return nil, err
	}
	r, c := e.Repository, e.Comment
	n := e.Issue.Number.Whole()
	parent := "issue"
	if e.Issue.PullRequest {
		parent = "pr"
	}
	o, name := r.names()
	summary := fmt.Sprintf("comment %s on %s/%s#%s by %s", e.Action, o, name, n, c.User.Login)
	if e.Action == "created" {
		summary = fmt.Sprintf("comment on %s/%s#%s by %s: %s", o, name, n, c.User.Login, first(c.Body, 100))
	}
	data := map[string]string{"kind": "comment", "action": e.Action, "repo": r.fullName(), "number": n, "title": e.Issue.Title, "parent_kind": parent, "url": c.HTMLURL}
	c.author().addTo(data)
	markLegionFooter(data, c.Body)
	if e.Action == "edited" {
		data["body_changed"] = strconv.FormatBool(bool(e.Changes.Body))
	} else {
		addCappedBody(data, c.Body, maxEnvelopeBodyRunes)
	}
	mention := ""
	if e.Action == "created" {
		mention = c.Body
	}
	return mentionCopies(d, r, parent, n, mention, githubItem(d, resourceTopic(r, parent, "comment", n), summary, data)), nil
}
