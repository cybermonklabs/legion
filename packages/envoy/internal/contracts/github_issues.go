package contracts

import "fmt"

type issuesEvent struct {
	GithubEventFields
	Issue githubIssue `json:"issue"`
}

var _ = declareMapper(mapperDecl{Event: "issues", Actions: everyAction(), Text: issueText, Map: envelopeMapper(mapIssues), Decode: decodeGithub[issuesEvent], Kinds: []string{"issue"}})

func mapIssues(d githubDelivery) ([]Envelope, error) {
	e, err := typedGithub[issuesEvent](d)
	if err != nil {
		return nil, err
	}
	i, r := e.Issue, e.Repository
	n := i.Number.Whole()
	o, name := r.names()
	data := map[string]string{"kind": "issue", "action": e.Action, "repo": r.fullName(), "number": n, "title": i.Title, "url": i.HTMLURL}
	i.author().addTo(data)
	addCappedBody(data, i.Body, maxEnvelopeTextRunes)
	return []Envelope{githubItem(d, resourceTopic(r, "issue", "issue", n), fmt.Sprintf("issue %s: %s/%s#%s %s", e.Action, o, name, n, first(i.Title, 90)), data)}, nil
}
