package intake

//ci:reads packages/contracts/fixtures/checks-progress/* progressFixture reads failure-beside-running.json

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// progressSubject is the subject of every progress payload below: sjawhar/legion#42's progress.
const progressSubject = "notifications.github.sjawhar.legion.pr.42.checks-progress"

// progressFixture is the payload of packages/contracts/fixtures/checks-progress/failure-beside-running.json,
// the one Envoy's listener publishes for a head whose unit failed while lint still runs.
func progressFixture(t *testing.T) map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "checks-progress", "failure-beside-running.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Topic   string         `json:"topic"`
		Payload map[string]any `json:"payload"`
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if fixture.Topic != progressSubject {
		t.Fatalf("the fixture's topic is %q, want %q", fixture.Topic, progressSubject)
	}
	return fixture.Payload
}

// decodeProgress decodes payload on subject as the consumer does, through its Envoy envelope.
func decodeProgress(t *testing.T, subject string, payload map[string]any) decodedMessage {
	t.Helper()
	text, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := decodeMessage(subject, "CAPTURE", capturedRepositories, envelopeJSON(t, "checks-progress", "github", string(text)))
	if err != nil {
		t.Fatalf("decode the progress: %v", err)
	}
	return decoded
}

// The listener's checks_progress payload decodes to a progress fact naming each check run's newest
// observation and each commit status, with the listener's own word for whether it failed: no
// settlement, which the daemon would read as the head's whole result.
func TestAChecksProgressPayloadDecodesToProgressAndNoSettlement(t *testing.T) {
	t.Parallel()
	decoded := decodeProgress(t, progressSubject, progressFixture(t))
	progress, ok := decoded.Fact.(PullRequestChecksProgress)
	if !ok {
		t.Fatalf("the progress decoded to %#v, want PullRequestChecksProgress", decoded.Fact)
	}
	want := PullRequestChecksProgress{Repo: "sjawhar/legion", Number: 42, HeadSHA: statusesHead,
		Snapshot: "0f8e6c1b5d7a4e3f2a1b0c9d8e7f6a5b4c3d2e1f0a9b8c7d6e5f4a3b2c1d0e9f",
		Checks: []ProgressCheck{
			{Name: "lint", ID: 74, Status: "in_progress", ObservedAt: time.Date(2026, 11, 29, 20, 59, 0, 0, time.UTC),
				URL: "https://github.com/sjawhar/legion/runs/74"},
			{Name: "unit", ID: 73, Status: "completed", Conclusion: "failure", ObservedAt: time.Date(2026, 11, 29, 21, 0, 0, 0, time.UTC),
				URL: "https://github.com/sjawhar/legion/runs/73", Failed: true},
		},
		Statuses: []ProgressStatus{{Context: "ci/legacy", State: "error", CreatedAt: time.Date(2026, 11, 29, 20, 58, 0, 0, time.UTC), ObservedAt: 1796000400000, Failed: true}},
	}
	if !reflect.DeepEqual(progress, want) || len(decoded.Unread) != 0 {
		t.Fatalf("progress = %+v, unread %q; want %+v", progress, decoded.Unread, want)
	}
}

func TestEarlierProgressWithoutStatusOrderStillDecodes(t *testing.T) {
	t.Parallel()
	payload := progressFixture(t)
	for _, entry := range payload["statuses"].([]any) {
		delete(entry.(map[string]any), "observed_at")
	}
	decoded := decodeProgress(t, progressSubject, payload)
	progress, ok := decoded.Fact.(PullRequestChecksProgress)
	if !ok || len(progress.Statuses) != 1 || progress.Statuses[0].ObservedAt != 0 {
		t.Fatalf("legacy progress = %#v, want one status with absent order", decoded.Fact)
	}
}

// A progress payload is refused, and named, where it does not say what the daemon judges it by: a
// subject of another pull request or kind, a version the daemon does not know, no head, a run with
// no name, a status with no context. A refusal leaves no fact rather than a partial one.
func TestAChecksProgressPayloadThatSaysTooLittleIsNoFact(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		subject string
		edit    func(map[string]any)
		reason  string
	}{
		{"another pull request's subject", "notifications.github.sjawhar.legion.pr.43.checks-progress", func(map[string]any) {}, "subject"},
		{"the settlement's subject", "notifications.github.sjawhar.legion.pr.42.checks", func(map[string]any) {}, "subject"},
		{"a later version", progressSubject, func(p map[string]any) { p["version"] = 2 }, "version"},
		{"no head", progressSubject, func(p map[string]any) { delete(p, "sha") }, "sha"},
		{"a run with no name", progressSubject, func(p map[string]any) {
			p["check_runs"] = []any{map[string]any{"id": 9, "status": "completed", "conclusion": "failure", "failed": true}}
		}, "check_runs"},
		{"a status with no context", progressSubject, func(p map[string]any) {
			p["statuses"] = []any{map[string]any{"state": "failure", "created_at": "2026-11-29T20:58:00Z", "failed": true}}
		}, "statuses"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			payload := progressFixture(t)
			tc.edit(payload)
			decoded := decodeProgress(t, tc.subject, payload)
			if decoded.Fact != nil || !strings.Contains(strings.Join(decoded.Unread, "; "), tc.reason) {
				t.Fatalf("decoded %#v, unread %q; want no fact and a note naming %s", decoded.Fact, decoded.Unread, tc.reason)
			}
		})
	}
}
