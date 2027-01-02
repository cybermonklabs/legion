package contracts

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestIsLegionDaemonSession(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		id   string
		want bool
	}{
		{"legion-daemon:LEG", true},
		{"legion-daemon:A2", true},
		{"pod/abc", false},
		{"s-7f3a", false},
		{"legion-daemon:", false},
		{"legion-daemon:leg", false},
		{"legion-daemon:LEG/other", false},
		{"not-legion-daemon:LEG", false},
	} {
		if got := IsLegionDaemonSession(tc.id); got != tc.want {
			t.Errorf("IsLegionDaemonSession(%q) = %t, want %t", tc.id, got, tc.want)
		}
	}
}

func decodePayload(t *testing.T, raw string) map[string]string {
	t.Helper()
	var summary map[string]string
	if err := json.Unmarshal([]byte(raw), &summary); err != nil {
		t.Fatalf("invalid summary JSON: %v", err)
	}
	return summary
}

func TestGithubEnvelope(t *testing.T) {
	t.Parallel()
	item := GithubEnvelope(GithubEnvelopeInput{
		Event:    "pull_request",
		Delivery: "d1",
		EventID:  "e1",
		TraceID:  "t1",
		Body: map[string]any{
			"action": "opened",
			"repository": map[string]any{
				"full_name": "sjawhar/envoy",
				"name":      "envoy",
				"owner": map[string]any{
					"login": "sjawhar",
				},
			},
			"pull_request": map[string]any{
				"number":   7,
				"title":    "hello",
				"body":     "PR description",
				"html_url": "https://github.com/sjawhar/envoy/pull/7",
				"user":     map[string]any{"login": "sjawhar"},
			},
		},
	})
	if item.Topic != "notifications.github.sjawhar.envoy.pr.7" {
		t.Fatalf("unexpected topic: %s", item.Topic)
	}
	if item.DedupeKey != "github.d1" {
		t.Fatalf("unexpected dedupe key: %s", item.DedupeKey)
	}
	if err := item.Validate(); err != nil {
		t.Fatalf("expected valid envelope: %v", err)
	}
}

func TestSlackEnvelope(t *testing.T) {
	t.Parallel()
	item := SlackEnvelope(SlackEnvelopeInput{
		EventID: "e1",
		TraceID: "t1",
		Body: map[string]any{
			"team_id":  "T01234567",
			"event_id": "Ev123",
			"event": map[string]any{
				"type":    "app_mention",
				"user":    "U01234567",
				"channel": "C01234567",
				"text":    "hello envoy",
			},
		},
	})
	if item.Topic != "notifications.slack.T01234567.C01234567.mention" {
		t.Fatalf("unexpected topic: %s", item.Topic)
	}
	if item.DedupeKey != "slack.Ev123" {
		t.Fatalf("unexpected dedupe key: %s", item.DedupeKey)
	}
	if err := item.Validate(); err != nil {
		t.Fatalf("expected valid envelope: %v", err)
	}
}

func TestContainsMention(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		body    string
		trigger string
		want    bool
	}{
		{name: "matches mention at start", body: "@legion please help", trigger: "@legion", want: true},
		{name: "matches mention in middle", body: "hello @legion", trigger: "@legion", want: true},
		{name: "matches mention wrapped in punctuation", body: "(@legion)", trigger: "@legion", want: true},
		{name: "matches case-insensitively", body: "@LEGION", trigger: "@legion", want: true},
		{name: "finds a later valid mention after an invalid suffix match", body: "@legionnaire then @legion", trigger: "@legion", want: true},
		{name: "finds a later valid mention after email-like text", body: "user@legion.dev then ping @legion", trigger: "@legion", want: true},
		{name: "rejects suffix word", body: "@legionnaire", trigger: "@legion", want: false},
		{name: "rejects email", body: "user@legion.dev", trigger: "@legion", want: false},
		{name: "rejects dotted suffix", body: "@legion.dev", trigger: "@legion", want: false},
		{name: "rejects empty body", body: "", trigger: "@legion", want: false},
		{name: "rejects empty trigger", body: "@legion please help", trigger: "", want: false},
	}
	for _, item := range tests {
		t.Run(item.name, func(t *testing.T) {
			if got := ContainsMention(item.body, item.trigger); got != item.want {
				t.Fatalf("ContainsMention(%q, %q) = %v, want %v", item.body, item.trigger, got, item.want)
			}
		})
	}
}

func TestGithubEnvelopesNoMention(t *testing.T) {
	t.Parallel()
	items := GithubEnvelopes(GithubEnvelopeInput{
		Event:    "issue_comment",
		Delivery: "d1",
		EventID:  "e1",
		TraceID:  "t1",
		Body: map[string]any{
			"action": "created",
			"repository": map[string]any{
				"full_name": "sjawhar/envoy",
				"name":      "envoy",
				"owner": map[string]any{
					"login": "sjawhar",
				},
			},
			"comment": map[string]any{
				"body":     "hello there",
				"html_url": "https://github.com/sjawhar/envoy/issues/1#issuecomment-1",
				"user":     map[string]any{"login": "commenter"},
			},
		},
	}, "@legion")
	if len(items) != 1 {
		t.Fatalf("expected 1 envelope, got %d", len(items))
	}
	if items[0].Topic != "notifications.github.sjawhar.envoy.comment" {
		t.Fatalf("unexpected topic: %s", items[0].Topic)
	}
}

func TestGithubEnvelopesWithMention(t *testing.T) {
	t.Parallel()
	items := GithubEnvelopes(GithubEnvelopeInput{
		Event:    "issue_comment",
		Delivery: "d1",
		EventID:  "e1",
		TraceID:  "t1",
		Body: map[string]any{
			"action": "created",
			"repository": map[string]any{
				"full_name": "sjawhar/envoy",
				"name":      "envoy",
				"owner": map[string]any{
					"login": "sjawhar",
				},
			},
			"comment": map[string]any{
				"body":     "@legion please help",
				"html_url": "https://github.com/sjawhar/envoy/issues/1#issuecomment-2",
				"user":     map[string]any{"login": "requester"},
			},
		},
	}, "@legion")
	if len(items) != 2 {
		t.Fatalf("expected 2 envelopes, got %d", len(items))
	}
	if items[0].Topic != "notifications.github.sjawhar.envoy.mention" {
		t.Fatalf("unexpected mention topic: %s", items[0].Topic)
	}
	if items[1].Topic != "notifications.github.sjawhar.envoy.comment" {
		t.Fatalf("unexpected comment topic: %s", items[1].Topic)
	}
	if items[0].DedupeKey != items[1].DedupeKey {
		t.Fatalf("dedupe keys differ: mention=%s comment=%s", items[0].DedupeKey, items[1].DedupeKey)
	}
}

func TestGithubEnvelopesReview(t *testing.T) {
	t.Parallel()
	items := GithubEnvelopes(GithubEnvelopeInput{
		Event:    "pull_request_review",
		Delivery: "d1",
		EventID:  "e1",
		TraceID:  "t1",
		Body: map[string]any{
			"action": "submitted",
			"repository": map[string]any{
				"full_name": "sjawhar/envoy",
				"name":      "envoy",
				"owner": map[string]any{
					"login": "sjawhar",
				},
			},
			"review": map[string]any{
				"body":     "Can @legion take a look?",
				"html_url": "https://github.com/sjawhar/envoy/pull/1#pullrequestreview-1",
				"state":    "commented",
				"user":     map[string]any{"login": "reviewer"},
			},
		},
	}, "@legion")
	if len(items) != 2 {
		t.Fatalf("expected 2 envelopes, got %d", len(items))
	}
	if items[0].Topic != "notifications.github.sjawhar.envoy.mention" {
		t.Fatalf("unexpected mention topic: %s", items[0].Topic)
	}
}

func TestGithubEnvelopesEmptyReview(t *testing.T) {
	t.Parallel()
	items := GithubEnvelopes(GithubEnvelopeInput{
		Event:    "pull_request_review",
		Delivery: "d1",
		EventID:  "e1",
		TraceID:  "t1",
		Body: map[string]any{
			"action": "submitted",
			"repository": map[string]any{
				"full_name": "sjawhar/envoy",
				"name":      "envoy",
				"owner": map[string]any{
					"login": "sjawhar",
				},
			},
			"review": map[string]any{
				"body":     "",
				"html_url": "https://github.com/sjawhar/envoy/pull/1#pullrequestreview-2",
				"state":    "approved",
				"user":     map[string]any{"login": "approver"},
			},
		},
	}, "@legion")
	if len(items) != 1 {
		t.Fatalf("expected 1 envelope, got %d", len(items))
	}
}

func TestGithubEnvelopesIssueCommentEditedDoesNotCreateMentionEnvelope(t *testing.T) {
	t.Parallel()
	items := GithubEnvelopes(GithubEnvelopeInput{
		Event:    "issue_comment",
		Delivery: "d1",
		EventID:  "e1",
		TraceID:  "t1",
		Body: map[string]any{
			"action": "edited",
			"repository": map[string]any{
				"full_name": "sjawhar/envoy",
				"name":      "envoy",
				"owner": map[string]any{
					"login": "sjawhar",
				},
			},
			"issue": map[string]any{
				"number": 7,
				"title":  "Test issue",
			},
			"comment": map[string]any{
				"body":     "@legion please review",
				"html_url": "https://github.com/sjawhar/envoy/issues/7#issuecomment-5",
				"user":     map[string]any{"login": "editor"},
			},
		},
	}, "@legion")
	if len(items) != 1 {
		t.Fatalf("expected 1 envelope when action is edited, got %d", len(items))
	}
	if items[0].Topic != "notifications.github.sjawhar.envoy.issue.7.comment" {
		t.Fatalf("unexpected topic: %s", items[0].Topic)
	}
}

func TestGithubEnvelopesReviewRequiresSubmittedActionForMentionFanout(t *testing.T) {
	t.Parallel()
	items := GithubEnvelopes(GithubEnvelopeInput{
		Event:    "pull_request_review",
		Delivery: "d1",
		EventID:  "e1",
		TraceID:  "t1",
		Body: map[string]any{
			"action": "edited",
			"repository": map[string]any{
				"full_name": "sjawhar/envoy",
				"name":      "envoy",
				"owner": map[string]any{
					"login": "sjawhar",
				},
			},
			"pull_request": map[string]any{
				"number": 1,
				"title":  "hello",
			},
			"review": map[string]any{
				"body":     "@legion can you take a look?",
				"html_url": "https://github.com/sjawhar/envoy/pull/1#pullrequestreview-3",
				"state":    "commented",
				"user":     map[string]any{"login": "reviewer"},
			},
		},
	}, "@legion")
	if len(items) != 1 {
		t.Fatalf("expected 1 envelope when review action is not submitted, got %d", len(items))
	}
	if items[0].Topic != "notifications.github.sjawhar.envoy.pr.1.review" {
		t.Fatalf("unexpected topic: %s", items[0].Topic)
	}
}

func TestGithubIsBotSender(t *testing.T) {
	t.Parallel()
	if !GithubIsBotSender(map[string]any{"sender": map[string]any{"type": "Bot"}}) {
		t.Fatal("expected bot sender to be true")
	}
	if GithubIsBotSender(map[string]any{"sender": map[string]any{"type": "User"}}) {
		t.Fatal("expected user sender to be false")
	}
	if GithubIsBotSender(map[string]any{}) {
		t.Fatal("expected missing sender to be false")
	}
}

func TestASubIssuesDeliveryIsPublishedOnItsOwnRepositorysIssue(t *testing.T) {
	t.Parallel()
	repository := map[string]any{"name": "example-repo", "full_name": "example-org/example-repo", "owner": map[string]any{"login": "example-org"}}
	other := map[string]any{"name": "other-repo", "full_name": "example-org/other-repo", "owner": map[string]any{"login": "example-org"}}
	issues := map[string]any{"parent_issue": map[string]any{"number": float64(41)}, "sub_issue": map[string]any{"number": float64(7)}}
	body := func(fields map[string]any) map[string]any {
		out := map[string]any{"repository": repository}
		maps.Copy(out, issues)
		maps.Copy(out, fields)
		return out
	}
	for _, tc := range []struct {
		name                  string
		body                  map[string]any
		wantNumber            string
		wantParent, wantChild string
	}{
		{
			name:       "a sub-issue in another repository added to this repository's issue",
			body:       body(map[string]any{"action": "sub_issue_added", "sub_issue_repo": other}),
			wantNumber: "41", wantParent: "example-org/example-repo", wantChild: "example-org/other-repo",
		},
		{
			name:       "this repository's issue given a parent in another repository",
			body:       body(map[string]any{"action": "parent_issue_added", "parent_issue_repo": other}),
			wantNumber: "7", wantParent: "example-org/other-repo", wantChild: "example-org/example-repo",
		},
		{
			name:       "a sub-issue of this repository added to an issue of this repository",
			body:       body(map[string]any{"action": "sub_issue_added"}),
			wantNumber: "41", wantParent: "example-org/example-repo", wantChild: "example-org/example-repo",
		},
		{
			name:       "this repository's issue taken from its parent in this repository",
			body:       body(map[string]any{"action": "parent_issue_removed"}),
			wantNumber: "7", wantParent: "example-org/example-repo", wantChild: "example-org/example-repo",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items := GithubEnvelopes(GithubEnvelopeInput{Event: "sub_issues", Delivery: "d", EventID: "e", TraceID: "t", Body: tc.body}, "@legion")
			if len(items) != 1 {
				t.Fatalf("published %d envelopes, want 1", len(items))
			}
			if want := "notifications.github.example-org.example-repo.issue." + tc.wantNumber + ".sub_issue"; items[0].Topic != want {
				t.Fatalf("topic = %q, want %q", items[0].Topic, want)
			}
			payload := decodePayload(t, items[0].Payload)
			want := map[string]string{
				"number": tc.wantNumber, "parent_number": "41", "sub_issue_number": "7",
				"parent_repo": tc.wantParent, "sub_issue_repo": tc.wantChild,
			}
			for key, value := range want {
				if payload[key] != value {
					t.Errorf("payload %s = %q, want %q", key, payload[key], value)
				}
			}
		})
	}
}

func TestGithubEnvelopesSubIssuesTopic(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		action     string
		senderType string
	}{
		{name: "sub_issue_added from user", action: "sub_issue_added", senderType: "User"},
		{name: "sub_issue_removed from user", action: "sub_issue_removed", senderType: "User"},
		{name: "sub_issue_added from bot", action: "sub_issue_added", senderType: "Bot"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			items := GithubEnvelopes(GithubEnvelopeInput{
				Event:    "sub_issues",
				Delivery: "d1",
				EventID:  "e1",
				TraceID:  "t1",
				Body: map[string]any{
					"action":       tt.action,
					"parent_issue": map[string]any{"number": 42},
					"sub_issue":    map[string]any{"number": 99},
					"repository": map[string]any{
						"name": "example-repo",
						"owner": map[string]any{
							"login": "example-org",
						},
					},
					"sender": map[string]any{"login": "someone", "type": tt.senderType},
				},
			}, "@legion")
			if len(items) != 1 {
				t.Fatalf("expected 1 envelope, got %d", len(items))
			}
			if items[0].Topic != "notifications.github.example-org.example-repo.issue.42.sub_issue" {
				t.Fatalf("unexpected topic: %s", items[0].Topic)
			}
			wantSummary := "sub issue " + tt.action + ": example-org/example-repo#42"
			if items[0].PayloadSummary != wantSummary {
				t.Fatalf("summary = %q, want %q", items[0].PayloadSummary, wantSummary)
			}
		})
	}
}

func TestGithubEnvelopesMentionWithNumber(t *testing.T) {
	t.Parallel()
	items := GithubEnvelopes(GithubEnvelopeInput{
		Event:    "issue_comment",
		Delivery: "d1",
		EventID:  "e1",
		TraceID:  "t1",
		Body: map[string]any{
			"action": "created",
			"repository": map[string]any{
				"full_name": "sjawhar/envoy",
				"name":      "envoy",
				"owner": map[string]any{
					"login": "sjawhar",
				},
			},
			"issue": map[string]any{
				"number": 99,
				"title":  "Review request",
			},
			"comment": map[string]any{
				"body":     "@legion please review",
				"html_url": "https://github.com/sjawhar/envoy/issues/99#issuecomment-4",
				"user":     map[string]any{"login": "requester"},
			},
		},
	}, "@legion")
	if len(items) != 3 {
		t.Fatalf("expected 3 envelopes, got %d", len(items))
	}
	if items[0].Topic != "notifications.github.sjawhar.envoy.issue.99.mention" {
		t.Fatalf("unexpected topic[0]: %s", items[0].Topic)
	}
	if items[1].Topic != "notifications.github.sjawhar.envoy.mention" {
		t.Fatalf("unexpected topic[1]: %s", items[1].Topic)
	}
	if items[2].Topic != "notifications.github.sjawhar.envoy.issue.99.comment" {
		t.Fatalf("unexpected topic[2]: %s", items[2].Topic)
	}
	if items[0].DedupeKey != "github.d1" || items[1].DedupeKey != "github.d1" || items[2].DedupeKey != "github.d1" {
		t.Fatalf("expected shared dedupe key github.d1: %s / %s / %s", items[0].DedupeKey, items[1].DedupeKey, items[2].DedupeKey)
	}
}

func TestSlackEnvelopesThread(t *testing.T) {
	t.Parallel()
	items := SlackEnvelopes(SlackEnvelopeInput{
		EventID: "e1",
		TraceID: "t1",
		Body: map[string]any{
			"team_id":  "T01234567",
			"event_id": "Ev123",
			"event": map[string]any{
				"type":      "message",
				"user":      "U01234567",
				"channel":   "C01234567",
				"text":      "reply in thread",
				"thread_ts": "1234567890.123456",
			},
		},
	})
	if len(items) != 2 {
		t.Fatalf("expected 2 envelopes, got %d", len(items))
	}
	if items[0].Topic != "notifications.slack.T01234567.C01234567.thread.1234567890_123456.message" {
		t.Fatalf("unexpected thread topic: %s", items[0].Topic)
	}
	if items[1].Topic != "notifications.slack.T01234567.C01234567.message" {
		t.Fatalf("unexpected channel topic: %s", items[1].Topic)
	}
	if items[0].DedupeKey != "slack.Ev123" || items[1].DedupeKey != "slack.Ev123" {
		t.Fatalf("expected shared dedupe key slack.Ev123: %s / %s", items[0].DedupeKey, items[1].DedupeKey)
	}
}

func TestSlackEnvelopesThreadMention(t *testing.T) {
	t.Parallel()
	items := SlackEnvelopes(SlackEnvelopeInput{
		EventID: "e1",
		TraceID: "t1",
		Body: map[string]any{
			"team_id":  "T01234567",
			"event_id": "Ev123",
			"event": map[string]any{
				"type":      "app_mention",
				"user":      "U01234567",
				"channel":   "C01234567",
				"text":      "@bot help in thread",
				"thread_ts": "1234567890.123456",
			},
		},
	})
	if len(items) != 2 {
		t.Fatalf("expected 2 envelopes, got %d", len(items))
	}
	if items[0].Topic != "notifications.slack.T01234567.C01234567.thread.1234567890_123456.mention" {
		t.Fatalf("unexpected thread topic: %s", items[0].Topic)
	}
	if items[1].Topic != "notifications.slack.T01234567.C01234567.mention" {
		t.Fatalf("unexpected channel topic: %s", items[1].Topic)
	}
	if items[0].DedupeKey != "slack.Ev123" || items[1].DedupeKey != "slack.Ev123" {
		t.Fatalf("expected shared dedupe key slack.Ev123: %s / %s", items[0].DedupeKey, items[1].DedupeKey)
	}
}

func TestSlackEnvelopesNoThread(t *testing.T) {
	t.Parallel()
	items := SlackEnvelopes(SlackEnvelopeInput{
		EventID: "e1",
		TraceID: "t1",
		Body: map[string]any{
			"team_id":  "T01234567",
			"event_id": "Ev123",
			"event": map[string]any{
				"type":    "app_mention",
				"user":    "U01234567",
				"channel": "C01234567",
				"text":    "hello",
				"ts":      "9999999999.000000",
			},
		},
	})
	if len(items) != 1 {
		t.Fatalf("expected 1 envelope (no thread fallback), got %d", len(items))
	}
	if items[0].Topic != "notifications.slack.T01234567.C01234567.mention" {
		t.Fatalf("unexpected channel topic: %s", items[0].Topic)
	}
}

func TestSlackEnvelopeDefaultsUnknownTeamAndChannel(t *testing.T) {
	t.Parallel()
	item := SlackEnvelope(SlackEnvelopeInput{
		EventID: "e1",
		TraceID: "t1",
		Body: map[string]any{
			"event_id": "Ev123",
			"event": map[string]any{
				"type": "message",
				"text": "hello envoy",
			},
		},
	})
	if item.Topic != "notifications.slack.unknown.unknown.message" {
		t.Fatalf("unexpected topic: %s", item.Topic)
	}
	if item.DedupeKey != "slack.Ev123" {
		t.Fatalf("unexpected dedupe key: %s", item.DedupeKey)
	}
}

func TestGithubSummaryCapsLongFields(t *testing.T) {
	t.Parallel()
	summary := githubSummary("issues", map[string]any{
		"action": "opened",
		"repository": map[string]any{
			"name":  "example-repo",
			"owner": map[string]any{"login": strings.Repeat("o", 200)},
		},
		"issue": map[string]any{"number": 1, "title": "Long repository owner"},
	})
	if got := len([]rune(summary)); got != 160 {
		t.Fatalf("summary has %d runes, want 160: %q", got, summary)
	}
	if !strings.HasSuffix(summary, "…") {
		t.Fatalf("summary must end with an ellipsis when capped: %q", summary)
	}
	if strings.Contains(summary, "\n") {
		t.Fatalf("summary contains a newline: %q", summary)
	}
}

func TestGithubSummaryTruncatesTitleRunes(t *testing.T) {
	t.Parallel()
	title := strings.Repeat("🌍", 100)
	summary := githubSummary("pull_request", map[string]any{
		"action":       "opened",
		"repository":   map[string]any{"name": "example-repo", "owner": map[string]any{"login": "example-org"}},
		"pull_request": map[string]any{"number": 1, "title": title},
	})
	wantTitle := strings.Repeat("🌍", 90) + "…"
	if !strings.HasSuffix(summary, wantTitle) {
		t.Fatalf("summary = %q, want title suffix %q", summary, wantTitle)
	}
}

func TestGithubSubjectsWriteADottedOwnerOrNameAsOneSegment(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ got, want string }{
		{GithubSubject("sjawhar", ".github", "mention"), "notifications.github.sjawhar._github.mention"},
		{GithubResourceSubject("acme", "a.b", "pr", "7"), "notifications.github.acme.a_b.pr.7"},
		{GithubPushSubject("my-org", "a_b.c", "branch", "legion/X-1"), "notifications.github.my-org.a_b_c.push.branch.legion/X-1"},
		{GithubWorkflowSubject("acme", "site.io", "ci.yml", "completed"), "notifications.github.acme.site_io.workflow.ci_yml.completed"},
		{GithubDefaultBranchWorkflowSubject("acme.co", "site.io", "ci.yml", "completed", "workflow_dispatch"), "notifications.github.acme_co.site_io.default_branch.workflow.ci_yml.completed.workflow_dispatch"},
		{GithubJobSubject("acme", "site.io", "500", "completed"), "notifications.github.acme.site_io.job.500.completed"},
		{GithubSubject("acme", "widgets", "pr.7.checks"), "notifications.github.acme.widgets.pr.7.checks"},
	} {
		if tc.got != tc.want {
			t.Errorf("subject = %s, want %s", tc.got, tc.want)
		}
	}
}

func TestGithubTopicKindsHoldEveryTokenAfterTheRepository(t *testing.T) {
	t.Parallel()
	const prefix = "notifications.github.example-org.example-repo."
	topics := []string{
		GithubSubject("example-org", "example-repo", "mention"),
		GithubPushSubject("example-org", "example-repo", "branch", "main"),
		GithubWorkflowSubject("example-org", "example-repo", "ci.yml", "completed"),
		GithubPullRequestWorkflowSubject("example-org", "example-repo", "7", "ci.yml", "completed"),
		GithubDefaultBranchWorkflowSubject("example-org", "example-repo", "ci.yml", "completed", "schedule"),
		GithubJobSubject("example-org", "example-repo", "500", "completed"),
		GithubSubject("example-org", "example-repo", "pr.7.checks"),
	}
	var events []string
	for event := range githubEventKinds {
		events = append(events, event)
	}
	for event := range githubEventParents {
		events = append(events, event)
	}
	for _, event := range events {
		topics = append(topics, prefix+githubEventKinds[event])
		for _, body := range []map[string]any{{}, {"issue": map[string]any{"pull_request": map[string]any{}}}} {
			if parent := githubParentKind(event, body); parent != "" {
				topics = append(topics, prefix+parent)
			}
		}
	}
	goldens, err := filepath.Glob(filepath.Join("..", "..", "..", "contracts", "fixtures", "github-envelopes", "*.json"))
	if err != nil || len(goldens) == 0 {
		t.Fatalf("golden envelopes: %v, %d found", err, len(goldens))
	}
	for _, path := range goldens {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var golden struct {
			Topic string `json:"topic"`
		}
		if err := json.Unmarshal(raw, &golden); err != nil {
			t.Fatal(err)
		}
		topics = append(topics, golden.Topic)
	}
	for _, topic := range topics {
		parts := strings.Split(strings.TrimPrefix(topic, "notifications.github."), ".")
		if len(parts) < 3 || !slices.Contains(GithubTopicKinds, parts[2]) {
			t.Errorf("%s: token %q after the repository is not in GithubTopicKinds %v", topic, parts[min(2, len(parts)-1)], GithubTopicKinds)
		}
	}
}

func TestGithubEnvelopesCheckRunNotPublished(t *testing.T) {
	t.Parallel()
	items := GithubEnvelopes(GithubEnvelopeInput{
		Event:    "check_run",
		Delivery: "d1",
		EventID:  "e1",
		TraceID:  "t1",
		Body: map[string]any{
			"action": "completed",
			"repository": map[string]any{
				"full_name": "sjawhar/legion",
				"name":      "legion",
				"owner":     map[string]any{"login": "sjawhar"},
			},
			"check_run": map[string]any{
				"name":       "test",
				"status":     "completed",
				"conclusion": "success",
				"head_sha":   "abc123",
				"pull_requests": []any{
					map[string]any{"number": 42},
					map[string]any{"number": 43},
				},
			},
		},
	}, "@legion")
	if len(items) != 0 {
		t.Fatalf("check_run must not be published raw, got %d envelopes", len(items))
	}
}

func TestGithubEnvelopesCheckSuiteNotPublished(t *testing.T) {
	t.Parallel()
	items := GithubEnvelopes(GithubEnvelopeInput{
		Event:    "check_suite",
		Delivery: "d2",
		EventID:  "e2",
		TraceID:  "t2",
		Body: map[string]any{
			"action": "completed",
			"repository": map[string]any{
				"full_name": "sjawhar/legion",
				"name":      "legion",
				"owner":     map[string]any{"login": "sjawhar"},
			},
			"check_suite": map[string]any{
				"status":     "completed",
				"conclusion": "success",
				"pull_requests": []any{
					map[string]any{"number": 99},
				},
			},
		},
	}, "@legion")
	if len(items) != 0 {
		t.Fatalf("check_suite must not be published raw, got %d envelopes", len(items))
	}
}

func actionsJob(change func(body, checkRun map[string]any)) map[string]any {
	checkRun := map[string]any{
		"id":            float64(9001),
		"name":          "widgets-release / widgets-release",
		"status":        "completed",
		"conclusion":    "success",
		"started_at":    "2026-10-12T09:00:00Z",
		"completed_at":  "2026-10-12T09:04:00Z",
		"head_sha":      "abcdef1234567890abcdef1234567890abcdef12",
		"html_url":      "https://github.com/acme/widgets/actions/runs/500/job/9001",
		"details_url":   "https://github.com/acme/widgets/actions/runs/500/job/9001",
		"app":           map[string]any{"id": float64(15368), "slug": "github-actions"},
		"check_suite":   map[string]any{"id": float64(7001), "head_branch": "main", "head_sha": "abcdef1234567890abcdef1234567890abcdef12"},
		"pull_requests": []any{},
	}
	body := map[string]any{
		"action":     "completed",
		"check_run":  checkRun,
		"repository": map[string]any{"full_name": "acme/widgets", "name": "widgets", "owner": map[string]any{"login": "acme"}, "default_branch": "main"},
		"sender":     map[string]any{"login": "github-actions[bot]", "type": "Bot"},
	}
	if change != nil {
		change(body, checkRun)
	}
	return body
}

func checkRunEnvelopes(body map[string]any) []Envelope {
	return GithubEnvelopes(GithubEnvelopeInput{Event: "check_run", Delivery: "d-job", EventID: "e-job", TraceID: "t-job", Body: body}, "@legion")
}

func TestACompletedActionsCheckRunWithNoPullRequestIsAJobEnvelope(t *testing.T) {
	t.Parallel()
	items := checkRunEnvelopes(actionsJob(nil))
	if len(items) != 1 {
		t.Fatalf("envelopes = %d, want 1", len(items))
	}
	item := items[0]
	if err := item.Validate(); err != nil {
		t.Fatalf("envelope does not validate: %v", err)
	}
	if item.Topic != "notifications.github.acme.widgets.job.500.completed" {
		t.Fatalf("topic = %q", item.Topic)
	}
	if item.Source != "github" || item.SourceEventID != "d-job" || item.DedupeKey != "github.d-job" || item.EventID != "e-job" || item.TraceID != "t-job" {
		t.Fatalf("envelope identity = %+v", item)
	}
	if want := "job widgets-release / widgets-release run 500 completed/success"; item.PayloadSummary != want {
		t.Fatalf("summary = %q, want %q", item.PayloadSummary, want)
	}
	want := map[string]string{
		"kind":         "job",
		"repo":         "acme/widgets",
		"run_id":       "500",
		"job_id":       "9001",
		"name":         "widgets-release / widgets-release",
		"status":       "completed",
		"conclusion":   "success",
		"started_at":   "2026-10-12T09:00:00Z",
		"completed_at": "2026-10-12T09:04:00Z",
		"head_sha":     "abcdef1234567890abcdef1234567890abcdef12",
		"url":          "https://github.com/acme/widgets/actions/runs/500/job/9001",
	}
	if got := decodePayload(t, item.Payload); !maps.Equal(got, want) {
		t.Fatalf("payload = %v, want %v", got, want)
	}
}

func TestACheckRunWithAPullRequestStaysOnTheChecksPath(t *testing.T) {
	t.Parallel()
	body := actionsJob(func(_, checkRun map[string]any) {
		checkRun["pull_requests"] = []any{map[string]any{"number": float64(7)}}
	})
	if items := checkRunEnvelopes(body); len(items) != 0 {
		t.Fatalf("a pull request's check run published %d envelopes: %+v", len(items), items)
	}
}

func TestACheckRunFromAnotherAppIsNotAJob(t *testing.T) {
	t.Parallel()
	body := actionsJob(func(_, checkRun map[string]any) {
		checkRun["app"] = map[string]any{"id": float64(77), "slug": "acme-ci"}
	})
	if items := checkRunEnvelopes(body); len(items) != 0 {
		t.Fatalf("another App's check run published %d envelopes: %+v", len(items), items)
	}
}

func TestACheckRunNotYetCompletedIsNotAJob(t *testing.T) {
	t.Parallel()
	body := actionsJob(func(body, checkRun map[string]any) {
		body["action"] = "created"
		checkRun["status"] = "in_progress"
		delete(checkRun, "conclusion")
		delete(checkRun, "completed_at")
	})
	if items := checkRunEnvelopes(body); len(items) != 0 {
		t.Fatalf("a check run that has not finished published %d envelopes: %+v", len(items), items)
	}
}

func TestACheckRunWhoseDetailsURLNamesNoRunIsNotAJob(t *testing.T) {
	t.Parallel()
	for _, url := range []string{
		"",
		"https://github.com/acme/widgets/runs/9001",
		"https://github.com/acme/widgets/actions/runs/500",
		"https://github.com/acme/widgets/actions/runs/500/job/9001/attempts/2",
		"https://github.com/acme/widgets/actions/runs/run/job/9001",
		"https://ci.acme.example/acme/widgets/actions/runs/500/job/9001",
	} {
		body := actionsJob(func(_, checkRun map[string]any) { checkRun["details_url"] = url })
		if items := checkRunEnvelopes(body); len(items) != 0 {
			t.Errorf("details_url %q published %d envelopes", url, len(items))
		}
	}
}

func TestAJobOnADefaultBranchNamedOtherThanMainIsAJob(t *testing.T) {
	t.Parallel()
	body := actionsJob(func(body, checkRun map[string]any) {
		body["repository"].(map[string]any)["default_branch"] = "trunk"
		checkRun["check_suite"].(map[string]any)["head_branch"] = "trunk"
	})
	if items := checkRunEnvelopes(body); len(items) != 1 || items[0].Topic != "notifications.github.acme.widgets.job.500.completed" {
		t.Fatalf("a job on the default branch trunk published %+v, want one job envelope", items)
	}
}

func TestAJobOfARunOnAnotherBranchIsNotAJob(t *testing.T) {
	t.Parallel()
	for _, branch := range []string{"gh-readonly-queue/main/pr-1-abcdef1234567890abcdef1234567890abcdef12", "feature/widgets", "Main"} {
		body := actionsJob(func(_, checkRun map[string]any) {
			checkRun["check_suite"].(map[string]any)["head_branch"] = branch
		})
		if items := checkRunEnvelopes(body); len(items) != 0 {
			t.Errorf("a job on %q published %d envelopes", branch, len(items))
		}
	}
}

func TestAJobWhosePayloadNamesNoBranchIsNotAJob(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(body, checkRun map[string]any){
		"no check suite branch": func(_, checkRun map[string]any) {
			delete(checkRun["check_suite"].(map[string]any), "head_branch")
		},
		"a null check suite branch": func(_, checkRun map[string]any) {
			checkRun["check_suite"].(map[string]any)["head_branch"] = nil
		},
		"no check suite":    func(_, checkRun map[string]any) { delete(checkRun, "check_suite") },
		"no default branch": func(body, _ map[string]any) { delete(body["repository"].(map[string]any), "default_branch") },
		"both empty": func(body, checkRun map[string]any) {
			body["repository"].(map[string]any)["default_branch"] = ""
			checkRun["check_suite"].(map[string]any)["head_branch"] = ""
		},
	} {
		if items := checkRunEnvelopes(actionsJob(change)); len(items) != 0 {
			t.Errorf("%s: published %d envelopes", name, len(items))
		}
	}
}

func TestAJobEnvelopeCapsEveryTextItCopies(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("界", 3000)
	body := actionsJob(func(_, checkRun map[string]any) {
		for _, key := range []string{"name", "status", "conclusion", "started_at", "completed_at", "head_sha", "html_url"} {
			checkRun[key] = long
		}
	})
	items := checkRunEnvelopes(body)
	if len(items) != 1 {
		t.Fatalf("envelopes = %d, want 1", len(items))
	}
	for key, value := range decodePayload(t, items[0].Payload) {
		if runes := utf8.RuneCountInString(value); runes > maxEnvelopeTextRunes+1 {
			t.Errorf("payload %s is %d runes, past the %d-rune cap and its ellipsis", key, runes, maxEnvelopeTextRunes)
		}
	}
	if summary := items[0].PayloadSummary; utf8.RuneCountInString(summary) > 160 || strings.Contains(summary, "\n") {
		t.Fatalf("summary = %q, want one line of at most 160 runes", summary)
	}
}

func TestGithubCIObservations(t *testing.T) {
	t.Parallel()
	checkRunBody := func(prs []any) map[string]any {
		return map[string]any{
			"action": "completed",
			"repository": map[string]any{
				"full_name": "sjawhar/legion",
				"name":      "legion",
				"owner":     map[string]any{"login": "sjawhar"},
			},
			"check_run": map[string]any{
				"id":            float64(987654321),
				"name":          "unit-tests",
				"status":        "completed",
				"conclusion":    "failure",
				"head_sha":      "deadbeef",
				"html_url":      "https://example-host/checks/987654321",
				"completed_at":  "2026-09-07T03:00:00Z",
				"app":           map[string]any{"id": float64(12345)},
				"pull_requests": prs,
			},
		}
	}

	t.Run("check_run one PR", func(t *testing.T) {
		obs := GithubCIObservations("check_run", checkRunBody([]any{map[string]any{"number": 42}}), "")
		if len(obs) != 1 {
			t.Fatalf("expected 1 observation, got %d", len(obs))
		}
		o := obs[0]
		if o.Owner != "sjawhar" || o.Repo != "legion" || o.Number != "42" || o.SHA != "deadbeef" ||
			o.AppID != "12345" || o.CheckName != "unit-tests" || o.CheckRunID != 987654321 ||
			o.URL != "https://example-host/checks/987654321" || o.ObservedAt != "2026-09-07T03:00:00Z" ||
			o.Status != "completed" || o.Conclusion != "failure" {
			t.Fatalf("unexpected observation: %+v", o)
		}
	})

	t.Run("check_run multiple PRs fan out", func(t *testing.T) {
		obs := GithubCIObservations("check_run", checkRunBody([]any{
			map[string]any{"number": 42},
			map[string]any{"number": 43},
		}), "")

		if len(obs) != 2 {
			t.Fatalf("expected 2 observations, got %d", len(obs))
		}
		if obs[0].Number != "42" || obs[1].Number != "43" {
			t.Fatalf("unexpected PR numbers: %q, %q", obs[0].Number, obs[1].Number)
		}
	})

	t.Run("check_run no PR yields nothing", func(t *testing.T) {
		if obs := GithubCIObservations("check_run", checkRunBody([]any{}), ""); len(obs) != 0 {
			t.Fatalf("expected no observations for un-PR'd check_run, got %d", len(obs))
		}
	})

	suiteBody := func(suite map[string]any) map[string]any {
		body := checkRunBody([]any{})
		if suite != nil {
			body["check_run"].(map[string]any)["check_suite"] = suite
		}
		return body
	}

	t.Run("check_run with no PR on a pull head ref is attributed by it", func(t *testing.T) {
		obs := GithubCIObservations("check_run", suiteBody(map[string]any{
			"id":          float64(900),
			"head_branch": "refs/pull/42/head",
		}), "")

		if len(obs) != 1 {
			t.Fatalf("expected 1 observation, got %d", len(obs))
		}
		if o := obs[0]; o.Number != "42" || o.CheckName != "unit-tests" || o.SHA != "deadbeef" ||
			o.CheckRunID != 987654321 || o.Conclusion != "failure" {
			t.Fatalf("unexpected observation: %+v", o)
		}
	})

	for _, head := range []struct {
		name   string
		branch string
	}{
		{name: "a zero number", branch: "refs/pull/0/head"},
		{name: "a leading zero", branch: "refs/pull/007/head"},
		{name: "a number that is not one", branch: "refs/pull/x/head"},
		{name: "the merge ref", branch: "refs/pull/42/merge"},
		{name: "the default branch", branch: "main"},
		{name: "a topic branch", branch: "feature/x"},
		{name: "a merge queue branch", branch: "gh-readonly-queue/main/pr-1-deadbeef"},
		{name: "an empty head branch", branch: ""},
	} {
		t.Run("check_run with no PR on "+head.name+" yields nothing", func(t *testing.T) {
			body := suiteBody(map[string]any{"id": float64(900), "head_branch": head.branch})
			if obs := GithubCIObservations("check_run", body, ""); len(obs) != 0 {
				t.Fatalf("head branch %q yielded %+v", head.branch, obs)
			}
		})
	}

	t.Run("check_run with no PR and no check_suite yields nothing", func(t *testing.T) {
		if obs := GithubCIObservations("check_run", suiteBody(nil), ""); len(obs) != 0 {
			t.Fatalf("a run carrying no check suite yielded %+v", obs)
		}
	})

	t.Run("check_suite with no PR on a pull head ref is attributed by it", func(t *testing.T) {
		body := map[string]any{
			"action": "completed",
			"repository": map[string]any{
				"full_name": "sjawhar/legion",
				"name":      "legion",
				"owner":     map[string]any{"login": "sjawhar"},
			},
			"check_suite": map[string]any{
				"id":            float64(900),
				"status":        "completed",
				"conclusion":    "success",
				"head_sha":      "deadbeef",
				"head_branch":   "refs/pull/42/head",
				"updated_at":    "2026-09-07T03:01:00Z",
				"app":           map[string]any{"id": float64(15368)},
				"pull_requests": []any{},
			},
		}
		obs := GithubCIObservations("check_suite", body, "")
		if len(obs) != 1 {
			t.Fatalf("expected 1 observation, got %d", len(obs))
		}
		if want := (CIObservation{
			Owner:                   "sjawhar",
			Repo:                    "legion",
			Number:                  "42",
			SHA:                     "deadbeef",
			AppID:                   "15368",
			SuiteID:                 "900",
			SuiteListsNoPullRequest: true,
			Status:                  "completed",
			Conclusion:              "success",
			ObservedAt:              "2026-09-07T03:01:00Z",
		}); obs[0] != want {
			t.Fatalf("suite observation = %+v, want %+v", obs[0], want)
		}
	})

	suite := func(app map[string]any) map[string]any {
		object := map[string]any{
			"id":            float64(901),
			"status":        "completed",
			"conclusion":    "success",
			"head_sha":      "deadbeef",
			"updated_at":    "2026-09-07T03:01:00Z",
			"pull_requests": []any{map[string]any{"number": 42}},
		}
		if app != nil {
			object["app"] = app
		}
		return map[string]any{
			"action": "completed",
			"repository": map[string]any{
				"full_name": "sjawhar/legion",
				"name":      "legion",
				"owner":     map[string]any{"login": "sjawhar"},
			},
			"check_suite": object,
		}
	}
	for _, app := range []float64{900, 901} {
		t.Run(fmt.Sprintf("a completed suite of App %.0f maps to nothing", app), func(t *testing.T) {
			if obs := GithubCIObservations("check_suite", suite(map[string]any{"id": app}), ""); len(obs) != 0 {
				t.Fatalf("App %.0f's completed suite mapped to %+v, want nothing", app, obs)
			}
		})
	}
	for _, tc := range []struct {
		name  string
		app   map[string]any
		appID string
	}{
		{name: "an Actions suite maps to its observation", app: map[string]any{"id": float64(15368)}, appID: "15368"},
		{name: "a suite naming no App maps to its observation", app: nil, appID: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := CIObservation{
				Owner: "sjawhar", Repo: "legion", Number: "42", SHA: "deadbeef", AppID: tc.appID,
				SuiteID: "901", Status: "completed", Conclusion: "success", ObservedAt: "2026-09-07T03:01:00Z",
			}
			if obs := GithubCIObservations("check_suite", suite(tc.app), ""); len(obs) != 1 || obs[0] != want {
				t.Fatalf("observations = %+v, want only %+v", obs, want)
			}
		})
	}
	t.Run("a merge-window check run of App 900 maps to its observation", func(t *testing.T) {
		body := checkRunBody([]any{map[string]any{"number": 42}})
		run := body["check_run"].(map[string]any)
		run["name"] = "merge-window"
		run["app"] = map[string]any{"id": float64(900)}
		obs := GithubCIObservations("check_run", body, "")
		if len(obs) != 1 || obs[0].CheckName != "merge-window" || obs[0].AppID != "900" || obs[0].CheckRunID != 987654321 {
			t.Fatalf("observations = %+v, want the merge-window run of App 900", obs)
		}
	})

	t.Run("check_run missing head_sha yields nothing", func(t *testing.T) {
		body := checkRunBody([]any{map[string]any{"number": 42}})
		delete(body["check_run"].(map[string]any), "head_sha")
		if obs := GithubCIObservations("check_run", body, ""); len(obs) != 0 {
			t.Fatalf("expected no observations without head_sha, got %d", len(obs))
		}
	})

}

func TestGithubCIObservationsSkipMalformedPRNumbers(t *testing.T) {
	t.Parallel()
	for _, number := range []any{42.5, "abc"} {
		body := map[string]any{
			"repository": map[string]any{
				"name":  "example-repo",
				"owner": map[string]any{"login": "example-org"},
			},
			"check_run": map[string]any{
				"id":            42,
				"name":          "build",
				"head_sha":      "abcdef",
				"pull_requests": []any{map[string]any{"number": number}},
			},
		}
		if observations := GithubCIObservations("check_run", body, ""); len(observations) != 0 {
			t.Fatalf("PR number %v yielded observations: %+v", number, observations)
		}
	}
}
func TestGithubCIObservationsSkipMalformedCheckRunIDs(t *testing.T) {
	t.Parallel()
	for _, checkRunID := range []any{nil, float64(0), "0", "not-an-id", float64(12.5), "-1"} {
		body := map[string]any{
			"repository": map[string]any{
				"name":  "example-repo",
				"owner": map[string]any{"login": "example-org"},
			},
			"check_run": map[string]any{
				"id":            checkRunID,
				"name":          "build",
				"head_sha":      "abcdef",
				"pull_requests": []any{map[string]any{"number": 42}},
			},
		}
		if observations := GithubCIObservations("check_run", body, ""); len(observations) != 0 {
			t.Fatalf("check run ID %v yielded observations: %+v", checkRunID, observations)
		}
	}
}

func TestGithubCIObservationMapsARestListedCheckRun(t *testing.T) {
	t.Parallel()
	object := map[string]any{
		"id":           float64(126934155799),
		"name":         "ci-ok",
		"status":       "completed",
		"conclusion":   "failure",
		"head_sha":     "deadbeef",
		"html_url":     "https://example-host/checks/126934155799",
		"started_at":   "2026-09-07T02:59:00Z",
		"completed_at": "2026-09-07T03:00:00Z",
		"app":          map[string]any{"id": float64(12345)},
		"check_suite":  map[string]any{"id": float64(900)},
	}
	obs, ok := GithubCIObservation("check_run", object, "sjawhar", "legion", "42")
	if !ok {
		t.Fatalf("a listed check run mapped to nothing")
	}
	if want := (CIObservation{
		Owner:       "sjawhar",
		Repo:        "legion",
		Number:      "42",
		SHA:         "deadbeef",
		AppID:       "12345",
		CheckName:   "ci-ok",
		CheckRunID:  126934155799,
		SuiteID:     "900",
		URL:         "https://example-host/checks/126934155799",
		Status:      "completed",
		Conclusion:  "failure",
		ObservedAt:  "2026-09-07T03:00:00Z",
		StartedAt:   "2026-09-07T02:59:00Z",
		CompletedAt: "2026-09-07T03:00:00Z",
	}); obs != want {
		t.Fatalf("observation = %+v, want %+v", obs, want)
	}
}

func TestGithubCIObservationSaysWhetherASuiteListsNoPullRequest(t *testing.T) {
	t.Parallel()
	suite := func(pullRequests any, listed bool) map[string]any {
		object := map[string]any{
			"id": float64(125398687191), "status": "completed", "conclusion": "action_required",
			"head_sha": "a6998d34", "updated_at": "2026-11-30T05:32:05Z", "app": map[string]any{"id": float64(15368)},
		}
		if listed {
			object["pull_requests"] = pullRequests
		}
		return object
	}
	for _, c := range []struct {
		name   string
		object map[string]any
		want   bool
	}{
		{"a fork's suite, no pull request listed", suite([]any{}, true), true},
		{"a same-repository suite listing its pull request", suite([]any{map[string]any{"number": float64(4209)}}, true), false},
		{"a suite object with no pull_requests list", suite(nil, false), false},
	} {
		obs, ok := GithubCIObservation("check_suite", c.object, "cybermonklabs", "legion", "4209")
		if !ok || obs.SuiteListsNoPullRequest != c.want {
			t.Errorf("%s: observation %+v (mapped %t), want SuiteListsNoPullRequest %t", c.name, obs, ok, c.want)
		}
	}
}

func TestGithubCIObservationAgreesWithTheWebhooksFanOut(t *testing.T) {
	t.Parallel()
	run := map[string]any{
		"id":            float64(987654321),
		"name":          "unit-tests",
		"status":        "completed",
		"conclusion":    "failure",
		"head_sha":      "deadbeef",
		"html_url":      "https://example-host/checks/987654321",
		"completed_at":  "2026-09-07T03:00:00Z",
		"app":           map[string]any{"id": float64(12345)},
		"check_suite":   map[string]any{"id": float64(900), "head_branch": "refs/pull/42/head"},
		"pull_requests": []any{map[string]any{"number": 42}},
	}
	body := map[string]any{
		"action": "completed",
		"repository": map[string]any{
			"full_name": "sjawhar/legion",
			"name":      "legion",
			"owner":     map[string]any{"login": "sjawhar"},
		},
		"check_run": run,
	}
	fanned := GithubCIObservations("check_run", body, "")
	if len(fanned) != 1 {
		t.Fatalf("expected 1 observation, got %d", len(fanned))
	}
	mapped, ok := GithubCIObservation("check_run", run, "sjawhar", "legion", "42")
	if !ok || mapped != fanned[0] {
		t.Fatalf("mapped = %+v (ok=%v), webhook fan-out = %+v", mapped, ok, fanned[0])
	}
}

// TestARulesetDeliveryWakesItsRepositoryOrItsOrganization holds GithubReadinessEnvelope's answer to
// a repository_ruleset delivery: a repository's ruleset wakes that repository's readiness subject,
// an organization's, which names no repository, wakes the organization's subject, and neither
// carries the ruleset's rules. A tag or push ruleset applies no rule to a branch, so it wakes
// nothing; a ruleset whose target the delivery omits wakes as a branch ruleset does. A delivery
// whose body holds a repository is a repository's ruleset, whatever the repository's name, an
// organization's login beside it too.
//
// Fails where a tag or push ruleset's delivery wakes its repository or its organization, or where
// the repository named "unknown" is taken for no repository and its delivery wakes the
// organization.
func TestARulesetDeliveryWakesItsRepositoryOrItsOrganization(t *testing.T) {
	t.Parallel()
	ruleset := map[string]any{"id": float64(71), "target": "branch", "rules": []any{map[string]any{"type": "required_status_checks"}}}
	targeted := func(target string) map[string]any {
		out := maps.Clone(ruleset)
		if target == "" {
			delete(out, "target")
		} else {
			out["target"] = target
		}
		return out
	}
	widgets := map[string]any{"full_name": "acme/widgets", "name": "widgets", "owner": map[string]any{"login": "acme"}}
	for _, tc := range []struct {
		name    string
		body    map[string]any
		topic   string
		payload map[string]string
	}{
		{"a repository's ruleset", map[string]any{"action": "edited", "repository_ruleset": ruleset,
			"repository": map[string]any{"full_name": "acme/widgets", "name": "widgets", "owner": map[string]any{"login": "acme"}}},
			"notifications.github.acme.widgets.readiness",
			map[string]string{"kind": "ruleset", "action": "edited", "ruleset_id": "71", "repo": "acme/widgets"}},
		{"an organization's ruleset", map[string]any{"action": "deleted", "repository_ruleset": ruleset,
			"organization": map[string]any{"login": "acme"}},
			"notifications.github.acme." + GithubOrganizationSegment + ".readiness",
			map[string]string{"kind": "ruleset", "action": "deleted", "ruleset_id": "71", "org": "acme"}},
		{"no ruleset", map[string]any{"action": "edited", "repository": map[string]any{"full_name": "acme/widgets"}}, "", nil},
		{"no repository and no organization", map[string]any{"action": "edited", "repository_ruleset": ruleset}, "", nil},
		{"a repository's tag ruleset", map[string]any{"action": "edited", "repository_ruleset": targeted("tag"), "repository": widgets}, "", nil},
		{"an organization's push ruleset", map[string]any{"action": "created", "repository_ruleset": targeted("push"),
			"organization": map[string]any{"login": "acme"}}, "", nil},
		{"control: a ruleset with no target", map[string]any{"action": "edited", "repository_ruleset": targeted(""), "repository": widgets},
			"notifications.github.acme.widgets.readiness",
			map[string]string{"kind": "ruleset", "action": "edited", "ruleset_id": "71", "repo": "acme/widgets"}},
		{"a repository named unknown, beside its organization", map[string]any{"action": "edited", "repository_ruleset": ruleset,
			"repository":   map[string]any{"full_name": "acme/unknown", "name": "unknown", "owner": map[string]any{"login": "acme"}},
			"organization": map[string]any{"login": "acme"}},
			"notifications.github.acme.unknown.readiness",
			map[string]string{"kind": "ruleset", "action": "edited", "ruleset_id": "71", "repo": "acme/unknown"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			item, ok := GithubReadinessEnvelope(GithubEnvelopeInput{Event: "repository_ruleset", Delivery: "d-1", EventID: "e-1", TraceID: "t-1", Body: tc.body})
			if !ok {
				if tc.topic != "" {
					t.Fatal("no readiness envelope, want a wake-up")
				}
				return
			}
			if tc.topic == "" {
				t.Fatalf("a wake-up on %q, want none", item.Topic)
			}
			var payload map[string]string
			if err := json.Unmarshal([]byte(item.Payload), &payload); err != nil || item.Topic != tc.topic || !maps.Equal(payload, tc.payload) {
				t.Fatalf("envelope on %q with payload %s (%v), want %q with %v", item.Topic, item.Payload, err, tc.topic, tc.payload)
			}
			if item.GithubBody != "" || strings.Contains(item.Payload, "required_status_checks") {
				t.Fatalf("the wake-up carries the ruleset: %+v", item)
			}
			if err := item.Validate(); err != nil {
				t.Fatalf("the wake-up is not a valid envelope: %v", err)
			}
		})
	}
}
