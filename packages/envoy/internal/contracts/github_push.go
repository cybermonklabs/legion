package contracts

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

type pushEvent struct {
	GithubEventFields
	Ref     string `json:"ref"`
	After   string `json:"after"`
	Before  string `json:"before"`
	Compare string `json:"compare"`
	Pusher  struct {
		Name string `json:"name"`
	} `json:"pusher"`
	HeadCommit struct {
		Message string `json:"message"`
	} `json:"head_commit"`
	Commits []struct{} `json:"commits"`
}

var _ = declareMapper(mapperDecl{Event: "push", Actions: everyAction(), Map: envelopeMapper(mapPush), Decode: decodeGithub[pushEvent], Kinds: []string{"push"}})

func mapPush(d githubDelivery) ([]Envelope, error) {
	e, err := typedGithub[pushEvent](d)
	if err != nil {
		return nil, err
	}
	kind, ref, ok := githubPushRefSegments(e.Ref)
	if !ok {
		return nil, nil
	}
	r := e.Repository
	o, name := r.names()
	data := map[string]string{"kind": "push", "repo": r.fullName(), "ref": e.Ref, "after": e.After, "before": e.Before, "pusher": e.Pusher.Name, "sender": e.Sender.Login, "head_subject": FirstNonEmptyLine(e.HeadCommit.Message), "commit_count": strconv.Itoa(len(e.Commits)), "compare_url": e.Compare}
	// pushed_at is GitHub's time of the push, which the merge window's decision journal takes as
	// the time of a push to the default branch.
	if at := githubTime(r.PushedAt); at != "" {
		data["pushed_at"] = at
	}
	summary := fmt.Sprintf("push to %s: %s (%s) by %s", ref, first(e.HeadCommit.Message, 70), shortSHA(e.After), e.Pusher.Name)
	return []Envelope{githubItem(d, GithubPushSubject(o, name, kind, ref), summary, data)}, nil
}
func githubPushRefSegments(ref string) (string, string, bool) {
	if s, ok := strings.CutPrefix(ref, "refs/heads/"); ok {
		return "branch", s, true
	}
	if s, ok := strings.CutPrefix(ref, "refs/tags/"); ok {
		return "tag", s, true
	}
	return "", "", false
}

// githubTime is a time GitHub gives as RFC 3339 text or, as a push event gives repository.pushed_at,
// as Unix seconds, in RFC 3339 and UTC; "" for neither.
func githubTime(n GithubNumber) string {
	switch n.kind {
	case githubNumberString:
		return n.text
	case githubNumberFloat:
		return time.Unix(int64(n.value), 0).UTC().Format(time.RFC3339)
	}
	return ""
}
