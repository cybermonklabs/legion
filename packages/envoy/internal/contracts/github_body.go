package contracts

import (
	"slices"
	"strings"
)

// GithubBodyHeadroom is what the listener leaves free under the hub's max payload on an envelope
// that carries GitHub's body: an envelope whose encoding is above the max payload less this goes
// as its marker (GithubBodyMarker). The session relay republishes a stored message with headers of
// its own and drops one the hub then refuses as too large (cmd/listener's session relay), so a
// body stored whole within this of the limit would reach no session.
const GithubBodyHeadroom = 8 << 10

var githubBodyEvents = []string{
	"pull_request", "pull_request_review", "pull_request_review_comment", "issue_comment", "issues",
	"sub_issues", "push", "merge_group", "repository_ruleset",
	GitHubAuthorityKindRepository, GitHubAuthorityKindInstallation,
	GitHubAuthorityKindInstallationRepositories, GitHubAuthorityKindAuthorization,
}

func githubBodyEvent(event string) bool {
	return slices.Contains(githubBodyEvents, event)
}

func githubBodyOtherRepository(event string, body map[string]any) string {
	var others []string
	switch event {
	case "sub_issues":
		others = []string{nestedString(body, "sub_issue_repo", "full_name"), nestedString(body, "parent_issue_repo", "full_name")}
	case "issues":
		others = []string{nestedString(body, "changes", "new_repository", "full_name")}
	}
	own := nestedString(body, "repository", "full_name")
	for _, other := range others {
		if other != "" && !strings.EqualFold(other, own) {
			return "the body holds an object of another repository"
		}
	}
	return ""
}

// GithubBodyMarker is item, an envelope of input's delivery that carries GitHub's body, as the
// marker of a body the hub cannot take whole or of one that holds another repository's object
// (githubBodyOtherRepository): its body left out, and in its place
// github_body_omitted naming why (reason), the body's size in bytes (bodyBytes), the delivery, its
// repository as the subject reads it, and the delivery's object (githubBodyObject). Its topic, key,
// summary and capped payload stay item's, so a reader of the payload reads the marker as it read
// the envelope, and a reader of the body reads the named object from GitHub once.
func GithubBodyMarker(item Envelope, input GithubEnvelopeInput, bodyBytes int, reason string) Envelope {
	owner, repo := githubRepo(input.Body)
	marker := githubBodyObject(input.Event, input.Body)
	marker.BodyOmitted = reason
	marker.BodyBytes = int64(bodyBytes)
	marker.Event = input.Event
	marker.Action = stringValue(input.Body["action"])
	marker.Delivery = input.Delivery
	marker.Repository = owner + "/" + repo
	item.GithubEvent = input.Event
	item.GithubBody = ""
	item.GithubBodyOmitted = &marker
	return item
}

const githubZeroSHA = "0000000000000000000000000000000000000000"

func githubBodyObject(event string, body map[string]any) EnvelopeGithubBodyOmitted {
	switch event {
	case "pull_request":
		return EnvelopeGithubBodyOmitted{ObjectID: nestedNumberString(body, "pull_request", "id"), Number: githubNumber(event, body), HeadSha: nestedString(body, "pull_request", "head", "sha")}
	case "pull_request_review":
		return EnvelopeGithubBodyOmitted{ObjectID: nestedNumberString(body, "review", "id"), Number: githubNumber(event, body), HeadSha: nestedString(body, "review", "commit_id")}
	case "pull_request_review_comment":
		return EnvelopeGithubBodyOmitted{ObjectID: nestedNumberString(body, "comment", "id"), Number: githubNumber(event, body), HeadSha: nestedString(body, "comment", "commit_id")}
	case "issue_comment":
		return EnvelopeGithubBodyOmitted{ObjectID: nestedNumberString(body, "comment", "id"), Number: githubNumber(event, body)}
	case "issues":
		return EnvelopeGithubBodyOmitted{ObjectID: nestedNumberString(body, "issue", "id"), Number: githubNumber(event, body)}
	case "sub_issues":
		return EnvelopeGithubBodyOmitted{ObjectID: nestedNumberString(body, "sub_issue", "id"), Number: githubNumber(event, body)}
	case "push":
		after := stringValue(body["after"])
		if after == githubZeroSHA {
			after = ""
		}
		return EnvelopeGithubBodyOmitted{
			ObjectName:  stringValue(body["ref"]),
			HeadSha:     after,
			Before:      stringValue(body["before"]),
			Pusher:      nestedString(body, "pusher", "name"),
			Sender:      nestedString(body, "sender", "login"),
			HeadSubject: truncateWithEllipsis(FirstNonEmptyLine(nestedString(body, "head_commit", "message")), maxEnvelopeTextRunes),
		}
	case "merge_group":
		return EnvelopeGithubBodyOmitted{ObjectName: nestedString(body, "merge_group", "head_ref"), HeadSha: nestedString(body, "merge_group", "head_sha")}
	case "repository_ruleset":
		return EnvelopeGithubBodyOmitted{ObjectID: nestedNumberString(body, "repository_ruleset", "id")}
	}
	if IsGitHubAuthorityKind(event) {
		for _, object := range []string{"repository", "installation", "sender"} {
			if id := nestedNumberString(body, object, "id"); id != "" {
				return EnvelopeGithubBodyOmitted{ObjectID: id}
			}
		}
	}
	return EnvelopeGithubBodyOmitted{}
}
