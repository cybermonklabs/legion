package judge

import (
	"net/http"
	"slices"
	"strings"
	"testing"
)

// These sanitized maps retain the recorded API member names and JSON types.
// They contain no captured body, deployment identity, token or private text.
func approvedSpecFixture(d *dispatchStandIn, state string) {
	const artifact = "11111111-2222-4333-a444-555555555555"
	approval := map[string]any{"state": state, "latest_version": 10}
	if state == "approved" || state == "stale" {
		approval["version"], approval["kind"] = 9, "person"
		approval["by"] = map[string]any{"kind": "user", "id": testApprover, "proven": true}
		approval["at"], approval["seq"], approval["ask_id"] = "2026-01-01T00:00:00Z", 42, testAsk
		approval["content_sha256"], approval["content_sha256_source"] = "fixture-hash", "insert"
		if state == "approved" {
			approval["latest_version"] = 9
		}
	}
	author := map[string]any{"kind": "agent", "id": "fixture-author", "origin": map[string]any{"host": "example-host", "machine": "fixture-machine", "cwd": "/example/work", "session_title": "fixture session"}}
	d.issue["primary_artifact_id"] = artifact
	d.issue["artifacts"] = []any{
		map[string]any{"id": "another-document", "approval": map[string]any{"state": "approved", "version": 1, "by": map[string]any{"kind": "user", "id": "other@example.com"}}},
		map[string]any{"id": artifact, "issue_key": testIssue, "project": "EXAMPLE", "session_id": nil, "ref_key": "spec", "slug": "spec", "name": "spec.md", "kind": "doc", "primary": true, "role": "spec",
			"created_by": author, "created_at": "2026-01-01T00:00:00Z", "versions": []any{map[string]any{"number": 9, "named": true, "summary": nil, "authors": []any{author}, "created_at": "2026-01-01T00:00:00Z", "size": 100}}, "approval": approval},
	}
	d.spec = map[string]any{"markdown": "## Summary\n\nNew unapproved draft.", "version": 10, "token": "sha256:fixture-draft"}
	d.versionStatus = http.StatusOK
	d.version = map[string]any{"markdown": "## Summary\n\nApproved work uses this key.\n\n## Requirements\n\nRead the release report.", "number": 9, "named": true, "summary": "approved version", "authors": []any{author}, "created_at": "2026-01-01T00:00:00Z", "size": 100, "sha256": "fixture-hash"}
}

func TestAnApprovedSpecIsEvidenceUnderGuidance(t *testing.T) {
	for _, state := range []string{"approved", "stale", "draft", "failed-read", "version-mismatch"} {
		t.Run(state, func(t *testing.T) {
			dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "the guidance admits the evidenced work")), newRequests()
			fixtureState := state
			if state == "failed-read" || state == "version-mismatch" {
				fixtureState = "stale"
			}
			approvedSpecFixture(dispatch, fixtureState)
			if state == "failed-read" {
				dispatch.versionStatus = http.StatusServiceUnavailable
			}
			if state == "version-mismatch" {
				dispatch.version["number"] = 10
			}
			opts := testOptions(t, dispatch, model, machine)
			const guidance = "grant when the recorded approved spec names this work; a newer draft is not approval"
			opts.Policy = judgedPolicy(t, guidance)
			New(t.Context(), opts).run(t.Context(), pending())
			failed := state == "failed-read" || state == "version-mismatch"
			if failed {
				if model.asked() != 0 || machine.state != "pending" || savedKey(t, machine, testSecret).Controller != "person" || machine.handovers != 1 {
					t.Fatal("failed required approved-version read reached the model or became a refusal")
				}
				return
			}
			data := model.data(t)
			if len(data.Keys) != 1 || data.Keys[0].Guidance != guidance || data.Issue == nil || !strings.Contains(data.Issue.Spec, "New unapproved draft") {
				t.Fatalf("guidance or live draft lost: %+v", data)
			}
			if state == "draft" {
				if data.Issue.Approval != nil {
					t.Fatalf("absent approval was inferred: %+v", data.Issue.Approval)
				}
			} else {
				a := data.Issue.Approval
				if a == nil || a.Status != state || a.Version != 9 || a.Author != testApprover || a.AuthorKind != "user" || !strings.Contains(a.Text, "Approved work uses this key") || strings.Contains(a.Text, "New unapproved draft") {
					t.Fatalf("approved evidence = %+v", a)
				}
				wantLatest := 10
				if state == "approved" {
					wantLatest = 9
				}
				if a.LatestVersion != wantLatest {
					t.Fatalf("latest version = %+v", a)
				}
			}
			var paths []string
			for _, call := range dispatch.got() {
				paths = append(paths, call.path)
			}
			versionPath := "/api/v1/artifacts/11111111-2222-4333-a444-555555555555/versions/9"
			if slices.Contains(paths, versionPath) != (state != "draft") {
				t.Fatalf("version-pinned reads = %v", paths)
			}
		})
	}
}
