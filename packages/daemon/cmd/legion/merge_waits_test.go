package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
)

func TestMergeWaitsIncludesEachTaskAndPreservesLegacyIssueWait(t *testing.T) {
	t.Parallel()
	stamp := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	waitA := &api.MergeWaitView{WaitsOn: "aaaaaaa1", MergeState: "blocked", HeadUpdatedAt: &stamp}
	waitZ := &api.MergeWaitView{WaitsOn: "zzzzzzz2", MergeState: "behind", HeadUpdatedAt: &stamp}
	pullA := &api.PullRequestView{Repo: "acme/widgets", Number: 41, Head: "aaaaaaa1"}
	pullZ := &api.PullRequestView{Repo: "acme/widgets", Number: 42, Head: "zzzzzzz2"}
	legacyWait := &api.MergeWaitView{WaitsOn: "legacy", MergeState: "blocked"}
	legacyPull := &api.PullRequestView{Repo: "acme/widgets", Number: 99, Head: "legacy"}
	for _, tc := range []struct {
		name      string
		lastState string
		lastWait  *api.MergeWaitView
		issueWait *api.MergeWaitView
		wantHeads []string
		wantPRs   []int
	}{
		{"both tasks wait", "running", waitZ, waitZ, []string{"aaaaaaa1", "zzzzzzz2", "legacy"}, []int{41, 42, 99}},
		{"last has no wait", "running", nil, nil, []string{"aaaaaaa1", "legacy"}, []int{41, 99}},
		{"last unstarted", "waiting", nil, nil, []string{"aaaaaaa1", "legacy"}, []int{41, 99}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lastPull := pullZ
			if tc.lastState == "waiting" {
				lastPull = nil
			}
			issues := map[string]api.Issue{
				"LEGION-460": {MergeWait: tc.issueWait, Tasks: []api.TaskView{
					{ID: "z", State: tc.lastState, MergeWait: tc.lastWait, PullRequest: lastPull},
					{ID: "a", State: "running", MergeWait: waitA, PullRequest: pullA},
				}},
				"LEGION-461": {MergeWait: legacyWait, PullRequest: legacyPull},
			}
			got := mergeWaits(issues)
			if len(got) != len(tc.wantHeads) {
				t.Fatalf("waits = %+v, want heads %v and PRs %v", got, tc.wantHeads, tc.wantPRs)
			}
			for i := range got {
				if got[i].wait.WaitsOn != tc.wantHeads[i] || got[i].pull == nil || got[i].pull.Number != tc.wantPRs[i] {
					t.Errorf("wait %d = %+v, want head %s and PR #%d", i, got[i], tc.wantHeads[i], tc.wantPRs[i])
				}
			}
		})
	}
	t.Run("older daemon with only issue wait", func(t *testing.T) {
		got := mergeWaits(map[string]api.Issue{
			"LEGION-461": {MergeWait: legacyWait, PullRequest: legacyPull, Tasks: []api.TaskView{{ID: "a", State: "running"}}},
		})
		if len(got) != 1 || got[0].wait.WaitsOn != "legacy" || got[0].pull == nil || got[0].pull.Number != 99 {
			t.Fatalf("older daemon waits = %+v, want legacy wait on PR #99", got)
		}
	})
}

// The plain command must expose both actionable waits with their own pull requests.
func TestPlainStateShowsEachIndependentMergeWait(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process; it changes the whole process's working directory.
	served := `{"daemon":{"project":"LEGION","schemaVersion":6,"boots":1,"firstBootAt":"2026-09-23T00:00:00Z","startedAt":"2026-09-23T00:00:00Z"},"pendingStatusWrites":[],"issues":{"LEGION-460":{"key":"LEGION-460","generation":1,"phase":"reviewing","status":"needs_review","tasks":[{"id":"a","state":"running","needs":[],"pullRequest":{"repo":"acme/widgets","number":41,"head":"aaaaaaa1","state":"open"},"mergeWait":{"waitsOn":"aaaaaaa1","mergeState":"blocked","headUpdatedAt":"2026-12-12T09:00:00Z"}},{"id":"z","state":"running","needs":[],"pullRequest":{"repo":"acme/widgets","number":42,"head":"zzzzzzz2","state":"open"},"mergeWait":{"waitsOn":"zzzzzzz2","mergeState":"behind","headUpdatedAt":"2026-12-12T09:00:00Z"}}],"mergeWait":{"waitsOn":"zzzzzzz2","mergeState":"behind","headUpdatedAt":"2026-12-12T09:00:00Z"}}}}`
	if !json.Valid([]byte(served)) {
		t.Fatal("invalid state fixture")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(served))
	}))
	defer server.Close()
	t.Chdir(t.TempDir())
	t.Setenv("LEGION_DAEMON_URL", server.URL)
	t.Setenv("LEGION_ISSUE", "")
	var out, errb bytes.Buffer
	if code := run(context.Background(), []string{"legion", "state"}, &out, &errb); code != 0 {
		t.Fatalf("legion state = %d, stderr %q", code, errb.String())
	}
	text := out.String()
	for _, pair := range [][2]string{{"#41", "aaaaaaa"}, {"#42", "zzzzzzz"}} {
		found := false
		for _, line := range strings.Split(text, "\n") {
			if strings.Contains(line, pair[0]) && strings.Contains(line, pair[1]) {
				found = true
			}
		}
		if !found {
			t.Errorf("legion state output %q does not associate %s with %s", text, pair[0], pair[1])
		}
	}
	if strings.Index(text, "#41") > strings.Index(text, "#42") {
		t.Errorf("legion state output %q does not order the tied waits by task id", text)
	}
}
