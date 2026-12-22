package contracts

import "fmt"

type reviewEvent struct {
	GithubEventFields
	PullRequest githubPullRequest `json:"pull_request"`
	Review      struct {
		ID                GithubNumber `json:"id"`
		Body              string       `json:"body"`
		User              GithubUser   `json:"user"`
		AuthorAssociation string       `json:"author_association"`
		HTMLURL           string       `json:"html_url"`
		State             string       `json:"state"`
		SubmittedAt       string       `json:"submitted_at"`
		CommitID          string       `json:"commit_id"`
	} `json:"review"`
}

var _ = declareMapper(mapperDecl{Event: "pull_request_review", Actions: everyAction(), Text: reviewText, Map: envelopeMapper(mapReview), Decode: decodeGithub[reviewEvent], Kinds: []string{"pr", "review"}})

func mapReview(d githubDelivery) ([]Envelope, error) {
	e, err := typedGithub[reviewEvent](d)
	if err != nil {
		return nil, err
	}
	r, v, p := e.Repository, e.Review, e.PullRequest
	n := p.Number.Whole()
	o, name := r.names()
	summary := fmt.Sprintf("review %s on %s/%s#%s by %s", v.State, o, name, n, v.User.Login)
	if v.Body != "" {
		summary += ": " + first(v.Body, 80)
	}
	data := map[string]string{"kind": "review", "action": e.Action, "repo": r.fullName(), "number": n, "title": p.Title, "parent_kind": "pr", "url": v.HTMLURL, "state": v.State, "review_id": v.ID.Whole(), "submitted_at": v.SubmittedAt, "commit_id": v.CommitID, "head_sha": p.Head.SHA}
	GithubTextAuthor{Author: v.User.Login, AuthorAssociation: v.AuthorAssociation}.addTo(data)
	markLegionFooter(data, v.Body)
	addCappedBody(data, v.Body, maxEnvelopeBodyRunes)
	mention := ""
	if e.Action == "submitted" {
		mention = v.Body
	}
	return mentionCopies(d, r, "pr", n, mention, githubItem(d, resourceTopic(r, "pr", "review", n), summary, data)), nil
}
