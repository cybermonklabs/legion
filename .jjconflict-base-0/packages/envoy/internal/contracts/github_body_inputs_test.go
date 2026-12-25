package contracts

import (
	"fmt"
	"strings"
	"testing"
)

func pullRequestPayload(t *testing.T, body string, change func(map[string]any)) map[string]string {
	t.Helper()
	fixture := githubBodyFixture("pull_request", body)
	if change != nil {
		change(fixture)
	}
	return decodePayload(t, GithubEnvelope(GithubEnvelopeInput{
		Event: "pull_request", Delivery: "d1", EventID: "e1", TraceID: "t1", Body: fixture,
	}).Payload)
}

func TestACutPullRequestBodyCarriesTheAttributionInputsOfTheWholeBody(t *testing.T) {
	t.Parallel()
	prose := strings.Repeat("界", maxEnvelopeTextRunes)
	body := "Fixes ACME-7 and https://github.com/example-org/other/issues/12.\n" + prose +
		"\nSee #45 and ACME-8.\n\nDispatch: ACME-9\r\n  dispatch: ACME-10 ACME-7\n"
	payload := pullRequestPayload(t, body, nil)
	if payload["body_truncated"] != "true" {
		t.Fatalf("body_truncated = %q, want true: the body is past the cap", payload["body_truncated"])
	}
	want := `{"keys":["ACME-7","ACME-8","ACME-9","ACME-10"],` +
		`"cites":["https://github.com/example-org/other/issues/12","https://github.com/example-org/example-repo/issues/45"],` +
		`"trailers":["Dispatch: ACME-9\r","  dispatch: ACME-10 ACME-7"]}`
	if got := payload["body_inputs"]; got != want {
		t.Errorf("body_inputs = %s, want %s", got, want)
	}

	if got, ok := pullRequestPayload(t, "Dispatch: ACME-9", nil)["body_inputs"]; ok {
		t.Errorf("a whole body carries body_inputs %s, want none: the body is its own inputs", got)
	}

	if got := pullRequestPayload(t, prose+prose, nil)["body_inputs"]; got != `{"keys":[],"cites":[],"trailers":[]}` {
		t.Errorf("a cut body that names nothing carries body_inputs %q, want the three empty lists", got)
	}

	var many strings.Builder
	many.WriteString(prose)
	for n := range 400 {
		fmt.Fprintf(&many, " ACME-%d", 1000+n)
	}
	crowded := pullRequestPayload(t, many.String(), nil)
	if got, ok := crowded["body_inputs"]; ok {
		t.Errorf("a cut body whose inputs pass the field cap carries body_inputs of %d bytes, want none", len(got))
	}
	if crowded["body_truncated"] != "true" {
		t.Errorf("body_truncated = %q, want true", crowded["body_truncated"])
	}
}

func TestAnEditedPullRequestCarriesTheKeysOfGitHubsChanges(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		action  string
		changes any
		want    string
	}{
		{"an edit of the body and the title", "edited",
			map[string]any{"title": map[string]any{"from": "A change"}, "body": map[string]any{"from": "the old body"}}, "body,title"},
		{"an edit of the base", "edited", map[string]any{"base": map[string]any{"ref": map[string]any{"from": "main"}}}, "base"},
		{"an edit that changes nothing", "edited", map[string]any{}, ""},
		{"an edit that names no changes", "edited", nil, ""},
		{"a push", "synchronize", map[string]any{"body": map[string]any{"from": "the old body"}}, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			payload := pullRequestPayload(t, "The body.", func(fixture map[string]any) {
				fixture["action"] = row.action
				if row.changes != nil {
					fixture["changes"] = row.changes
				}
			})
			got, ok := payload["changes"]
			if row.want == "" {
				if ok {
					t.Errorf("changes = %q, want none", got)
				}
				return
			}
			if got != row.want {
				t.Errorf("changes = %q, want %q", got, row.want)
			}
		})
	}
}
