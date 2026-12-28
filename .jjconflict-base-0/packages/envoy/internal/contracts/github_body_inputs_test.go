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
	want := `{"version":1,"keys":["ACME-7","ACME-8","ACME-9","ACME-10"],` +
		`"cites":["https://github.com/example-org/other/issues/12","https://github.com/example-org/example-repo/issues/45"],` +
		`"trailers":["Dispatch: ACME-9\r","  dispatch: ACME-10 ACME-7"]}`
	if got := payload["body_inputs"]; got != want {
		t.Errorf("body_inputs = %s, want %s", got, want)
	}

	if got, ok := pullRequestPayload(t, "Dispatch: ACME-9", nil)["body_inputs"]; ok {
		t.Errorf("a whole body carries body_inputs %s, want none: the body is its own inputs", got)
	}

	if got := pullRequestPayload(t, prose+prose, nil)["body_inputs"]; got != `{"version":1,"keys":[],"cites":[],"trailers":[]}` {
		t.Errorf("a cut body that names nothing carries body_inputs %q, want version 1 and the three empty lists", got)
	}
}

// TestACutPullRequestBodyCarriesInputsUpToTheCapOfABody: the inputs of a cut body ride under the
// cap the envelope gives a body (maxEnvelopeBodyRunes), not the one it gives a short field: 400
// keys, about 4,800 characters of inputs, ride; 5,000 keys, about 65,000, do not, and the
// envelope says only that the body was cut.
func TestACutPullRequestBodyCarriesInputsUpToTheCapOfABody(t *testing.T) {
	t.Parallel()
	keys := func(n int) string {
		var text strings.Builder
		text.WriteString(strings.Repeat("界", maxEnvelopeTextRunes))
		for k := range n {
			fmt.Fprintf(&text, " ACME-%d", 10000+k)
		}
		return text.String()
	}
	crowded := pullRequestPayload(t, keys(400), nil)
	if got := crowded["body_inputs"]; !strings.Contains(got, `"ACME-10399"`) || len([]rune(got)) <= maxEnvelopeTextRunes {
		t.Errorf("a cut body naming 400 keys carries body_inputs of %d runes ending %q, want all 400 keys, past the short-field cap of %d runes",
			len([]rune(got)), got[max(0, len(got)-40):], maxEnvelopeTextRunes)
	}
	over := pullRequestPayload(t, keys(5000), nil)
	if got, ok := over["body_inputs"]; ok {
		t.Errorf("a cut body whose inputs pass the body cap of %d runes carries body_inputs of %d runes, want none", maxEnvelopeBodyRunes, len([]rune(got)))
	}
	if over["body_truncated"] != "true" {
		t.Errorf("body_truncated = %q, want true", over["body_truncated"])
	}
}

// TestAPullRequestOfADeletedForkMarksItsHeadRepositoryDeleted: GitHub names a deleted fork's head
// repository as null. The listener says so (head_repo_deleted), since an empty field and an absent
// one read alike once the envelope drops empty members; a named repository, and a head GitHub sent
// without a repository member, carry no mark.
func TestAPullRequestOfADeletedForkMarksItsHeadRepositoryDeleted(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		head     map[string]any
		headRepo string
		deleted  bool
	}{
		{"a head repository GitHub names as null", map[string]any{"sha": "head-sha", "ref": "topic", "repo": nil}, "", true},
		{"a named head repository", map[string]any{"sha": "head-sha", "ref": "topic", "repo": map[string]any{"full_name": "example-org/example-repo"}}, "example-org/example-repo", false},
		{"a head with no repository member", map[string]any{"sha": "head-sha", "ref": "topic"}, "", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			payload := pullRequestPayload(t, "The body.", func(fixture map[string]any) {
				fixture["pull_request"].(map[string]any)["head"] = row.head
			})
			if got := payload["head_repo"]; got != row.headRepo {
				t.Errorf("head_repo = %q, want %q", got, row.headRepo)
			}
			if got, want := payload["head_repo_deleted"] == "true", row.deleted; got != want {
				t.Errorf("head_repo_deleted = %q, want marked %v", payload["head_repo_deleted"], want)
			}
		})
	}
}
