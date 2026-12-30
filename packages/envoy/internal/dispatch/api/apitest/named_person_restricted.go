//go:build testhooks

package apitest

import (
	"encoding/json"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

const (
	NamedPersonProject       = "NAMED"
	NamedPersonAuthor        = "alice.harper@example.com"
	NamedPersonSilent        = "nolan.pierce@example.com"
	NamedPersonUnlisted      = "fiona.bennett@example.com"
	NamedPersonInvited       = "grace.morgan@example.com"
	NamedPersonUnknown       = "oliver.wright@example.com"
	NamedPersonOwnerListed   = "listed-control@example.com"
	NamedPersonOwnerUnlisted = "unlisted-control@example.com"
)

func NamedPersonStatus(t *testing.T, what string, response *httptest.ResponseRecorder, want int) {
	t.Helper()
	if response.Code != want {
		t.Fatalf("%s: status %d, want %d; body = %s", what, response.Code, want, response.Body.String())
	}
}

var generatedMentionValue = regexp.MustCompile(`(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(?:\.[0-9]+)?(?:Z|[+-][0-9]{2}:[0-9]{2})`)

func NormalizedMentionResponse(t *testing.T, response *httptest.ResponseRecorder, project, login string) string {
	t.Helper()
	body := DecodeBody[map[string]any](t, response)
	if _, ok := body["opened_event_id"]; ok {
		body["opened_event_id"] = "<event id>"
	}
	if recipients, ok := body["write_recipients"].(map[string]any); ok {
		if ids, ok := recipients["event_ids"].([]any); ok {
			for i := range ids {
				ids[i] = "<event id>"
			}
		}
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("normalize successful mention response: %v", err)
	}
	normalized := strings.NewReplacer(project, "<test project>", "dispatch://person/"+login, "dispatch://person/<submitted email>").Replace(string(encoded))
	return generatedMentionValue.ReplaceAllString(normalized, "<generated value>")
}

type NamedPersonRefusedTarget struct {
	Name, Id, Code string
	Status         int
	BeforeName     bool
}

type NamedPersonRoute struct {
	Name, Method, Path, Id string
	Input                  func(string) map[string]any
	Ok                     int
	Refused                []NamedPersonRefusedTarget
	MentionEvent           string
	ExplicitMention        bool
}

func (r NamedPersonRoute) MarkdownMention() bool {
	return r.MentionEvent != "" && !r.ExplicitMention
}

type NamedPersonTargets struct {
	Issue, Document, LinkedDocument, ClosedIssue, ClosedAsk, AnsweredAsk string
}

func NamedPersonError(t *testing.T, named string, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if response.Code != status || GateRefusalOf(response).Code != code {
		t.Errorf("naming %s: status %d, want %d %s; body = %s", named, response.Code, status, code, response.Body.String())
	}
}
