package contracts

// GithubBodyHeadroom is what the listener leaves free under the hub's max payload on an envelope
// that carries a GitHub body projection. The session relay adds headers to the stored message,
// so the listener uses GithubBodyMarker if the envelope is too close to the limit.
const GithubBodyHeadroom = 8 << 10

// GithubBodyMarker replaces the projection with github_body_omitted when the envelope does not
// fit. The marker gives the reason, the size of the original webhook body (bodyBytes), and the
// delivery and its object. It does not change the topic, key, summary or capped payload.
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

// githubZeroSHA is the commit GitHub names as a push's after where the push deleted its ref.
const githubZeroSHA = "0000000000000000000000000000000000000000"

// githubBodyObject identifies a pull request, a review, or a push in an omission marker.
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
	}
	return EnvelopeGithubBodyOmitted{}
}
