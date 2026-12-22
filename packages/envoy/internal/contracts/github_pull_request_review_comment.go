package contracts

import (
	"fmt"
	"strconv"
)

type reviewCommentEvent struct {
	GithubEventFields
	PullRequest githubPullRequest `json:"pull_request"`
	Comment     githubComment     `json:"comment"`
	// Changes is what an edited delivery says the edit changed: GitHub writes changes.body, the
	// body before the edit, only when the edit changed the body.
	Changes struct {
		Body jsonPresent `json:"body"`
	} `json:"changes"`
}

var _ = declareMapper(mapperDecl{Event: "pull_request_review_comment", Actions: everyAction(), Text: commentText, Map: envelopeMapper(mapReviewComment), Decode: decodeGithub[reviewCommentEvent], Kinds: []string{"pr", "comment"}})

func mapReviewComment(d githubDelivery) ([]Envelope, error) {
	e, err := typedGithub[reviewCommentEvent](d)
	if err != nil {
		return nil, err
	}
	r, c, p := e.Repository, e.Comment, e.PullRequest
	n := p.Number.Whole()
	o, name := r.names()
	line := c.line()
	summary := fmt.Sprintf("review comment %s on %s/%s#%s by %s (%s:%s)", e.Action, o, name, n, c.User.Login, c.Path, line)
	if e.Action == "created" {
		summary = fmt.Sprintf("review comment on %s/%s#%s by %s (%s:%s): %s", o, name, n, c.User.Login, c.Path, line, first(c.Body, 80))
	}
	data := map[string]string{"kind": "comment", "action": e.Action, "repo": r.fullName(), "number": n, "title": p.Title, "parent_kind": "pr", "url": c.HTMLURL, "path": c.Path, "head_sha": p.Head.SHA, "line": line}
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
	return mentionCopies(d, r, "pr", n, mention, githubItem(d, resourceTopic(r, "pr", "comment", n), summary, data)), nil
}
