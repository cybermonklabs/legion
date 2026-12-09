package contracts

import "encoding/json"

// Tests construct malformed optional fields explicitly, then take the same bytes-to-typed-event
// decode as the HTTP receiver. Production code has no map-to-event adapter.
func testJSON(value any) []byte {
	raw, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return raw
}
func testGithubEvent(event string, body any) GithubEvent {
	parsed, err := DecodeGithubEvent(event, testJSON(body))
	if err != nil {
		panic(err)
	}
	return parsed
}

type githubTestInput struct {
	Event, Delivery, EventID, TraceID string
	Body                              any
}

func (i githubTestInput) typed() GithubEnvelopeInput {
	return GithubEnvelopeInput{Event: i.Event, Delivery: i.Delivery, EventID: i.EventID, TraceID: i.TraceID, Body: testGithubEvent(i.Event, i.Body)}
}
func githubTestEnvelope(i githubTestInput) Envelope { return GithubEnvelope(i.typed()) }
func githubTestEnvelopes(i githubTestInput, trigger string) []Envelope {
	return GithubEnvelopes(i.typed(), trigger)
}
func githubTestObservations(event string, body any, verdict string) []CIObservation {
	return GithubCIObservations(event, testGithubEvent(event, body), verdict)
}
func githubTestObservation(event string, object any, owner, repo, number string) (CIObservation, bool) {
	if event == "check_run" {
		var run GithubCheckRun
		if err := decodeBody(testJSON(object), &run); err != nil {
			panic(err)
		}
		return GithubCIObservation(run, owner, repo, number)
	}
	var suite GithubCheckSuite
	if err := decodeBody(testJSON(object), &suite); err != nil {
		panic(err)
	}
	return GithubSuiteObservation(suite, owner, repo, number)
}
func testStatus(value any) GithubCommitStatus {
	var status GithubCommitStatus
	if err := decodeBody(testJSON(value), &status); err != nil {
		panic(err)
	}
	return status
}
func githubTestStatus(value any, owner, repo, number, sha string) (StatusObservation, bool) {
	return GithubStatusObservation(testStatus(value), owner, repo, number, sha)
}

type slackTestInput struct {
	Body             any
	EventID, TraceID string
}

func (i slackTestInput) typed() SlackEnvelopeInput {
	body, err := DecodeSlackBody(testJSON(i.Body))
	if err != nil {
		panic(err)
	}
	return SlackEnvelopeInput{Body: body, EventID: i.EventID, TraceID: i.TraceID}
}
func slackTestEnvelope(i slackTestInput) Envelope    { return SlackEnvelope(i.typed()) }
func slackTestEnvelopes(i slackTestInput) []Envelope { return SlackEnvelopes(i.typed()) }
func githubSummary(event string, body any) string {
	return githubTestEnvelope(githubTestInput{Event: event, Body: body}).PayloadSummary
}
func githubPayload(event string, body any) string {
	return githubTestEnvelope(githubTestInput{Event: event, Body: body}).Payload
}
func nested(body map[string]any, keys ...string) any {
	var value any = body
	for _, key := range keys {
		object, _ := value.(map[string]any)
		value = object[key]
	}
	return value
}
func nestedString(body map[string]any, keys ...string) string {
	return stringValue(nested(body, keys...))
}
func stringValue(value any) string      { text, _ := value.(string); return text }
func mapValue(value any) map[string]any { object, _ := value.(map[string]any); return object }
func sliceValue(value any) []any        { items, _ := value.([]any); return items }
func boolValue(value any) bool          { flag, _ := value.(bool); return flag }
