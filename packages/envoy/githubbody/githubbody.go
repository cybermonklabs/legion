// Package githubbody reads the GitHub body an envelope of GitHub's lane carries: github_event and
// github_body, GitHub's bytes as it sent them, or github_body_omitted, the marker of a body too
// large for one message, which names the delivery's object so its reader reads that object from
// GitHub once. Each object kind's view of a body (a pull request, a review, a push) is added beside
// Of by the change that moves that kind's readers to the body.
//
// It is public so that the Legion daemon, a Go module of its own, reads a body as Dispatch does.
package githubbody

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

// ErrNone: the envelope carries neither github_body nor github_body_omitted (a listener before
// bodies, or ENVOY_GITHUB_BODIES off). A consumer then reads the capped payload.
var ErrNone = errors.New("the envelope carries no GitHub body")

// ErrOtherObject: the body names a repository, or a number, other than the envelope's subject: a
// renamed repository's copy under its former name, or a forged envelope.
var ErrOtherObject = errors.New("the body names another repository or object than its subject")

// Body is an envelope's GitHub body: Event always; Raw when it came whole; Omitted for a marker.
type Body struct {
	Event   string
	Raw     json.RawMessage
	Omitted *listenerwire.EnvelopeGithubBodyOmitted
}

// Of reads env's body and checks its repository (the body's repository.full_name, or the
// marker's repository), owner and name each through contracts.SanitizeSubjectSegment and without
// case, as GitHub compares names, against the subject's owner and repository tokens, and, for a
// subject that names pr.<n> or issue.<n>, the body's number against n. It answers ErrNone for an
// envelope with no body, and ErrOtherObject for a body of another object than its subject's.
func Of(env listenerwire.Envelope) (Body, error) {
	if env.GithubBody == "" && env.GithubBodyOmitted == nil {
		return Body{}, ErrNone
	}
	owner, repo, number, ok := subjectObject(env.Topic)
	if !ok {
		return Body{}, fmt.Errorf("%w: %s is no subject of GitHub's lane", ErrOtherObject, env.Topic)
	}
	if marker := env.GithubBodyOmitted; marker != nil {
		bodyOwner, bodyRepo, _ := strings.Cut(marker.Repository, "/")
		if !sameRepository(bodyOwner, bodyRepo, owner, repo) {
			return Body{}, fmt.Errorf("%w: the marker on %s names %s", ErrOtherObject, env.Topic, marker.Repository)
		}
		if number != "" && marker.Number != number {
			return Body{}, fmt.Errorf("%w: the marker on %s names number %q", ErrOtherObject, env.Topic, marker.Number)
		}
		return Body{Event: env.GithubEvent, Omitted: marker}, nil
	}
	raw := json.RawMessage(env.GithubBody)
	var named identity
	if err := json.Unmarshal(raw, &named); err != nil {
		return Body{}, fmt.Errorf("decode the github_body on %s: %w", env.Topic, err)
	}
	bodyOwner, bodyRepo := named.repository()
	if !sameRepository(bodyOwner, bodyRepo, owner, repo) {
		return Body{}, fmt.Errorf("%w: the body on %s names %s/%s", ErrOtherObject, env.Topic, bodyOwner, bodyRepo)
	}
	if number != "" {
		if got := named.number(env.GithubEvent); got != number {
			return Body{}, fmt.Errorf("%w: the %s body on %s names number %q", ErrOtherObject, env.GithubEvent, env.Topic, got)
		}
	}
	return Body{Event: env.GithubEvent, Raw: raw}, nil
}

func subjectObject(subject string) (owner, repo, number string, ok bool) {
	rest, ok := strings.CutPrefix(subject, contracts.GithubTopicPrefix)
	if !ok {
		return "", "", "", false
	}
	tokens := strings.Split(rest, ".")
	if len(tokens) < 3 || tokens[0] == "" || tokens[1] == "" {
		return "", "", "", false
	}
	if len(tokens) >= 4 && (tokens[2] == "pr" || tokens[2] == "issue") {
		number = tokens[3]
	}
	return tokens[0], tokens[1], number, true
}

func sameRepository(owner, name, ownerToken, repoToken string) bool {
	return strings.EqualFold(contracts.SanitizeSubjectSegment(owner), ownerToken) &&
		strings.EqualFold(contracts.SanitizeSubjectSegment(name), repoToken)
}

type identity struct {
	Action     string `json:"action"`
	Repository struct {
		FullName string `json:"full_name"`
		Name     string `json:"name"`
		Owner    struct {
			Login string `json:"login"`
		} `json:"owner"`
	} `json:"repository"`
	PullRequest numbered `json:"pull_request"`
	Issue       numbered `json:"issue"`
	SubIssue    numbered `json:"sub_issue"`
	ParentIssue numbered `json:"parent_issue"`
}

type numbered struct {
	Number json.Number `json:"number"`
}

func (i identity) repository() (owner, name string) {
	owner, name, _ = strings.Cut(i.Repository.FullName, "/")
	if owner == "" || name == "" {
		owner, name = i.Repository.Owner.Login, i.Repository.Name
	}
	if owner == "" {
		owner = "unknown"
	}
	if name == "" {
		name = "unknown"
	}
	return owner, name
}

func (i identity) number(event string) string {
	switch event {
	case "pull_request", "pull_request_review", "pull_request_review_comment":
		return i.PullRequest.Number.String()
	case "issues", "issue_comment":
		return i.Issue.Number.String()
	case "sub_issues":
		if strings.HasPrefix(i.Action, "parent_issue_") {
			return i.SubIssue.Number.String()
		}
		return i.ParentIssue.Number.String()
	}
	return ""
}
