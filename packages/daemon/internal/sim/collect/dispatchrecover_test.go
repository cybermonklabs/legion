package collect

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// A finished plain resume retries a missing ancestor, follows its newly available parent and
// one hop of related issues, and keeps held histories and their first-read links unchanged.
// The ancestor walk still stops at the original seeds' depth bound, not each held ancestor's.
func TestAFinishedResumeRecoversANewlyAvailableAncestorAndItsLinks(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "raw")
	fixture := newFixture(t, out)
	var available atomic.Bool
	var reads served
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads.record(r)
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer "+fixtureDispatchToken {
			t.Errorf("unexpected method or credential: %s %s", r.Method, r.URL.Path)
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		key, issue := strings.CutPrefix(r.URL.Path, "/api/v1/issues/")
		if !issue {
			fixture.serveDispatch(t, w, r)
			return
		}
		key, events := strings.CutSuffix(key, "/events")
		if key == "ACME-1" && !events {
			parent, blockers := "PARENT-1", []string{"HELD-1"}
			if available.Load() {
				parent, blockers = "CHANGED-1", []string{"CHANGED-2"}
			}
			fmt.Fprint(w, issueReuseDetail(key, parent, blockers))
			return
		}
		parent := ""
		var blockers []string
		switch {
		case strings.HasPrefix(key, "PARENT-"):
			n, err := strconv.Atoi(strings.TrimPrefix(key, "PARENT-"))
			if err != nil || n < 1 || n > raw.AncestorLevels {
				t.Errorf("read beyond the original ancestor bound: %s", r.URL.RequestURI())
				http.NotFound(w, r)
				return
			}
			if !available.Load() {
				http.NotFound(w, r)
				return
			}
			// Only the events name the next parent: restoring detail alone is insufficient.
			if events {
				parent = fmt.Sprintf("PARENT-%d", n+1)
			}
			if n == 1 {
				blockers = []string{"RELATED-1", "HELD-1"}
			}
		case key == "RELATED-1":
			parent, blockers = "RELATED-2", []string{"OUTSIDE-1"}
		case key == "RELATED-2":
			parent = "PARENT-2"
		case key == "HELD-1":
		default:
			fixture.serveDispatch(t, w, r)
			return
		}
		if events {
			fmt.Fprintf(w, "[%s]", issueReuseEvent(key, 1, "2001-03-04T09:00:00Z", parent, blockers))
		} else {
			fmt.Fprint(w, issueReuseDetail(key, parent, blockers))
		}
	}))
	t.Cleanup(server.Close)
	fixture.cfg.DispatchURL = server.URL
	before, err := Collect(context.Background(), fixture.cfg)
	if err != nil {
		t.Fatalf("the initial collection: %v", err)
	}
	if !slices.Contains(before.Missing, "PARENT-1") || !slices.Contains(before.MissingAncestors, "PARENT-1") {
		t.Fatalf("the initial collection did not record the missing ancestor: %+v", before)
	}
	held := rawFiles(t, out)
	available.Store(true)
	mark := reads.count()
	cfg := fixture.cfg
	cfg.Resume, cfg.Collector = true, strings.Repeat("c", 40)
	after, err := Collect(context.Background(), cfg)
	if err != nil {
		t.Fatalf("the finished plain resume: %v", err)
	}
	counts := issueReadCounts(reads.since(mark))
	for name := range before.Files {
		if key, events := eventFileKey(name); events && counts[key] != [2]int{} {
			t.Errorf("resume read held issue %s: detail/events = %v, want [0 0]", key, counts[key])
		}
	}
	newEvents := []string{"RELATED-1", "RELATED-2"}
	for n := 1; n <= raw.AncestorLevels; n++ {
		newEvents = append(newEvents, fmt.Sprintf("PARENT-%d", n))
	}
	for _, key := range newEvents {
		if got := counts[key]; got != [2]int{1, 1} {
			t.Errorf("new issue %s detail/events = %v, want [1 1]", key, got)
		}
	}
	for _, key := range []string{"CHANGED-1", "CHANGED-2", "OUTSIDE-1", fmt.Sprintf("PARENT-%d", raw.AncestorLevels+1)} {
		if got := counts[key]; got != [2]int{} {
			t.Errorf("resume read outside the first-read closure or discovery bound: %s = %v", key, got)
		}
	}
	if got := counts["OTHERA-99"]; got != [2]int{1, 0} ||
		!slices.Equal(after.Missing, []string{"OTHERA-99"}) ||
		!slices.Equal(after.MissingAncestors, []string{"OTHERA-99"}) {
		t.Errorf("repeated 404 or recovered ancestor outcome: reads=%v missing=%v ancestors=%v",
			got, after.Missing, after.MissingAncestors)
	}
	wantEvents := slices.Concat([]string{"ACME-1", "HELD-1", "OTHERA-1"}, newEvents)
	slices.Sort(wantEvents)
	requireIssueEventKeys(t, out, wantEvents)
	manifest := rawManifest(t, out)
	if !slices.Equal(manifest.MissingAncestors, []string{"OTHERA-99"}) {
		t.Errorf("manifest missing ancestors = %v, want [OTHERA-99]", manifest.MissingAncestors)
	}
	if !slices.Equal(manifest.Collectors, []string{fixture.cfg.Collector, cfg.Collector}) {
		t.Errorf("manifest collector history = %v, want the original then resumed collector", manifest.Collectors)
	}
	files := rawFiles(t, out)
	for name, sum := range before.Files {
		if manifest.Files[name] != sum || !bytes.Equal(files[name], held[name]) {
			t.Errorf("resume changed the held input or its digest: %s", name)
		}
	}
	built, err := raw.Build(out, raw.BuildOptions{})
	if err != nil {
		t.Fatalf("raw.Build of the recovered directory: %v", err)
	}
	for _, key := range []string{"PARENT-1", "PARENT-2", "RELATED-1", "RELATED-2"} {
		if manifest.Files[rawPath(raw.RawEventsDir, key+".jsonl")] == "" || built.Issues[key] == nil {
			t.Errorf("the manifest or built window lacks recovered history %s", key)
		}
	}
	if slices.Contains(built.MissingAncestors, "PARENT-1") {
		t.Errorf("the built window still marks recovered PARENT-1 missing: %v", built.MissingAncestors)
	}
	for _, input := range built.Unreadable {
		if input.Subject == "PARENT-1" && input.Reason == "missing-history" {
			t.Errorf("the built window claims recovered PARENT-1 history is missing: %+v", input)
		}
	}
}
