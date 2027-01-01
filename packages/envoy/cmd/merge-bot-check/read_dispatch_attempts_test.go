package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// servedStagings is the strict fixture of the staging route, an answer to a read with
// attempts=true: the push of its GitHub staging gives its attempt and two reruns, one of them of
// an attempt GitHub already held.
func servedStagings(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "strict", "dispatch-stagings.json"))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// stagingPushMembers is every push of a staging answer, each as the members it gives.
func stagingPushMembers(t *testing.T, raw []byte) []map[string]any {
	t.Helper()
	var answer struct {
		Stagings []struct {
			Pushes []map[string]any `json:"pushes"`
		} `json:"stagings"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		t.Fatal(err)
	}
	var pushes []map[string]any
	for _, staging := range answer.Stagings {
		pushes = append(pushes, staging.Pushes...)
	}
	return pushes
}

// keptStagingPushes is every push the reader kept of stagings, as its recording gives it.
func keptStagingPushes(t *testing.T, stagings []dispatchStaging) []map[string]any {
	t.Helper()
	kept, err := json.Marshal(dispatchStagings{Stagings: stagings})
	if err != nil {
		t.Fatal(err)
	}
	return stagingPushMembers(t, kept)
}

// The staging reader asks the route for attempts=true and keeps each push's attempt and reruns as
// it was served. The journal reader asks for no attempts, a parameter the journal route refuses.
func TestTheStagingReaderAsksForAttemptsAndKeepsThem(t *testing.T) {
	t.Parallel()
	served := servedStagings(t)
	queries := make(chan url.Values, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries <- r.URL.Query()
		switch r.URL.Path {
		case "/api/v2/merge-bot/staging":
			_, _ = w.Write(served)
		case "/api/v2/merge-bot/journal":
			_, _ = w.Write([]byte(`{"entries":[]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	c := &apiClient{http: server.Client(), dispatch: server.URL}
	raw, err := c.dispatchDayRaw(t.Context(), "staging", "acme/widgets", "2026-12-24")
	if err != nil {
		t.Fatal(err)
	}
	if query := <-queries; query.Get("attempts") != "true" || query.Get("repo") != "acme/widgets" || query.Get("day") != "2026-12-24" {
		t.Errorf("the staging read asked %v, want the repo, the day and attempts=true", query)
	}
	stagings, g := readDispatchStagings("the staging route", raw)
	if len(g) > 0 {
		t.Fatalf("the served answer reads with gaps %v", g)
	}
	want, got := stagingPushMembers(t, served), keptStagingPushes(t, stagings)
	reruns := 0
	for _, push := range want {
		listed, _ := push["reruns"].([]any)
		reruns += len(listed)
	}
	if reruns < 2 || len(got) != len(want) {
		t.Fatalf("the served answer gives %d reruns over %d pushes and the reader kept %d pushes; this test needs reruns to read", reruns, len(want), len(got))
	}
	for i := range want {
		for _, key := range []string{"attempt", "reruns"} {
			value, given := want[i][key]
			read, kept := got[i][key]
			if given != kept || !reflect.DeepEqual(read, value) {
				t.Errorf("push %d: the reader kept %s %v (kept %t), served %v (given %t)", i, key, read, kept, value, given)
			}
		}
	}
	if _, err := c.dispatchDayRaw(t.Context(), "journal", "acme/widgets", "2026-12-24"); err != nil {
		t.Fatal(err)
	}
	if query := <-queries; query.Has("attempts") {
		t.Errorf("the journal read asked %v, want no attempts", query)
	}
}

// A recording from before attempts=true, whose pushes give neither attempt nor reruns, reads
// whole, and the reader keeps neither key.
func TestTheStagingReaderReadsARecordingWithoutAttempts(t *testing.T) {
	t.Parallel()
	var tree map[string]any
	if err := json.Unmarshal(servedStagings(t), &tree); err != nil {
		t.Fatal(err)
	}
	removed := 0
	for _, staging := range tree["stagings"].([]any) {
		for _, push := range staging.(map[string]any)["pushes"].([]any) {
			fields := push.(map[string]any)
			for _, key := range []string{"attempt", "reruns"} {
				if _, given := fields[key]; given {
					delete(fields, key)
					removed++
				}
			}
		}
	}
	if removed == 0 {
		t.Fatal("the fixture gives no attempt or reruns, so removing them makes no older recording")
	}
	old, err := json.Marshal(tree)
	if err != nil {
		t.Fatal(err)
	}
	stagings, g := readDispatchStagings("the staging route", old)
	if len(g) > 0 {
		t.Fatalf("a recording without attempts reads with gaps %v", g)
	}
	for i, push := range keptStagingPushes(t, stagings) {
		for _, key := range []string{"attempt", "reruns"} {
			if value, kept := push[key]; kept {
				t.Errorf("push %d: the reader kept %s %v from a recording that gives none", i, key, value)
			}
		}
	}
}
