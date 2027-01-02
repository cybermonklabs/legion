package contracts

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"unicode/utf8"
)

const relayKeyMarker = "\n\n<!-- legion-key: 0123456789abcdef -->"

const relayKeyMaxPayloadBytes = 12

const relayKeyMaxStoredBytes = 16

var relayKeyComments = []struct{ event, fixture, topic string }{
	{event: "issue_comment", fixture: "issue-comment-created", topic: "notifications.github.example-org.example-repo.issue.7.comment"},
	{event: "issue_comment", fixture: "issue-comment-pr-created", topic: "notifications.github.example-org.example-repo.pr.42.comment"},
	{event: "pull_request_review_comment", fixture: "pull-request-review-comment-created", topic: "notifications.github.example-org.example-repo.pr.42.comment"},
}

func relayKeyCommentEnvelopes(t *testing.T, event, fixture, action, body string) []Envelope {
	t.Helper()
	payload := githubFixture(t, fixture)
	payload["action"] = action
	mapValue(payload["comment"])["body"] = body
	return GithubEnvelopes(GithubEnvelopeInput{Event: event, Delivery: "d-comment", EventID: "e-comment", TraceID: "t-comment", Body: payload}, "@legion")
}

func relayKeyCommentEnvelope(t *testing.T, event, fixture, topic, body string) map[string]string {
	t.Helper()
	items := relayKeyCommentEnvelopes(t, event, fixture, "created", body)
	for _, item := range items {
		if item.Topic == topic {
			return decodePayload(t, item.Payload)
		}
	}
	t.Fatalf("published on %q, want an envelope on %s", envelopeTopics(items), topic)
	return nil
}

func relayWaitCarries(payload map[string]string, marker string) bool {
	return payload["kind"] == "comment" && payload["action"] == "created" &&
		strings.Contains(payload["body"], strings.TrimSpace(marker)) && strings.HasSuffix(payload["body"], marker)
}

func TestACutCommentBodyEndsWithItsRelayKeyMarker(t *testing.T) {
	t.Parallel()
	longKey := "\n\n<!-- legion-key: " + strings.Repeat("aZ0_-", 12) + "abcd -->"
	for _, tc := range []struct {
		name, marker, text string
		runes              int
	}{
		{name: "one rune past the cap", marker: relayKeyMarker, text: "a", runes: maxEnvelopeBodyRunes + 1},
		{name: "GitHub's longest comment", marker: relayKeyMarker, text: "a", runes: 65536},
		{name: "runes of four bytes across the cut", marker: relayKeyMarker, text: "😀", runes: maxEnvelopeBodyRunes + 5},
		{name: "runes of three bytes", marker: relayKeyMarker, text: "界", runes: maxEnvelopeBodyRunes + 40},
		{name: "a key of 64 runes", marker: longKey, text: "a", runes: maxEnvelopeBodyRunes + 1},
		{name: "a comment that mentions the trigger", marker: relayKeyMarker, text: "@legion ", runes: maxEnvelopeBodyRunes + 100},
	} {
		for _, comment := range relayKeyComments {
			t.Run(tc.name+", "+comment.fixture, func(t *testing.T) {
				t.Parallel()
				markerRunes := utf8.RuneCountInString(tc.marker)
				prefix := []rune(strings.Repeat(tc.text, tc.runes))[:tc.runes-markerRunes]
				whole := string(prefix) + tc.marker
				items := relayKeyCommentEnvelopes(t, comment.event, comment.fixture, "created", whole)
				if len(items) == 0 {
					t.Fatal("published no envelope")
				}
				for _, item := range items {
					payload := decodePayload(t, item.Payload)
					body := payload["body"]
					if !relayWaitCarries(payload, tc.marker) {
						t.Errorf("the envelope on %s ends its body with %q, want the relay key marker %q", item.Topic, body[max(0, len(body)-len(tc.marker)):], tc.marker)
					}
					if got := utf8.RuneCountInString(body); got != maxEnvelopeBodyRunes {
						t.Errorf("the envelope on %s holds %d runes of body, want %d", item.Topic, got, maxEnvelopeBodyRunes)
					}
					if kept := string(prefix[:maxEnvelopeBodyRunes-markerRunes]); !strings.HasPrefix(body, kept) {
						t.Errorf("the envelope on %s does not start its body with the comment's first %d runes", item.Topic, maxEnvelopeBodyRunes-markerRunes)
					}
					if payload["body_truncated"] != "true" {
						t.Errorf("the envelope on %s has body_truncated %q, want true", item.Topic, payload["body_truncated"])
					}
				}
				relayKeyCommentEnvelope(t, comment.event, comment.fixture, comment.topic, whole)
			})
		}
	}
}

func TestACommentBodyWithoutAnEndingRelayKeyMarkerIsCutAsBefore(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("a", maxEnvelopeBodyRunes)
	for _, tc := range []struct {
		name, body string
	}{
		{name: "a comment at the cap that ends with the marker", body: long[len(relayKeyMarker):] + relayKeyMarker},
		{name: "a short comment that ends with the marker", body: "done" + relayKeyMarker},
		{name: "a long comment without the marker", body: long + "tail"},
		{name: "a long comment with the marker before its end", body: long[:100] + relayKeyMarker + long},
		{name: "a long comment whose marker a newline follows", body: long + relayKeyMarker + "\n"},
		{name: "a long comment whose marker has one newline before it", body: long + relayKeyMarker[1:]},
		{name: "a long comment whose key is empty", body: long + "\n\n<!-- legion-key:  -->"},
		{name: "a long comment whose key is 65 runes", body: long + "\n\n<!-- legion-key: " + strings.Repeat("a", 65) + " -->"},
		{name: "a long comment whose key holds a space", body: long + "\n\n<!-- legion-key: 0123 4567 -->"},
		{name: "a long comment whose key holds a dot", body: long + "\n\n<!-- legion-key: 0123.4567 -->"},
	} {
		for _, comment := range relayKeyComments {
			t.Run(tc.name+", "+comment.fixture, func(t *testing.T) {
				t.Parallel()
				want, cut := capBody(tc.body, maxEnvelopeBodyRunes)
				payload := relayKeyCommentEnvelope(t, comment.event, comment.fixture, comment.topic, tc.body)
				if payload["body"] != want {
					t.Errorf("body has %d runes ending %q, want the comment's first %d runes ending %q",
						utf8.RuneCountInString(payload["body"]), payload["body"][max(0, len(payload["body"])-40):], utf8.RuneCountInString(want), want[max(0, len(want)-40):])
				}
				if got := payload["body_truncated"] == "true"; got != cut {
					t.Errorf("body_truncated is %q, want it set: %t", payload["body_truncated"], cut)
				}
			})
		}
	}
}

func TestAnEditedCommentCarriesNoBodyWhateverItsMarker(t *testing.T) {
	t.Parallel()
	whole := strings.Repeat("a", maxEnvelopeBodyRunes) + relayKeyMarker
	for _, comment := range relayKeyComments {
		t.Run(comment.fixture, func(t *testing.T) {
			t.Parallel()
			items := relayKeyCommentEnvelopes(t, comment.event, comment.fixture, "edited", whole)
			if len(items) != 1 || items[0].Topic != comment.topic {
				t.Fatalf("published on %q, want one envelope on %s", envelopeTopics(items), comment.topic)
			}
			payload := decodePayload(t, items[0].Payload)
			if body, present := payload["body"]; present || payload["body_changed"] != "true" {
				t.Fatalf("the edited comment's envelope has body of %d bytes (present %t) and body_changed %q, want no body and body_changed true",
					len(body), present, payload["body_changed"])
			}
		})
	}
}

func TestARelayKeyMarkerAddsAtMostItsBoundToACutCommentEnvelope(t *testing.T) {
	t.Parallel()
	sizes := func(t *testing.T, body string) (int, int) {
		t.Helper()
		items := relayKeyCommentEnvelopes(t, "issue_comment", "issue-comment-created", "created", body)
		if len(items) != 1 {
			t.Fatalf("published %d envelopes, want 1", len(items))
		}
		stored, err := json.Marshal(items[0])
		if err != nil {
			t.Fatal(err)
		}
		return len(items[0].Payload), len(stored)
	}
	longKey := "\n\n<!-- legion-key: " + strings.Repeat("k", 64) + " -->"
	for _, tc := range []struct {
		name, text, marker string
		exact              bool
	}{
		{name: "a comment of runes JSON writes in one byte each reaches the bound", text: "a", marker: relayKeyMarker, exact: true},
		{name: "a key of 64 runes reaches the same bound", text: "a", marker: longKey, exact: true},
		{name: "runes JSON writes in six bytes each", text: "<", marker: relayKeyMarker},
		{name: "control characters", text: "\x01", marker: relayKeyMarker},
		{name: "line separators", text: "\u2028", marker: relayKeyMarker},
		{name: "four-byte runes", text: "😀", marker: relayKeyMarker},
		{name: "quotes", text: `"`, marker: relayKeyMarker},
		{name: "backslashes", text: `\`, marker: relayKeyMarker},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			prefix := strings.Repeat(tc.text, maxEnvelopeBodyRunes+10)
			payloadBefore, storedBefore := sizes(t, prefix)
			payload, stored := sizes(t, prefix+tc.marker)
			for _, part := range []struct {
				what         string
				added, bound int
			}{
				{what: "payload", added: payload - payloadBefore, bound: relayKeyMaxPayloadBytes},
				{what: "envelope as the bus stores it", added: stored - storedBefore, bound: relayKeyMaxStoredBytes},
			} {
				if part.added > part.bound || tc.exact && part.added != part.bound {
					t.Errorf("the marker adds %d bytes to the %s, want at most %d (exactly, for this comment: %t)", part.added, part.what, part.bound, tc.exact)
				}
			}
		})
	}
}

func TestTheEnvelopeContractTableNamesTheCommentRelayKey(t *testing.T) {
	t.Parallel()
	table, err := os.ReadFile("envelope-contracts.md")
	if err != nil {
		t.Fatal(err)
	}
	row := fmt.Sprintf("| `body` | `comment.body` | %d runes, ending with the body's relay key marker when the body ends with one | %d | %d |",
		maxEnvelopeBodyRunes, relayKeyMaxPayloadBytes, relayKeyMaxStoredBytes)
	if !strings.Contains(string(table), row) {
		t.Fatalf("envelope-contracts.md holds no row starting %q", row)
	}
}
