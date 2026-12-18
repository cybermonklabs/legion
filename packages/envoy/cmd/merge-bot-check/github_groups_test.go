package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestGithubGroupsFromFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []fixtureCase{
		{"all-merge", 0, ""},
		{"last-entry-6m", 1, "6m0s from the last entry"},
		{"untimed-entry", 3, "#10 has an AddedToMergeQueueEvent with no time"},
		{"ruleset-disabled", 3, "enforcement is disabled, not active"},
		{"ruleset-no-enforcement", 3, "records no enforcement"},
		{"ruleset-evaluate", 3, "enforcement is evaluate, not active"},
		{"one-left-out", 1, "#10"},
		{"control-nothing-merged", 0, ""},
		{"control-one-merged", 1, "#1"},
		{"no-pr-title", 1, "pr-title"},
		{"groups-with-nine-earlier-results-absent", 3, "earlier"},
		{"groups-with-no-merge-queue-settings", 3, "merge queue"},
		{"missing-earlier-groups", 3, "earlier"},
		{"wrong-grouping-strategy", 1, "HEADGREEN"},
		{"missing-enqueue-identity", 3, "enqueue App"},
		{"wrong-enqueue-app", 3, "#10"},
		{"wrong-enqueue-check-head", 3, "#10"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkFixture(t, "github-groups", tc)
		})
	}
}

func TestGithubGroupsRequiresEveryQueueSetting(t *testing.T) {
	t.Parallel()
	for _, field := range []string{
		"max_entries_to_build", "max_entries_to_merge", "grouping_strategy",
		"merge_method", "min_entries_to_merge", "min_entries_to_merge_wait_minutes",
		"check_response_timeout_minutes",
	} {
		t.Run(field, func(t *testing.T) {
			t.Parallel()
			data := readFixture[map[string]any](t, "github-groups", "all-merge")
			for _, raw := range data["ruleset"].(map[string]any)["rules"].([]any) {
				rule := raw.(map[string]any)
				if rule["type"] == "merge_queue" {
					delete(rule["parameters"].(map[string]any), field)
				}
			}
			path := filepath.Join(t.TempDir(), "missing-setting.json")
			b, err := json.Marshal(data)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, b, 0600); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"github-groups", "--from-file", path}, &stdout, &stderr)
			if code != 3 || !strings.Contains(stderr.String(), field) || strings.Contains(stdout.String(), "PASS") {
				t.Fatalf("exit=%d stdout=%s stderr=%s", code, &stdout, &stderr)
			}
		})
	}
}

func TestGithubGroupsRecordingPreservesQueueSettings(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "record.json")
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"github-groups", "--from-file", "testdata/github-groups/all-merge.json", "--record", path}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit=%d stderr=%s", code, &stderr)
	}
	before := readFixture[map[string]any](t, "github-groups", "all-merge")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var after map[string]any
	if err := json.Unmarshal(b, &after); err != nil {
		t.Fatal(err)
	}
	queueSettings := func(data map[string]any) map[string]any {
		for _, raw := range data["ruleset"].(map[string]any)["rules"].([]any) {
			rule := raw.(map[string]any)
			if rule["type"] == "merge_queue" {
				return rule["parameters"].(map[string]any)
			}
		}
		t.Fatal("record has no merge queue rule")
		return nil
	}
	got := queueSettings(after)
	for field, want := range queueSettings(before) {
		if !reflect.DeepEqual(got[field], want) {
			t.Errorf("recorded %s=%v, want %v", field, got[field], want)
		}
	}
}

func TestGithubGroupsRequiresDistinctEarlierPrefixes(t *testing.T) {
	t.Parallel()
	data := readFixture[githubGroupsRecord](t, "github-groups", "all-merge")
	data.Groups[1] = data.Groups[0]
	out := checkGithubGroups(&data, options{})
	if len(out.unknown) == 0 {
		t.Fatalf("duplicated first prefix concealed the missing second prefix: %+v", out)
	}
}

func TestGithubGroupsControlRequiresRecordedEmptyQueue(t *testing.T) {
	for _, tc := range []struct {
		name  string
		queue any
		code  int
	}{
		{"unreadable", nil, 3},
		{"entry still queued", []int{3}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := readFixture[map[string]any](t, "github-groups", "control-nothing-merged")
			data["final_queue"] = tc.queue
			path := filepath.Join(t.TempDir(), "control.json")
			b, err := json.Marshal(data)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, b, 0600); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"github-groups", "--from-file", path, "--last-group-differs"}, &stdout, &stderr)
			if code != tc.code || !strings.Contains(stdout.String()+stderr.String(), "queue") {
				t.Fatalf("exit=%d, want %d and queue evidence: stdout=%s stderr=%s", code, tc.code, &stdout, &stderr)
			}
		})
	}
}
