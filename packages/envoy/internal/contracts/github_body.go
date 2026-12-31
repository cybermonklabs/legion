package contracts

import (
	"strconv"
	"strings"
)

const GithubBodyHeadroom = 8 << 10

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
	case "repository_ruleset":
		return EnvelopeGithubBodyOmitted{ObjectID: nestedNumberString(body, "repository_ruleset", "id")}
	case "issues":
		return EnvelopeGithubBodyOmitted{ObjectID: nestedNumberString(body, "issue", "id"), Number: githubNumber(event, body)}
	case "issue_comment", "pull_request_review_comment":
		return EnvelopeGithubBodyOmitted{ObjectID: nestedNumberString(body, "comment", "id"), Number: githubNumber(event, body)}
	case "sub_issues":
		side := GithubSubIssueSide(body)
		return EnvelopeGithubBodyOmitted{ObjectID: nestedNumberString(body, side, "id"), Number: githubNumber(event, body)}
	}
	return EnvelopeGithubBodyOmitted{}
}

// GithubSubIssueSide is the issue of a sub_issues delivery that is its repository's: "sub_issue"
// where its action is parent_issue_added or parent_issue_removed, which GitHub sends to the
// sub-issue's repository, else "parent_issue". The delivery's subject names that issue's number, and
// its body (githubbody.Project) and marker carry that issue alone: the other can be another
// repository's. Every reader of the delivery picks the issue by this, from the body as the listener
// decodes it (encoding/json into a map), by the exact key "action".
func GithubSubIssueSide(body map[string]any) string {
	if strings.HasPrefix(stringValue(body["action"]), "parent_issue_") {
		return "sub_issue"
	}
	return "parent_issue"
}

// githubMarkerNamesItem reports whether the github_body_omitted marker of a delivery names the
// object its reader reads from GitHub in place of the body. Of an issue, comment or sub-issue
// delivery that takes a number of 1 or more that fits 64 bits, and for a comment an id of the same
// kind: ctx-memory fails its read of the repository's lane on a marker without them
// (src/source/github/bus/changes.rs:105, 145-147, 257-262), while an envelope with neither a body
// nor a marker has it read the repository from GitHub, as it does on main. Every other kind's
// marker stays as it is.
func githubMarkerNamesItem(event string, body map[string]any) bool {
	positive := func(text string) bool {
		n, err := strconv.ParseUint(text, 10, 64)
		return err == nil && n > 0
	}
	marker := githubBodyObject(event, body)
	switch event {
	case "issue_comment", "pull_request_review_comment":
		return positive(marker.Number) && positive(marker.ObjectID)
	case "issues", "sub_issues":
		return positive(marker.Number)
	}
	return true
}
