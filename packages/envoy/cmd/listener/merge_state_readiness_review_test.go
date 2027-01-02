package main

import (
	"testing"
)

func TestMergeStateNotReadyKeepsWebhooksServing(t *testing.T) {
	t.Parallel()
	gate := &mergeStateReadiness{}
	for _, tc := range []struct {
		name, event, action, ref string
	}{
		{"comment", "issue_comment", "created", ""},
		{"label", "pull_request", "labeled", ""},
		{"title edit", "pull_request", "edited", ""},
		{"tag push", "push", "", "refs/tags/v1"},
		{"head push", "pull_request", "synchronize", ""},
		{"base push", "push", "", "refs/heads/main"},
		{"close", "pull_request", "closed", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := map[string]any{"action": tc.action, "ref": tc.ref, "repository": map[string]any{"owner": map[string]any{"login": "acme"}, "name": "widgets"}, "pull_request": map[string]any{"state": "open", "number": float64(7)}}
			err := gate.Observe(t.Context(), tc.event, body)
			if err != nil {
				t.Fatalf("webhook while the merge-state store is opening: %v", err)
			}
		})
	}
}
