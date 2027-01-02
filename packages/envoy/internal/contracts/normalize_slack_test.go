package contracts

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestAWorkflowFileNameIsOneValidSubjectSegment(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ file, want string }{
		{"my ci.yml", "notifications.github.acme.widgets.workflow.my_ci_yml.completed"},
		{"a\tb\nc*d>e.yml", "notifications.github.acme.widgets.workflow.a_b_c_d_e_yml.completed"},
		{"my\u00a0ci\u2028\x01.yml", "notifications.github.acme.widgets.workflow.my_ci___yml.completed"},
	} {
		item := GithubEnvelope(GithubEnvelopeInput{Event: "workflow_run", Delivery: "d", EventID: "e", TraceID: "t", Body: map[string]any{
			"action":     "completed",
			"repository": map[string]any{"name": "widgets", "full_name": "acme/widgets", "owner": map[string]any{"login": "acme"}},
			"workflow_run": map[string]any{
				"name": "CI", "path": ".github/workflows/" + tc.file, "head_branch": "main", "id": float64(1),
			},
		}})
		if item.Topic != tc.want {
			t.Errorf("workflow file %q: topic = %q, want %q", tc.file, item.Topic, tc.want)
		}
	}
}

func TestGithubEnvelopesWorkflowRunWithPullRequestsHasNoWorkflowEnvelope(t *testing.T) {
	t.Parallel()
	for _, path := range []string{
		".github/workflows/checks.yml",
		".github/workflows/ci-results.yml",
		".github/workflows/CI-Results.yaml",
		"tools/.github/workflows/ci-results-push.yaml",
	} {
		items := GithubEnvelopes(GithubEnvelopeInput{
			Event: "workflow_run", Delivery: "delivery", EventID: "event", TraceID: "trace",
			Body: map[string]any{
				"action":     "completed",
				"repository": map[string]any{"name": "example-repo", "owner": map[string]any{"login": "example-org"}},
				"workflow_run": map[string]any{
					"path":          path,
					"head_branch":   "feature/add.payload",
					"pull_requests": []any{map[string]any{"number": 30}},
				},
			},
		}, "@envoy")
		if len(items) != 1 || !strings.HasPrefix(items[0].Topic, "notifications.github.example-org.example-repo.pr_workflow.30.") {
			t.Errorf("%s: published on %q, want the pull request workflow envelope alone", path, envelopeTopics(items))
		}
	}
}

func TestSlackSummary(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		body map[string]any
		want string
	}{
		{
			name: "mention",
			body: map[string]any{
				"team_id": "T01234567",
				"event":   map[string]any{"type": "app_mention", "channel": "C01234567", "user": "U01234567", "text": "Please review"},
			},
			want: "slack mention in C01234567 from U01234567: Please review",
		},
		{
			name: "message",
			body: map[string]any{
				"team_id": "T01234567",
				"event":   map[string]any{"type": "message", "channel": "C01234567", "user": "U01234567", "text": "An update"},
			},
			want: "slack message in C01234567 from U01234567: An update",
		},
		{
			name: "thread reply",
			body: map[string]any{
				"team_id": "T01234567",
				"event":   map[string]any{"type": "message", "channel": "C01234567", "user": "U01234567", "thread_ts": "123.456", "text": "A reply"},
			},
			want: "slack thread reply in C01234567 from U01234567 (thread 123.456): A reply",
		},
		{
			name: "bot message prefers username",
			body: map[string]any{
				"team_id": "T01234567",
				"event":   map[string]any{"type": "message", "subtype": "bot_message", "channel": "C01234567", "bot_id": "B01234567", "username": "build-bot", "text": "Build passed"},
			},
			want: "slack bot message in C01234567 from build-bot: Build passed",
		},
		{
			name: "changed message reads nested facts",
			body: map[string]any{
				"team_id": "T01234567",
				"event": map[string]any{
					"type": "message", "subtype": "message_changed", "channel": "C01234567",
					"message": map[string]any{"user": "U01234567", "ts": "456.789", "text": "New text"},
				},
			},
			want: "slack message edited in C01234567 by U01234567 at 456.789: New text",
		},
		{
			name: "deleted message has timestamp only",
			body: map[string]any{
				"team_id": "T01234567",
				"event":   map[string]any{"type": "message", "subtype": "message_deleted", "channel": "C01234567", "deleted_ts": "456.789"},
			},
			want: "slack message deleted in C01234567: 456.789",
		},
		{
			name: "files add title",
			body: map[string]any{
				"team_id": "T01234567",
				"event": map[string]any{
					"type": "message", "channel": "C01234567", "user": "U01234567", "text": "See attachment",
					"files": []any{map[string]any{"title": "design", "filetype": "pdf"}},
				},
			},
			want: "slack message in C01234567 from U01234567: See attachment (1 file(s): design)",
		},
		{
			name: "unknown subtype",
			body: map[string]any{
				"team_id": "T01234567",
				"event":   map[string]any{"type": "message", "subtype": "channel_join", "channel": "C01234567", "text": "Joined"},
			},
			want: "slack channel_join message in C01234567: Joined",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := SlackEnvelope(SlackEnvelopeInput{Body: tt.body, EventID: "event", TraceID: "trace"}).PayloadSummary
			if got != tt.want {
				t.Fatalf("summary = %q, want %q", got, tt.want)
			}
			if len([]rune(got)) > 160 || strings.Contains(got, "\n") {
				t.Fatalf("summary must be a one-line maximum-160-rune string: %q", got)
			}
		})
	}
}

func TestSlackPayload(t *testing.T) {
	t.Parallel()
	longText := strings.Repeat("a", 3000)
	elevenFiles := make([]any, 11)
	wantTen := make([]map[string]string, 10)
	for i := range elevenFiles {
		id := fmt.Sprintf("F%010d", i)
		elevenFiles[i] = map[string]any{"id": id}
		if i < 10 {
			wantTen[i] = map[string]string{"id": id}
		}
	}
	tests := []struct {
		name        string
		body        map[string]any
		want        map[string]string
		omitted     []string
		wantTextLen int
		wantFiles   []map[string]string
	}{
		{
			name: "bot message captures bot files and attachments",
			body: map[string]any{
				"team_id": "T01234567",
				"event": map[string]any{
					"type": "message", "subtype": "bot_message", "channel": "C01234567", "channel_type": "channel",
					"bot_id": "B01234567", "bot_profile": map[string]any{"name": "fallback-name"}, "username": "build-bot",
					"ts": "123.456", "event_ts": "123.457", "thread_ts": "123.000", "text": "Build passed",
					"files": []any{
						map[string]any{
							"id": "F01234567", "name": "first.txt", "filetype": "text", "mimetype": "text/plain",
							"url_private": "https://files.slack.com/files-pri/T01234567-F01234567/first.txt",
						},
						map[string]any{
							"id": "F01234568", "name": "second.pdf", "filetype": "pdf", "mimetype": "application/pdf",
							"url_private": "https://files.slack.com/files-pri/T01234567-F01234568/second.pdf",
						},
					},
					"attachments": []any{map[string]any{}, map[string]any{}},
				},
			},
			want: map[string]string{
				"kind": "message", "event_type": "message", "subtype": "bot_message", "team_id": "T01234567",
				"channel_id": "C01234567", "channel_type": "channel", "bot_id": "B01234567", "bot_name": "build-bot",
				"ts": "123.456", "event_ts": "123.457", "thread_ts": "123.000", "text": "Build passed",
				"file_count": "2", "attachment_count": "2",
			},
			omitted: []string{"user_id", "root_ts"},
			wantFiles: []map[string]string{
				{
					"id": "F01234567", "name": "first.txt", "mimetype": "text/plain",
					"url_private": "https://files.slack.com/files-pri/T01234567-F01234567/first.txt",
				},
				{
					"id": "F01234568", "name": "second.pdf", "mimetype": "application/pdf",
					"url_private": "https://files.slack.com/files-pri/T01234567-F01234568/second.pdf",
				},
			},
		},
		{
			name: "a mention with an image names the file and where to fetch it, and nothing else of it",
			body: map[string]any{
				"team_id": "T01234567",
				"event": map[string]any{
					"type": "app_mention", "channel": "C01234567", "user": "U01234567", "ts": "123.456",
					"thread_ts": "123.000", "text": "<@U0LEGION> what does this show?",
					"files": []any{map[string]any{
						"id": "F0IMAGE01", "name": "screenshot.png", "title": "screenshot", "mimetype": "image/png",
						"filetype": "png", "size": 48213, "mode": "hosted", "is_external": false,
						"url_private":          "https://files.slack.com/files-pri/T01234567-F0IMAGE01/screenshot.png",
						"url_private_download": "https://files.slack.com/files-pri/T01234567-F0IMAGE01/download/screenshot.png",
						"thumb_360":            "https://files.slack.com/files-tmb/T01234567-F0IMAGE01-0a1b2c3d4e/screenshot_360.png",
						"permalink":            "https://example.slack.com/files/U01234567/F0IMAGE01/screenshot.png",
					}},
				},
			},
			want: map[string]string{"kind": "mention", "channel_id": "C01234567", "user_id": "U01234567", "file_count": "1"},
			wantFiles: []map[string]string{{
				"id": "F0IMAGE01", "name": "screenshot.png", "mimetype": "image/png",
				"url_private": "https://files.slack.com/files-pri/T01234567-F0IMAGE01/screenshot.png",
			}},
		},
		{
			name: "a file Slack sent without its details is listed by its id alone",
			body: map[string]any{
				"team_id": "T01234567",
				"event": map[string]any{
					"type": "app_mention", "channel": "C01234567", "user": "U01234567", "ts": "123.456", "text": "see this",
					"files": []any{map[string]any{"id": "F0HIDDEN1", "file_access": "check_file_info"}},
				},
			},
			want:      map[string]string{"file_count": "1"},
			wantFiles: []map[string]string{{"id": "F0HIDDEN1"}},
		},
		{
			name: "past ten files the count names them all and the list the first ten",
			body: map[string]any{
				"team_id": "T01234567",
				"event": map[string]any{
					"type": "message", "channel": "C01234567", "user": "U01234567", "ts": "123.456", "text": "many",
					"files": elevenFiles,
				},
			},
			want:      map[string]string{"file_count": "11"},
			wantFiles: wantTen,
		},
		{
			name: "changed message uses nested message fields",
			body: map[string]any{
				"team_id": "T01234567",
				"event": map[string]any{
					"type": "message", "subtype": "message_changed", "channel": "C01234567", "event_ts": "124.000",
					"message": map[string]any{
						"user": "U01234567", "ts": "123.456", "thread_ts": "123.000", "text": "Updated message",
						"edited": map[string]any{"user": "U01234567"},
					},
				},
			},
			want: map[string]string{
				"kind": "message", "event_type": "message", "subtype": "message_changed", "team_id": "T01234567",
				"channel_id": "C01234567", "user_id": "U01234567", "ts": "123.456", "event_ts": "124.000",
				"thread_ts": "123.000", "text": "Updated message", "edited_by": "U01234567",
			},
		},
		{
			name: "deleted message omits text",
			body: map[string]any{
				"team_id": "T01234567",
				"event":   map[string]any{"type": "message", "subtype": "message_deleted", "channel": "C01234567", "deleted_ts": "123.456"},
			},
			want:    map[string]string{"deleted_ts": "123.456"},
			omitted: []string{"text"},
		},
		{
			name: "thread broadcast captures root timestamp",
			body: map[string]any{
				"team_id": "T01234567",
				"event": map[string]any{
					"type": "message", "subtype": "thread_broadcast", "channel": "C01234567", "user": "U01234567",
					"ts": "123.456", "text": "Broadcast", "root": map[string]any{"ts": "123.000"},
				},
			},
			want: map[string]string{"root_ts": "123.000"},
		},
		{
			name: "long text is capped and marked",
			body: map[string]any{
				"team_id": "T01234567",
				"event":   map[string]any{"type": "message", "channel": "C01234567", "user": "U01234567", "text": longText},
			},
			want:        map[string]string{"body_truncated": "true"},
			wantTextLen: 2048,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			payload, files := decodeSlackPayload(t, SlackEnvelope(SlackEnvelopeInput{Body: tt.body, EventID: "event", TraceID: "trace"}).Payload)
			for key, want := range tt.want {
				if got := payload[key]; got != want {
					t.Fatalf("payload[%q] = %q, want %q", key, got, want)
				}
			}
			for _, key := range tt.omitted {
				if _, found := payload[key]; found {
					t.Fatalf("payload unexpectedly contains %q: %q", key, payload[key])
				}
			}
			if tt.wantTextLen != 0 && len([]rune(payload["text"])) != tt.wantTextLen {
				t.Fatalf("text has %d runes, want %d", len([]rune(payload["text"])), tt.wantTextLen)
			}
			if !reflect.DeepEqual(files, tt.wantFiles) {
				t.Fatalf("files = %v, want %v", files, tt.wantFiles)
			}
		})
	}
}

func decodeSlackPayload(t *testing.T, raw string) (map[string]string, []map[string]string) {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &fields); err != nil {
		t.Fatalf("invalid payload JSON: %v", err)
	}
	var files []map[string]string
	if listed, found := fields["files"]; found {
		if err := json.Unmarshal(listed, &files); err != nil {
			t.Fatalf("files is not a list of objects of strings: %s", listed)
		}
		delete(fields, "files")
	}
	payload := make(map[string]string, len(fields))
	for key, value := range fields {
		var text string
		if err := json.Unmarshal(value, &text); err != nil {
			t.Fatalf("payload[%q] is not a string: %s", key, value)
		}
		payload[key] = text
	}
	return payload, files
}

func TestSlackDeliveredText(t *testing.T) {
	t.Parallel()
	ownWords := strings.Repeat("a", 2040)
	tests := []struct {
		name          string
		body          map[string]any
		wantSummary   string
		wantText      string
		wantTruncated bool
		forbidden     []string
	}{
		{
			name: "words only in an attachment",
			body: map[string]any{
				"team_id": "T01234567",
				"event": map[string]any{
					"type": "message", "subtype": "bot_message", "channel": "C01234567", "user": "U01234567",
					"bot_id": "B01234567", "username": "datadog", "text": "",
					"attachments": []any{map[string]any{
						"title":    "[Triggered] CPU load high",
						"text":     "host web-1 is at 97%",
						"fallback": "[Triggered] CPU load high",
					}},
				},
			},
			wantSummary: "slack bot message in C01234567 from datadog: [Triggered] CPU load high",
			wantText:    "[Triggered] CPU load high\nhost web-1 is at 97%",
		},
		{
			name: "an attachment's author name and subname",
			body: map[string]any{
				"team_id": "T01234567",
				"event": map[string]any{
					"type": "message", "channel": "C01234567", "user": "U01234567", "text": "",
					"attachments": []any{map[string]any{
						"author_name": "grafana", "author_subname": "alerting", "text": "p99 is 3.2s",
					}},
				},
			},
			wantSummary: "slack message in C01234567 from U01234567: grafana",
			wantText:    "grafana\nalerting\np99 is 3.2s",
		},
		{
			name: "a coloured attachment whose fallback copies its own block",
			body: map[string]any{
				"team_id": "T01234567",
				"event": map[string]any{
					"type": "message", "channel": "C01234567", "user": "U01234567", "text": "",
					"attachments": []any{map[string]any{
						"color":    "#d00",
						"fallback": "Deploy failed on web-1",
						"blocks": []any{map[string]any{
							"type": "section",
							"text": map[string]any{"type": "mrkdwn", "text": "Deploy failed on web-1"},
						}},
					}},
				},
			},
			wantSummary: "slack message in C01234567 from U01234567: Deploy failed on web-1",
			wantText:    "Deploy failed on web-1",
		},
		{
			name: "an attachment whose fallback says more than its block",
			body: map[string]any{
				"team_id": "T01234567",
				"event": map[string]any{
					"type": "message", "channel": "C01234567", "user": "U01234567", "text": "",
					"attachments": []any{map[string]any{
						"fallback": "PLAIN COPY",
						"blocks": []any{map[string]any{
							"type": "section",
							"text": map[string]any{"type": "mrkdwn", "text": "the real body"},
						}},
					}},
				},
			},
			wantSummary: "slack message in C01234567 from U01234567: the real body",
			wantText:    "the real body\nPLAIN COPY",
		},
		{
			name: "words only in a block",
			body: map[string]any{
				"team_id": "T01234567",
				"event": map[string]any{
					"type": "message", "channel": "C01234567", "user": "U01234567", "text": "",
					"blocks": []any{map[string]any{
						"type": "section",
						"text": map[string]any{"type": "mrkdwn", "text": "Deploy failed on web-1"},
					}},
				},
			},
			wantSummary: "slack message in C01234567 from U01234567: Deploy failed on web-1",
			wantText:    "Deploy failed on web-1",
		},
		{
			name: "a block kind the test invents",
			body: map[string]any{
				"team_id": "T01234567",
				"event": map[string]any{
					"type": "message", "channel": "C01234567", "user": "U01234567", "text": "",
					"blocks": []any{map[string]any{
						"type":     "quantum_panel_v2",
						"elements": []any{map[string]any{"type": "gizmo", "title": "Nightly job", "value": "job-42"}},
					}},
				},
			},
			wantSummary: "slack message in C01234567 from U01234567: Nightly job",
			wantText:    "Nightly job\njob-42",
		},
		{
			name: "own words and an attachment",
			body: map[string]any{
				"team_id": "T01234567",
				"event": map[string]any{
					"type": "message", "channel": "C01234567", "user": "U01234567", "text": "Deploy finished",
					"attachments": []any{map[string]any{"text": "web-1 ok", "fallback": "web-1 ok"}},
				},
			},
			wantSummary: "slack message in C01234567 from U01234567: Deploy finished",
			wantText:    "Deploy finished\nweb-1 ok",
		},
		{
			name: "a repeated piece",
			body: map[string]any{
				"team_id": "T01234567",
				"event": map[string]any{
					"type": "message", "channel": "C01234567", "user": "U01234567", "text": "",
					"attachments": []any{map[string]any{
						"title": "Build failed", "text": "Build failed", "fallback": "Build failed",
					}},
				},
			},
			wantSummary: "slack message in C01234567 from U01234567: Build failed",
			wantText:    "Build failed",
		},
		{
			name: "the message's own words echoed by a block and an attachment",
			body: map[string]any{
				"team_id": "T01234567",
				"event": map[string]any{
					"type": "message", "channel": "C01234567", "user": "U01234567", "text": "deploy failed",
					"blocks": []any{map[string]any{
						"type": "section",
						"text": map[string]any{"type": "mrkdwn", "text": "deploy failed"},
					}},
					"attachments": []any{map[string]any{"text": "deploy failed", "fallback": "deploy failed"}},
				},
			},
			wantSummary: "slack message in C01234567 from U01234567: deploy failed",
			wantText:    "deploy failed",
		},
		{
			name: "two attachments carrying the same status",
			body: map[string]any{
				"team_id": "T01234567",
				"event": map[string]any{
					"type": "message", "channel": "C01234567", "user": "U01234567", "text": "",
					"attachments": []any{
						map[string]any{"title": "web-1", "text": "ok"},
						map[string]any{"title": "web-2", "text": "ok"},
					},
				},
			},
			wantSummary: "slack message in C01234567 from U01234567: web-1",
			wantText:    "web-1\nok\nweb-2\nok",
		},
		{
			name: "four sibling sections saying the same thing",
			body: map[string]any{
				"team_id": "T01234567",
				"event": map[string]any{
					"type": "message", "channel": "C01234567", "user": "U01234567", "text": "",
					"blocks": []any{
						map[string]any{"type": "section", "text": map[string]any{"type": "mrkdwn", "text": "retry scheduled"}},
						map[string]any{"type": "section", "text": map[string]any{"type": "mrkdwn", "text": "retry scheduled"}},
						map[string]any{"type": "section", "text": map[string]any{"type": "mrkdwn", "text": "retry scheduled"}},
						map[string]any{"type": "section", "text": map[string]any{"type": "mrkdwn", "text": "retry scheduled"}},
					},
				},
			},
			wantSummary: "slack message in C01234567 from U01234567: retry scheduled",
			wantText:    "retry scheduled\nretry scheduled\nretry scheduled\nretry scheduled",
		},
		{
			name: "own words and the client's rich-text copy",
			body: map[string]any{
				"team_id": "T01234567",
				"event": map[string]any{
					"type": "message", "channel": "C01234567", "user": "U01234567", "text": "Deploy failed <@U1>",
					"blocks": []any{map[string]any{
						"type": "rich_text",
						"elements": []any{map[string]any{
							"type": "rich_text_section",
							"elements": []any{
								map[string]any{"type": "text", "text": "Deploy failed "},
								map[string]any{"type": "user", "user_id": "U1"},
							},
						}},
					}},
				},
			},
			wantSummary: "slack message in C01234567 from U01234567: Deploy failed <@U1>",
			wantText:    "Deploy failed <@U1>",
		},
		{
			name: "an author's escaped characters are delivered once",
			body: map[string]any{
				"team_id": "T01234567",
				"event": map[string]any{
					"type": "message", "channel": "C01234567", "user": "U01234567",
					"text": "<@U0LEGION> build &amp; deploy failed: p99 &gt; 500ms",
					"blocks": []any{map[string]any{
						"type": "rich_text",
						"elements": []any{map[string]any{
							"type": "rich_text_section",
							"elements": []any{
								map[string]any{"type": "user", "user_id": "U0LEGION"},
								map[string]any{"type": "text", "text": " build & deploy failed: p99 > 500ms"},
							},
						}},
					}},
				},
			},
			wantSummary: "slack message in C01234567 from U01234567: <@U0LEGION> build &amp; deploy failed: p99 &gt; 500ms",
			wantText:    "<@U0LEGION> build &amp; deploy failed: p99 &gt; 500ms",
		},
		{
			name: "a rich-text block on a message with no words of its own",
			body: map[string]any{
				"team_id": "T01234567",
				"event": map[string]any{
					"type": "message", "channel": "C01234567", "user": "U01234567", "text": "",
					"blocks": []any{map[string]any{
						"type": "rich_text",
						"elements": []any{map[string]any{
							"type":     "rich_text_section",
							"elements": []any{map[string]any{"type": "text", "text": "Deploy failed on web-1"}},
						}},
					}},
				},
			},
			wantSummary: "slack message in C01234567 from U01234567: Deploy failed on web-1",
			wantText:    "Deploy failed on web-1",
		},
		{
			name: "an app's rich-text words beside a short text of its own",
			body: map[string]any{
				"team_id": "T01234567",
				"event": map[string]any{
					"type": "message", "subtype": "bot_message", "channel": "C01234567",
					"bot_id": "B01234567", "username": "ci", "text": "Build failed",
					"blocks": []any{map[string]any{
						"type": "rich_text",
						"elements": []any{map[string]any{
							"type":     "rich_text_section",
							"elements": []any{map[string]any{"type": "text", "text": "FAIL TestFoo at line 42: want 3, got 4"}},
						}},
					}},
				},
			},
			wantSummary: "slack bot message in C01234567 from ci: Build failed",
			wantText:    "Build failed\nFAIL TestFoo at line 42: want 3, got 4",
		},
		{
			name: "an app's plain-text copy beside its rich-text formatting",
			body: map[string]any{
				"team_id": "T01234567",
				"event": map[string]any{
					"type": "message", "channel": "C01234567", "user": "U01234567",
					"text": "Build failed\nFAIL TestFoo at line 42",
					"blocks": []any{map[string]any{
						"type": "rich_text",
						"elements": []any{map[string]any{
							"type": "rich_text_section",
							"elements": []any{
								map[string]any{"type": "text", "text": "Build failed"},
								map[string]any{"type": "text", "text": "FAIL TestFoo at line 42"},
								map[string]any{"type": "text", "text": "see logs"},
							},
						}},
					}},
				},
			},
			wantSummary: "slack message in C01234567 from U01234567: Build failed",
			wantText:    "Build failed\nFAIL TestFoo at line 42\nsee logs",
		},
		{
			name: "a rich-text block nested in one already measured",
			body: map[string]any{
				"team_id": "T01234567",
				"event": map[string]any{
					"type": "message", "channel": "C01234567", "user": "U01234567",
					"text": "Build failed on web-1",
					"blocks": []any{map[string]any{
						"type": "rich_text",
						"elements": []any{
							map[string]any{
								"type":     "rich_text",
								"elements": []any{map[string]any{"type": "text", "text": "web-1"}},
							},
							map[string]any{
								"type":     "rich_text_section",
								"elements": []any{map[string]any{"type": "text", "text": "see logs"}},
							},
						},
					}},
				},
			},
			wantSummary: "slack message in C01234567 from U01234567: Build failed on web-1",
			wantText:    "Build failed on web-1\nweb-1\nsee logs",
		},
		{
			name: "an app's rich text beside a section block",
			body: map[string]any{
				"team_id": "T01234567",
				"event": map[string]any{
					"type": "message", "channel": "C01234567", "user": "U01234567", "text": "Build failed",
					"blocks": []any{
						map[string]any{
							"type": "section",
							"text": map[string]any{"type": "mrkdwn", "text": "pipeline 991"},
						},
						map[string]any{
							"type": "rich_text",
							"elements": []any{map[string]any{
								"type":     "rich_text_section",
								"elements": []any{map[string]any{"type": "text", "text": "FAIL TestFoo at line 42: want 3, got 4"}},
							}},
						},
					},
				},
			},
			wantSummary: "slack message in C01234567 from U01234567: Build failed",
			wantText:    "Build failed\npipeline 991\nFAIL TestFoo at line 42: want 3, got 4",
		},
		{
			name: "an app's rich text inside an attachment",
			body: map[string]any{
				"team_id": "T01234567",
				"event": map[string]any{
					"type": "message", "channel": "C01234567", "user": "U01234567", "text": "Nightly run",
					"attachments": []any{map[string]any{
						"blocks": []any{map[string]any{
							"type": "rich_text",
							"elements": []any{map[string]any{
								"type":     "rich_text_section",
								"elements": []any{map[string]any{"type": "text", "text": "3 suites failed"}},
							}},
						}},
					}},
				},
			},
			wantSummary: "slack message in C01234567 from U01234567: Nightly run",
			wantText:    "Nightly run\n3 suites failed",
		},
		{
			name: "a rich-text block behind own words that are only whitespace",
			body: map[string]any{
				"team_id": "T01234567",
				"event": map[string]any{
					"type": "message", "channel": "C01234567", "user": "U01234567", "text": "   ",
					"blocks": []any{map[string]any{
						"type": "rich_text",
						"elements": []any{map[string]any{
							"type":     "rich_text_section",
							"elements": []any{map[string]any{"type": "text", "text": "words behind whitespace"}},
						}},
					}},
				},
			},
			wantSummary: "slack message in C01234567 from U01234567: words behind whitespace",
			wantText:    "words behind whitespace",
		},
		{
			name: "a field value the words merely contain",
			body: map[string]any{
				"team_id": "T01234567",
				"event": map[string]any{
					"type": "message", "channel": "C01234567", "user": "U01234567", "text": "deploy to web-1 failed",
					"attachments": []any{map[string]any{"value": "web-1"}},
				},
			},
			wantSummary: "slack message in C01234567 from U01234567: deploy to web-1 failed",
			wantText:    "deploy to web-1 failed\nweb-1",
		},
		{
			name: "a piece that extends one already taken",
			body: map[string]any{
				"team_id": "T01234567",
				"event": map[string]any{
					"type": "message", "channel": "C01234567", "user": "U01234567", "text": "",
					"attachments": []any{map[string]any{"fallback": "CPU high"}},
					"blocks": []any{map[string]any{
						"type": "section",
						"text": map[string]any{"type": "plain_text", "text": "CPU high on host-a"},
					}},
				},
			},
			wantSummary: "slack message in C01234567 from U01234567: CPU high on host-a",
			wantText:    "CPU high on host-a\nCPU high",
		},
		{
			name: "an attachment's label and value fields",
			body: map[string]any{
				"team_id": "T01234567",
				"event": map[string]any{
					"type": "message", "channel": "C01234567", "user": "U01234567",
					"text": "<@U0LEG> page: incident 4213",
					"attachments": []any{map[string]any{
						"title": "Disk check",
						"fields": []any{
							map[string]any{"title": "Severity", "value": "1"},
							map[string]any{"title": "Hosts down", "value": "2"},
							map[string]any{"title": "Action", "value": "page oncall"},
						},
					}},
				},
			},
			wantSummary: "slack message in C01234567 from U01234567: <@U0LEG> page: incident 4213",
			wantText:    "<@U0LEG> page: incident 4213\nDisk check\nSeverity\n1\nHosts down\n2\nAction\npage oncall",
		},
		{
			name: "two fields sharing a value keep their labels",
			body: map[string]any{
				"team_id": "T01234567",
				"event": map[string]any{
					"type": "message", "channel": "C01234567", "user": "U01234567", "text": "Deploy failed",
					"attachments": []any{map[string]any{
						"fields": []any{
							map[string]any{"title": "Primary", "value": "oncall-a"},
							map[string]any{"title": "Secondary", "value": "oncall-a"},
							map[string]any{"title": "Escalation", "value": "oncall-b"},
						},
					}},
				},
			},
			wantSummary: "slack message in C01234567 from U01234567: Deploy failed",
			wantText:    "Deploy failed\nPrimary\noncall-a\nSecondary\noncall-a\nEscalation\noncall-b",
		},
		{
			name: "a section's own text before its fields",
			body: map[string]any{
				"team_id": "T01234567",
				"event": map[string]any{
					"type": "message", "channel": "C01234567", "user": "U01234567", "text": "",
					"blocks": []any{map[string]any{
						"type": "section",
						"text": map[string]any{"type": "mrkdwn", "text": "*p99* is 3.2s"},
						"fields": []any{
							map[string]any{"type": "mrkdwn", "text": "*Service*"},
							map[string]any{"type": "mrkdwn", "text": "api"},
						},
					}},
				},
			},
			wantSummary: "slack message in C01234567 from U01234567: *p99* is 3.2s",
			wantText:    "*p99* is 3.2s\n*Service*\napi",
		},
		{
			name: "a CI alert whose counts repeat",
			body: map[string]any{
				"team_id": "T01234567",
				"event": map[string]any{
					"type": "message", "channel": "C01234567", "user": "U01234567", "text": "",
					"blocks": []any{map[string]any{
						"type": "section",
						"fields": []any{
							map[string]any{"type": "mrkdwn", "text": "*Passed*"},
							map[string]any{"type": "mrkdwn", "text": "3"},
							map[string]any{"type": "mrkdwn", "text": "*Failed*"},
							map[string]any{"type": "mrkdwn", "text": "0"},
							map[string]any{"type": "mrkdwn", "text": "*Skipped*"},
							map[string]any{"type": "mrkdwn", "text": "0"},
						},
					}},
				},
			},
			wantSummary: "slack message in C01234567 from U01234567: *Passed*",
			wantText:    "*Passed*\n3\n*Failed*\n0\n*Skipped*\n0",
		},
		{
			name: "a section's fields with two equal values",
			body: map[string]any{
				"team_id": "T01234567",
				"event": map[string]any{
					"type": "message", "channel": "C01234567", "user": "U01234567", "text": "",
					"blocks": []any{map[string]any{
						"type": "section",
						"fields": []any{
							map[string]any{"type": "mrkdwn", "text": "*Primary*"},
							map[string]any{"type": "mrkdwn", "text": "oncall-a"},
							map[string]any{"type": "mrkdwn", "text": "*Secondary*"},
							map[string]any{"type": "mrkdwn", "text": "oncall-a"},
							map[string]any{"type": "mrkdwn", "text": "*Escalation*"},
							map[string]any{"type": "mrkdwn", "text": "oncall-b"},
						},
					}},
				},
			},
			wantSummary: "slack message in C01234567 from U01234567: *Primary*",
			wantText:    "*Primary*\noncall-a\n*Secondary*\noncall-a\n*Escalation*\noncall-b",
		},
		{
			name: "a button's label before its hidden value",
			body: map[string]any{
				"team_id": "T01234567",
				"event": map[string]any{
					"type": "message", "channel": "C01234567", "user": "U01234567", "text": "",
					"blocks": []any{map[string]any{
						"type": "actions",
						"elements": []any{map[string]any{
							"type":  "button",
							"text":  map[string]any{"type": "plain_text", "text": "Acknowledge"},
							"value": "ack:alert-77",
						}},
					}},
				},
			},
			wantSummary: "slack message in C01234567 from U01234567: Acknowledge",
			wantText:    "Acknowledge\nack:alert-77",
		},
		{
			name: "an image block's alt text",
			body: map[string]any{
				"team_id": "T01234567",
				"event": map[string]any{
					"type": "message", "channel": "C01234567", "user": "U01234567", "text": "",
					"blocks": []any{map[string]any{
						"type": "image", "image_url": "https://g/x.png",
						"alt_text": "CPU chart: 97% for 10 minutes",
					}},
				},
			},
			wantSummary: "slack message in C01234567 from U01234567: CPU chart: 97% for 10 minutes",
			wantText:    "CPU chart: 97% for 10 minutes",
		},
		{
			name: "an edited message",
			body: map[string]any{
				"team_id": "T01234567",
				"event": map[string]any{
					"type": "message", "subtype": "message_changed", "channel": "C01234567", "user": "U01234567",
					"previous_message": map[string]any{
						"text":        "old words",
						"attachments": []any{map[string]any{"text": "old attachment"}},
					},
					"message": map[string]any{
						"text": "", "ts": "456.789", "user": "U01234567",
						"attachments": []any{map[string]any{"text": "new attachment words"}},
					},
				},
			},
			wantSummary: "slack message edited in C01234567 by U01234567 at 456.789: new attachment words",
			wantText:    "new attachment words",
			forbidden:   []string{"old words", "old attachment"},
		},
		{
			name: "an edited message whose new message has no attachments",
			body: map[string]any{
				"team_id": "T01234567",
				"event": map[string]any{
					"type": "message", "subtype": "message_changed", "channel": "C01234567", "user": "U01234567",
					"message":     map[string]any{"text": "", "ts": "456.789", "user": "U01234567"},
					"attachments": []any{map[string]any{"text": "event attachment words"}},
				},
			},
			wantSummary: "slack message edited in C01234567 by U01234567 at 456.789: event attachment words",
			wantText:    "event attachment words",
		},
		{
			name: "own words that are only whitespace",
			body: map[string]any{
				"team_id": "T01234567",
				"event": map[string]any{
					"type": "message", "channel": "C01234567", "user": "U01234567", "text": "   ",
					"attachments": []any{map[string]any{"text": "the words"}},
				},
			},
			wantSummary: "slack message in C01234567 from U01234567: the words",
			wantText:    "the words",
		},
		{
			name: "shapes that carry nothing: a list that is not a list",
			body: map[string]any{
				"team_id": "T01234567",
				"event": map[string]any{
					"type": "message", "channel": "C01234567", "user": "U01234567", "text": "",
					"attachments": "x",
					"blocks":      map[string]any{},
				},
			},
			wantSummary: "slack message in C01234567 from U01234567: ",
		},
		{
			name: "shapes that carry nothing: values that are not strings",
			body: map[string]any{
				"team_id": "T01234567",
				"event": map[string]any{
					"type": "message", "channel": "C01234567", "user": "U01234567", "text": "",
					"attachments": []any{map[string]any{"text": 42, "title": nil, "fallback": true}},
				},
			},
			wantSummary: "slack message in C01234567 from U01234567: ",
		},
		{
			name: "shapes that carry nothing: a loose string in an array",
			body: map[string]any{
				"team_id": "T01234567",
				"event": map[string]any{
					"type": "message", "channel": "C01234567", "user": "U01234567", "text": "",
					"blocks": []any{map[string]any{
						"type":     "x",
						"elements": []any{"loose string", map[string]any{"text": "taken"}},
					}},
				},
			},
			wantSummary: "slack message in C01234567 from U01234567: taken",
			wantText:    "taken",
		},
		{
			name: "the 2,048-rune cut",
			body: map[string]any{
				"team_id": "T01234567",
				"event": map[string]any{
					"type": "message", "channel": "C01234567", "user": "U01234567", "text": ownWords,
					"attachments": []any{map[string]any{"text": strings.Repeat("b", 100)}},
				},
			},
			wantSummary:   "slack message in C01234567 from U01234567: " + strings.Repeat("a", 100) + "…",
			wantText:      ownWords + "\n" + strings.Repeat("b", 7),
			wantTruncated: true,
		},
		{
			name: "exactly 2,048 runes, nothing dropped",
			body: map[string]any{
				"team_id": "T01234567",
				"event": map[string]any{
					"type": "message", "channel": "C01234567", "user": "U01234567", "text": ownWords,
					"attachments": []any{map[string]any{"text": strings.Repeat("b", 7)}},
				},
			},
			wantSummary: "slack message in C01234567 from U01234567: " + strings.Repeat("a", 100) + "…",
			wantText:    ownWords + "\n" + strings.Repeat("b", 7),
		},
		{
			name: "nothing to deliver",
			body: map[string]any{
				"team_id": "T01234567",
				"event": map[string]any{
					"type": "message", "channel": "C01234567", "user": "U01234567", "text": "",
					"files": []any{map[string]any{"title": "design", "filetype": "pdf"}},
				},
			},
			wantSummary: "slack message in C01234567 from U01234567:  (1 file(s): design)",
		},
		{
			name: "a deleted message",
			body: map[string]any{
				"team_id": "T01234567",
				"event": map[string]any{
					"type": "message", "subtype": "message_deleted", "channel": "C01234567", "user": "U01234567",
					"deleted_ts":  "456.789",
					"attachments": []any{map[string]any{"text": "words that must not be delivered"}},
				},
			},
			wantSummary: "slack message deleted in C01234567: 456.789",
			forbidden:   []string{"words that must not be delivered"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			envelope := SlackEnvelope(SlackEnvelopeInput{Body: tt.body, EventID: "event", TraceID: "trace"})
			if envelope.PayloadSummary != tt.wantSummary {
				t.Fatalf("summary = %q, want %q", envelope.PayloadSummary, tt.wantSummary)
			}
			payload := decodePayload(t, envelope.Payload)
			text, hasText := payload["text"]
			if text != tt.wantText || hasText != (tt.wantText != "") {
				t.Fatalf(
					"payload[\"text\"] = %q (present %t), want %q (present %t)",
					text, hasText, tt.wantText, tt.wantText != "",
				)
			}
			truncated, hasTruncated := payload["body_truncated"]
			switch {
			case tt.wantTruncated && truncated != "true":
				t.Fatalf("payload[\"body_truncated\"] = %q, want \"true\"", truncated)
			case !tt.wantTruncated && hasTruncated:
				t.Fatalf("payload unexpectedly contains body_truncated: %q", truncated)
			}
			for _, piece := range tt.forbidden {
				if strings.Contains(envelope.Payload, piece) {
					t.Fatalf("payload %q must not carry %q", envelope.Payload, piece)
				}
			}
		})
	}
}

func TestGithubSummaryUsesFullNameFallback(t *testing.T) {
	t.Parallel()
	got := githubSummary("issues", map[string]any{
		"action":     "opened",
		"repository": map[string]any{"full_name": "example-org/example-repo"},
		"issue":      map[string]any{"number": 9, "title": "Fallback"},
	})
	const want = "issue opened: example-org/example-repo#9 Fallback"
	if got != want {
		t.Fatalf("summary = %q, want %q", got, want)
	}
}

func TestGithubPayloadUsesRepositoryPartsFallback(t *testing.T) {
	t.Parallel()
	payload := decodePayload(t, GithubEnvelope(GithubEnvelopeInput{
		Event: "issues",
		Body: map[string]any{
			"action":     "opened",
			"repository": map[string]any{"name": "example-repo", "owner": map[string]any{"login": "example-org"}},
			"issue":      map[string]any{"number": 10},
		},
	}).Payload)
	if got, want := payload["repo"], "example-org/example-repo"; got != want {
		t.Fatalf("repo = %q, want %q", got, want)
	}
}
func TestOneLineSummarySkipsLeadingBlankLinesAndCapsRunes(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("界", 161)
	if got := OneLineSummary("\n \r\n  first useful line\nsecond line"); got != "first useful line" {
		t.Fatalf("summary = %q", got)
	}
	if got := OneLineSummary(long); got != strings.Repeat("界", 159)+"…" {
		t.Fatalf("rune-safe summary = %q", got)
	}
}

func TestGitHubPullEnvelopeCarriesEachObservedProviderID(t *testing.T) {
	t.Parallel()
	base := map[string]any{"id": json.Number("31"), "full_name": "acme/widgets"}
	pull := map[string]any{"id": json.Number("618"), "number": 7, "base": map[string]any{"repo": base}}
	body := map[string]any{"action": "closed", "repository": base, "pull_request": pull}
	proof := decodePayload(t, githubPayload("pull_request", body))
	if proof["pull_repository_id"] != "31" || proof["pull_request_id"] != "618" {
		t.Fatalf("pull identity = (%q, %q), want (31, 618)", proof["pull_repository_id"], proof["pull_request_id"])
	}
	delete(pull, "id")
	partial := decodePayload(t, githubPayload("pull_request", body))
	if partial["pull_repository_id"] != "31" || partial["pull_request_id"] != "" {
		t.Fatalf("repository-only observation = (%q, %q), want (31, absent)", partial["pull_repository_id"], partial["pull_request_id"])
	}
	pull["id"] = json.Number("618")
	delete(base, "id")
	partial = decodePayload(t, githubPayload("pull_request", body))
	if partial["pull_repository_id"] != "" || partial["pull_request_id"] != "618" {
		t.Fatalf("pull-only observation = (%q, %q), want (absent, 618)", partial["pull_repository_id"], partial["pull_request_id"])
	}
}

func TestGithubPayloadCarriesTheMergeWindowsFields(t *testing.T) {
	t.Parallel()
	repo := map[string]any{"full_name": "acme/widgets", "name": "widgets", "owner": map[string]any{"login": "acme"}}
	pull := map[string]any{"number": 7, "draft": true, "stack": map[string]any{"number": 3, "position": 2, "size": 2, "base": map[string]any{"ref": "main"}}}
	p := decodePayload(t, githubPayload("pull_request", map[string]any{"action": "synchronize", "repository": repo, "pull_request": pull}))
	for k, want := range map[string]string{"draft": "true", "stack_read": "true", "stack_number": "3", "stack_base_ref": "main", "stack_position": "2", "stack_size": "2"} {
		if p[k] != want {
			t.Errorf("a stacked pull request's %s = %q, want %q", k, p[k], want)
		}
	}
	delete(pull, "stack")
	pull["draft"] = false
	p = decodePayload(t, githubPayload("pull_request", map[string]any{"action": "synchronize", "repository": repo, "pull_request": pull}))
	for _, k := range []string{"stack_number", "stack_base_ref", "stack_position", "stack_size"} {
		if _, ok := p[k]; ok {
			t.Errorf("a pull request in no stack carries %s = %q, want none", k, p[k])
		}
	}
	if p["stack_read"] != "true" || p["draft"] != "false" {
		t.Errorf("a pull request in no stack: stack_read %q, draft %q; want true and false", p["stack_read"], p["draft"])
	}
	group := map[string]any{"head_sha": "group", "head_ref": "refs/heads/gh-readonly-queue/main/pr-7", "base_sha": "base", "base_ref": "refs/heads/main"}
	for _, tc := range []struct{ action, reason string }{{"checks_requested", ""}, {"destroyed", "dequeued"}} {
		action := tc.action
		body := map[string]any{"action": action, "repository": repo, "merge_group": group}
		if tc.reason != "" {
			body["reason"] = tc.reason
		}
		envelopes := GithubEnvelopes(GithubEnvelopeInput{Event: "merge_group", Body: body}, "@legion")
		if len(envelopes) != 1 || envelopes[0].Topic != "notifications.github.acme.widgets.merge_group" {
			t.Fatalf("a merge group %s published %+v, want one envelope on notifications.github.acme.widgets.merge_group", action, envelopes)
		}
		p = decodePayload(t, envelopes[0].Payload)
		for k, want := range map[string]string{"kind": "merge_group", "action": action, "repo": "acme/widgets", "head_sha": "group", "head_ref": group["head_ref"].(string), "base_sha": "base", "base_ref": "refs/heads/main"} {
			if p[k] != want {
				t.Errorf("a merge group %s's %s = %q, want %q", action, k, p[k], want)
			}
		}
		if reason, ok := p["reason"]; tc.reason == "" && ok {
			t.Errorf("a merge group %s carries reason %q, want none", action, reason)
		} else if reason != tc.reason {
			t.Errorf("a merge group %s's reason = %q, want %q", action, reason, tc.reason)
		}
	}
	if envelopes := GithubEnvelopes(GithubEnvelopeInput{Event: "merge_group", Body: map[string]any{"repository": repo, "merge_group": group}}, "@legion"); len(envelopes) != 0 {
		t.Fatalf("a merge group with no action published %+v, want nothing", envelopes)
	}
}

func TestAPullRequestThatLeftTheMergeQueueCarriesGitHubsReason(t *testing.T) {
	t.Parallel()
	reasonOf := func(t *testing.T, body map[string]any) (string, bool) {
		t.Helper()
		envelopes := GithubEnvelopes(GithubEnvelopeInput{Event: "pull_request", Body: body}, "@legion")
		if len(envelopes) != 1 || envelopes[0].Topic != "notifications.github.example-org.example-repo.pr.42" {
			t.Fatalf("a %v pull request published %+v, want one envelope on notifications.github.example-org.example-repo.pr.42", body["action"], envelopes)
		}
		p := decodePayload(t, envelopes[0].Payload)
		if p["kind"] != "pr" || p["action"] != body["action"] {
			t.Fatalf("a %v pull request's kind %q, action %q; want pr and %v", body["action"], p["kind"], p["action"], body["action"])
		}
		reason, ok := p["reason"]
		return reason, ok
	}
	long := strings.Repeat("界", maxEnvelopeTextRunes+1)
	body := githubFixture(t, "pull-request-dequeued")
	body["reason"] = long
	if reason, _ := reasonOf(t, body); reason != strings.Repeat("界", maxEnvelopeTextRunes)+"…" {
		t.Errorf("a reason of %d runes is published as %d runes, want the %d-rune cap and its ellipsis",
			maxEnvelopeTextRunes+1, utf8.RuneCountInString(reason), maxEnvelopeTextRunes)
	}
	autoMerge := githubFixture(t, "pull-request-dequeued")
	autoMerge["action"], autoMerge["reason"] = "auto_merge_disabled", "the reason auto-merge stopped"
	if reason, _ := reasonOf(t, autoMerge); reason != "the reason auto-merge stopped" {
		t.Errorf("an auto_merge_disabled's reason = %q, want the payload's", reason)
	}
	for name, change := range map[string]func(map[string]any){
		"no reason":    func(body map[string]any) { delete(body, "reason") },
		"a null one":   func(body map[string]any) { body["reason"] = nil },
		"an empty one": func(body map[string]any) { body["reason"] = "" },
		"a number":     func(body map[string]any) { body["reason"] = float64(42) },
		"an object":    func(body map[string]any) { body["reason"] = map[string]any{"code": "MERGE"} },
	} {
		body := githubFixture(t, "pull-request-dequeued")
		change(body)
		if reason, ok := reasonOf(t, body); ok {
			t.Errorf("a dequeued with %s carries reason %q, want no key", name, reason)
		}
	}
}
