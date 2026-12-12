package collect

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// A stop after Dispatch has answered leaves detail-only parents and blockers whose events are
// inputs too. The resumed collection takes the original links, not today's changed detail,
// sends no detail or events read for reused issues, and claims exactly the original closure.
func TestAResumeReusesIssuesAndTheirFirstReadLinkClosure(t *testing.T) {
	t.Parallel()
	dirs := t.TempDir()
	whole, resumed := filepath.Join(dirs, "whole"), filepath.Join(dirs, "resumed")
	fixture := newFixture(t, whole)
	dispatch := newIssueReuseDispatch(t, fixture)
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatalf("the uninterrupted collection: %v", err)
	}
	wantEvents := []string{"ACME-1", "ACME-9", "LATEST-1", "OTHERA-1", "TOP-1"}
	requireIssueEventKeys(t, whole, wantEvents)

	cfg := fixture.cfg
	cfg.Out = resumed
	fixture.refuseAfter(1)
	_, stopped := Collect(context.Background(), cfg)
	fixture.refuseAfter(0)
	if stopped == nil {
		t.Fatal("the fake GitHub did not stop the collection")
	}
	if _, err := os.Stat(filepath.Join(resumed, raw.RawManifestFile)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the stopped collection's manifest: %v, want it absent", err)
	}
	requireIssueEventKeys(t, resumed, wantEvents)
	dispatch.changeLinks()
	dispatch.changeListing()
	mark := dispatch.reads.count()
	cfg.Resume = true
	collected, err := Collect(context.Background(), cfg)
	counts := issueReadCounts(dispatch.reads.since(mark))
	for _, key := range wantEvents {
		if got := counts[key]; got != [2]int{} {
			t.Errorf("resume read held issue %s: detail/events = %v, want [0 0]", key, got)
		}
	}
	if err != nil {
		t.Fatalf("the resumed collection: %v", err)
	}
	if collected.Reused == 0 {
		t.Error("the resume claimed no held inputs")
	}
	requireIssueEventKeys(t, resumed, wantEvents)
	sameRawDirectories(t, whole, resumed)
}

// A finished-directory refresh restores the completed input set, even if today's detail links
// or project listing have changed. Missing issues and issues with no kept events send no reads
// either, while every events file remains claimed under its original digest.
func TestARefreshOfAFinishedDirectorySendsNoIssueReads(t *testing.T) {
	t.Parallel()
	dirs := t.TempDir()
	whole, refreshed := filepath.Join(dirs, "whole"), filepath.Join(dirs, "refreshed")
	fixture := newFixture(t, whole)
	dispatch := newIssueReuseDispatch(t, fixture)
	fixture.cfg.Logs = append(fixture.cfg.Logs, writeInput(t, t.TempDir(), "slot.jsonl",
		`{"time":"2001-03-05T08:50:00Z","msg":"admission: a pass moved slots","slots":1,"cap":4,"given":[{"issue":"ACME-1","kind":"returning"}],"taken":[],"passed":[]}`+"\n"))
	before, err := Collect(context.Background(), fixture.cfg)
	if err != nil {
		t.Fatalf("the collection: %v", err)
	}
	copyRawDir(t, whole, refreshed)
	dispatch.changeLinks()
	dispatch.changeListing()
	mark := dispatch.reads.count()
	cfg := fixture.cfg
	cfg.Out, cfg.Resume, cfg.RefreshLogs = refreshed, true, true
	after, err := Collect(context.Background(), cfg)
	if counts := issueReadCounts(dispatch.reads.since(mark)); len(counts) != 0 {
		t.Errorf("refresh sent detail/events requests: %v, want none", counts)
	}
	if err != nil {
		t.Fatalf("the finished-directory refresh: %v", err)
	}
	if after.Issues != before.Issues || !slices.Equal(after.Missing, before.Missing) ||
		!slices.Equal(after.MissingAncestors, before.MissingAncestors) {
		t.Errorf("refresh changed issue summaries: before issues=%d missing=%v ancestors=%v; after %d %v %v",
			before.Issues, before.Missing, before.MissingAncestors, after.Issues, after.Missing, after.MissingAncestors)
	}
	if !maps.Equal(after.Files, before.Files) {
		t.Errorf("refresh changed the completed input set or its digests: got %v, want %v", after.Files, before.Files)
	}
	requireIssueEventKeys(t, refreshed, []string{"ACME-1", "ACME-9", "LATEST-1", "OTHERA-1", "TOP-1"})
	sameRawDirectories(t, whole, refreshed)
	w, err := raw.Build(refreshed, raw.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	requireCarriedSlot(t, w, "ACME-1", "returning")
}

// Without reusable events, a positive outcome resumes from retained detail. Zero-event
// and missing outcomes still reread details; a cold collection asks both endpoints.
func TestIssueReadsWithoutReusableEventsKeepTheirBehavior(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		key     string
		remove  bool
		resume  bool
		zero    bool
		legacy  bool
		missing bool
		cold    bool
		want    [2]int
	}{
		{name: "cold collection", key: "ACME-1", cold: true, want: [2]int{1, 1}},
		{name: "404 issue", key: "ACME-404", missing: true, want: [2]int{1, 0}},
		{name: "retained positive outcome without events", key: "ACME-1", remove: true, want: [2]int{0, 1}},
		{name: "zero kept events", key: "ACME-7", zero: true, want: [2]int{1, 1}},
		{name: "resumed zero kept events", key: "ACME-7", resume: true, zero: true, want: [2]int{1, 1}},
		{name: "legacy zero kept events", key: "ACME-7", resume: true, zero: true, legacy: true, want: [2]int{1, 1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fixture := newFixture(t, filepath.Join(t.TempDir(), "raw"))
			dispatch := newIssueReuseDispatch(t, fixture)
			cfg := fixture.cfg
			var firstDetail []byte
			if row.remove || row.resume {
				if _, err := Collect(context.Background(), cfg); err != nil {
					t.Fatal(err)
				}
				firstDetail = rawFiles(t, cfg.Out)[rawPath(raw.RawIssuesDir, row.key+".json")]
				if row.remove {
					removeRaw(t, cfg.Out, rawPath(raw.RawEventsDir, row.key+".jsonl"))
					removeRaw(t, cfg.Out, raw.RawManifestFile)
				}
				if row.legacy {
					removeIssueDetailInputs(t, cfg.Out)
					firstDetail = nil
				}
				if row.resume {
					dispatch.changeLinks()
				}
				cfg.Resume = true
			}
			mark := dispatch.reads.count()
			collected, err := Collect(context.Background(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			counts := issueReadCounts(dispatch.reads.since(mark))
			if got := counts[row.key]; got != row.want {
				t.Errorf("detail/events requests = %v, want %v", got, row.want)
			}
			if row.cold {
				for _, key := range []string{"ACME-1", "ACME-7", "ACME-9", "LATEST-1", "OTHERA-1", "TOP-1"} {
					if got := counts[key]; got != [2]int{1, 1} {
						t.Errorf("cold collection read %s detail/events %v, want [1 1]", key, got)
					}
				}
			}
			files := rawFiles(t, cfg.Out)
			_, held := files[rawPath(raw.RawEventsDir, row.key+".jsonl")]
			if held != (!row.missing && !row.zero) || slices.Contains(collected.Missing, row.key) != row.missing {
				t.Errorf("held=%t missing=%v, want missing=%t zero=%t", held, collected.Missing, row.missing, row.zero)
			}
			detail := files[rawPath(raw.RawIssuesDir, row.key+".json")]
			if row.missing || row.legacy {
				if detail != nil {
					t.Error("an issue without a first-read detail acquired a detail input")
				}
			} else if _, err := raw.ParseIssue(detail); err != nil {
				t.Fatalf("the retained issue detail: %v", err)
			}
			if firstDetail != nil && !bytes.Equal(detail, firstDetail) {
				t.Error("rereading an issue without reusable events replaced its first detail")
			}
			if row.zero {
				built, err := raw.Build(cfg.Out, raw.BuildOptions{})
				if err != nil {
					t.Fatal(err)
				}
				if row.legacy {
					for key, issue := range built.Issues {
						if !issue.Created.IsZero() {
							t.Errorf("legacy issue %s acquired creation %s", key, issue.Created)
						}
					}
				}
				if built.Issues[row.key] != nil || collected.Issues != 6 {
					t.Errorf("a detail-only issue changed discovery: window issue=%+v, collected issues=%d",
						built.Issues[row.key], collected.Issues)
				}
			}
		})
	}
}

// Legacy finished directories lack original detail links, but their manifest already names
// the entire events-file closure. Both commands can restore that set offline. The manifest
// preserves missing ancestors, but cannot recover other missing or zero-event issue counts.
func TestAFinishedLegacyDirectoryRestoresItsDispatchInputsOffline(t *testing.T) {
	t.Parallel()
	for _, refresh := range []bool{false, true} {
		t.Run(fmt.Sprintf("refresh=%t", refresh), func(t *testing.T) {
			t.Parallel()
			out := filepath.Join(t.TempDir(), "raw")
			fixture := newFixture(t, out)
			dispatch := newIssueReuseDispatch(t, fixture)
			before, err := Collect(context.Background(), fixture.cfg)
			if err != nil {
				t.Fatal(err)
			}
			before.Files = removeIssueDetailInputs(t, out)
			if err := os.Remove(filepath.Join(out, "collect-issues.jsonl")); err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Fatal(err)
			}
			held := rawFiles(t, out)
			dispatch.changeLinks()
			dispatch.changeListing()
			cfg := fixture.cfg
			cfg.Resume, cfg.RefreshLogs = true, refresh
			var stderr bytes.Buffer
			cfg.Stderr = &stderr
			mark := dispatch.reads.count()
			after, err := Collect(context.Background(), cfg)
			if counts := issueReadCounts(dispatch.reads.since(mark)); len(counts) != 0 {
				t.Errorf("legacy finished directory sent issue reads: %v", counts)
			}
			if err != nil {
				t.Fatal(err)
			}
			if !maps.Equal(after.Files, before.Files) || !slices.Equal(after.MissingAncestors, before.MissingAncestors) {
				t.Errorf("legacy restoration changed inputs or missing ancestors: got %+v, want files=%v ancestors=%v",
					after, before.Files, before.MissingAncestors)
			}
			if changed := changedFiles(held, rawFiles(t, out)); len(changed) != 0 {
				t.Errorf("legacy restoration changed saved files: %v", changed)
			}
			if !strings.Contains(stderr.String(), "zero kept events") || !strings.Contains(stderr.String(), "missing ancestors") {
				t.Errorf("legacy restoration did not explain unavailable summaries: %s", stderr.String())
			}
			if after.Issues != 5 || !slices.Equal(after.Missing, before.MissingAncestors) {
				t.Errorf("legacy restoration invented summary evidence: issues=%d missing=%v", after.Issues, after.Missing)
			}
			requireIssueEventKeys(t, out, []string{"ACME-1", "ACME-9", "LATEST-1", "OTHERA-1", "TOP-1"})
			built, err := raw.Build(out, raw.BuildOptions{})
			if err != nil {
				t.Fatal(err)
			}
			for key, issue := range built.Issues {
				if !issue.Created.IsZero() {
					t.Errorf("legacy issue %s acquired creation %s", key, issue.Created)
				}
			}
		})
	}
}

// removeIssueDetailInputs recreates an inventory from before detail inputs were kept.
func removeIssueDetailInputs(t *testing.T, dir string) map[string]string {
	t.Helper()
	manifest := rawManifest(t, dir)
	for name := range manifest.Files {
		if strings.HasPrefix(name, raw.RawIssuesDir+"/") {
			removeRaw(t, dir, name)
			delete(manifest.Files, name)
		}
	}
	content, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeRaw(t, dir, raw.RawManifestFile, append(content, '\n'))
	return manifest.Files
}

func requireIssueEventKeys(t *testing.T, dir string, want []string) {
	t.Helper()
	var keys []string
	for name := range rawFiles(t, dir) {
		if key, events := eventFileKey(name); events {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	if !slices.Equal(keys, want) {
		t.Fatalf("events-file closure = %v, want %v", keys, want)
	}
}

// issueReadCounts keeps detail and events requests separate, excluding the project listing.
func issueReadCounts(reads []request) map[string][2]int {
	counts := map[string][2]int{}
	for _, sent := range reads {
		key, issue := strings.CutPrefix(sent.path, "/api/v1/issues/")
		if !issue {
			continue
		}
		endpoint := 0
		if rest, events := strings.CutSuffix(key, "/events"); events {
			key, endpoint = rest, 1
		}
		count := counts[key]
		count[endpoint]++
		counts[key] = count
	}
	return counts
}

// issueReuseDispatch adds a detail-only blocker, a detail-only two-level parent chain, a 404,
// and an issue created after the cutoff to the existing fixture. The root's late update names
// those links, but is excluded from the kept events. Changing the live links after the first
// read makes a redundant detail request observable in both counts and the resulting closure.
type issueReuseDispatch struct {
	reads      served
	mu         sync.Mutex
	changed    bool
	newListing bool
}

func (d *issueReuseDispatch) changeLinks() {
	d.mu.Lock()
	d.changed = true
	d.mu.Unlock()
}

func (d *issueReuseDispatch) changeListing() {
	d.mu.Lock()
	d.newListing = true
	d.mu.Unlock()
}

func newIssueReuseDispatch(t *testing.T, fixture *fixture) *issueReuseDispatch {
	t.Helper()
	d := &issueReuseDispatch{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.reads.record(r)
		d.mu.Lock()
		changed, newListing := d.changed, d.newListing
		d.mu.Unlock()
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer "+fixtureDispatchToken {
			t.Errorf("unexpected method or credential: %s %s", r.Method, r.URL.Path)
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		key, issue := strings.CutPrefix(r.URL.Path, "/api/v1/issues/")
		if !issue {
			if newListing && r.URL.Path == "/api/v1/issues" {
				fmt.Fprintf(w, `{"issues":[%s,%s],"limit":250,"offset":0,"total":2}`,
					issueDetail("ACME-1"), issueReuseDetail("ACME-11", "", nil))
				return
			}
			fixture.serveDispatch(t, w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if rest, events := strings.CutSuffix(key, "/events"); events {
			key = rest
			if key == "ACME-1" {
				var entries []json.RawMessage
				if err := json.Unmarshal([]byte(fixture.acmeOneEvents()), &entries); err != nil {
					t.Errorf("the fixture's issue events: %v", err)
					http.Error(w, "invalid fixture events", http.StatusInternalServerError)
					return
				}
				entries = append(entries, json.RawMessage(issueReuseEvent("ACME-1", 3,
					"2001-03-06T09:00:00Z", "LATEST-1", []string{"ACME-9", "ACME-404", "ACME-7"})))
				_ = json.NewEncoder(w).Encode(entries)
				return
			}
			if slices.Contains([]string{"ACME-9", "LATEST-1", "TOP-1", "ACME-7", "ACME-11"}, key) {
				moment := "2001-03-04T09:00:00Z"
				if key == "ACME-7" || key == "ACME-11" {
					moment = "2001-03-06T09:00:00Z"
				}
				fmt.Fprintf(w, "[%s]", issueReuseEvent(key, 1, moment, "", nil))
				return
			}
		} else {
			switch key {
			case "ACME-1":
				parent, blocked := "LATEST-1", []string{"ACME-9", "ACME-404", "ACME-7"}
				if changed {
					parent, blocked = "", nil
				}
				fmt.Fprint(w, issueReuseDetail(key, parent, blocked))
				return
			case "LATEST-1":
				fmt.Fprint(w, issueReuseDetail(key, "TOP-1", nil))
				return
			case "ACME-9", "TOP-1", "ACME-7", "ACME-11":
				detail := issueReuseDetail(key, "", nil)
				if changed {
					detail = strings.Replace(detail, "2001-03-04T09:00:00Z", "2001-03-03T08:00:00Z", 1)
				}
				fmt.Fprint(w, detail)
				return
			}
		}
		fixture.serveDispatch(t, w, r)
	}))
	t.Cleanup(server.Close)
	fixture.cfg.DispatchURL = server.URL
	return d
}

func issueReuseDetail(key, parent string, blocked []string) string {
	project, _, _ := strings.Cut(key, "-")
	blockers, _ := json.Marshal(orEmpty(blocked))
	return fmt.Sprintf(`{"key":%q,"project":%q,"status":"triage","parent":%q,"priority":2,`+
		`"resolved_priority":2,"blocked_by":%s,"created_at":"2001-03-04T09:00:00Z"}`,
		key, project, parent, blockers)
}

func issueReuseEvent(key string, seq int, moment, parent string, blocked []string) string {
	project, _, _ := strings.Cut(key, "-")
	blockers, _ := json.Marshal(orEmpty(blocked))
	return fmt.Sprintf(`{"id":%d,"seq":%d,"issue_key":%q,"project":%q,"type":"issue.created",`+
		`"actor":{"kind":"person","id":"person-1"},"created_at":%q,`+
		`"payload":{"key":%q,"status":"triage","parent":%q,"priority":2,"resolved_priority":2,`+
		`"blocked_by":%s,"changed":["status","parent","blocked_by"]}}`,
		seq, seq, key, project, moment, key, parent, blockers)
}

// An incomplete legacy directory cannot recover detail-only links from its cutoff events.
// Refusal must precede even project-level Dispatch reads and leave records and cut files intact.
func TestAnIncompleteLegacyDirectoryRefusesBeforeRequestsOrWrites(t *testing.T) {
	t.Parallel()
	for _, refresh := range []bool{false, true} {
		t.Run(fmt.Sprintf("refresh=%t", refresh), func(t *testing.T) {
			t.Parallel()
			out := filepath.Join(t.TempDir(), "raw")
			fixture := newFixture(t, out)
			dispatch := newIssueReuseDispatch(t, fixture)
			if _, err := Collect(context.Background(), fixture.cfg); err != nil {
				t.Fatal(err)
			}
			removeRaw(t, out, raw.RawManifestFile)
			if err := os.Remove(filepath.Join(out, "collect-issues.jsonl")); err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Fatal(err)
			}
			writeRaw(t, out, "events/ACME-1.cut.part", []byte(`{"seq":`))
			writeRaw(t, out, "collect-walk.jsonl", []byte(`{"repo":"acme/repo-1","pull":`))
			held := rawFiles(t, out)
			cfg := fixture.cfg
			cfg.Resume, cfg.RefreshLogs = true, refresh
			mark := fixture.mark()
			dispatchMark := dispatch.reads.count()
			_, err := Collect(context.Background(), cfg)
			if err == nil {
				t.Fatal("the incomplete legacy directory was accepted")
			}
			for _, want := range []string{out, "collect-issues.jsonl", "parent/blocked_by", "separate new directory"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("refusal %q does not identify %q", err, want)
				}
			}
			if sent := append(dispatch.reads.since(dispatchMark), fixture.since(mark)...); len(sent) != 0 {
				t.Errorf("the refused resume sent requests: %v", sent)
			}
			if changed := changedFiles(held, rawFiles(t, out)); len(changed) != 0 {
				t.Errorf("the refused resume changed existing files: %v", changed)
			}
		})
	}
}

// First-read link records alone cannot prove creation, even for issues with zero
// kept events. Refusal leaves partial records, part files and the marker untouched.
func TestAnIncompleteLegacyDirectoryWithoutIssueDetailsRefusesBeforeMutation(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"ACME-1", "ACME-7"} {
		for _, refresh := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/refresh=%t", key, refresh), func(t *testing.T) {
				t.Parallel()
				out := filepath.Join(t.TempDir(), "raw")
				fixture := newFixture(t, out)
				dispatch := newIssueReuseDispatch(t, fixture)
				if _, err := Collect(context.Background(), fixture.cfg); err != nil {
					t.Fatal(err)
				}
				name := rawPath(raw.RawIssuesDir, key+".json")
				removeRaw(t, out, name)
				removeRaw(t, out, raw.RawManifestFile)
				writeRaw(t, out, "events/ACME-1.cut.part", []byte(`{"seq":`))
				records, err := os.ReadFile(filepath.Join(out, collectIssuesFile))
				if err != nil {
					t.Fatal(err)
				}
				writeRaw(t, out, collectIssuesFile, append(records, []byte(`{"issue":`)...))
				held := rawFiles(t, out)
				cfg := fixture.cfg
				cfg.Resume, cfg.RefreshLogs = true, refresh
				mark, dispatchMark := fixture.mark(), dispatch.reads.count()
				_, err = Collect(context.Background(), cfg)
				if err == nil {
					t.Fatal("the legacy recording without first-read detail was accepted")
				}
				for _, want := range []string{out, name, "created_at", "separate new directory"} {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("refusal %q does not identify %q", err, want)
					}
				}
				if sent := append(dispatch.reads.since(dispatchMark), fixture.since(mark)...); len(sent) != 0 {
					t.Errorf("the refused resume sent requests: %v", sent)
				}
				if changed := changedFiles(held, rawFiles(t, out)); len(changed) != 0 {
					t.Errorf("the refused resume changed existing files: %v", changed)
				}
			})
		}
	}
}

// Completion of Dispatch is sufficient for an offline refresh even if no raw.json was written:
// a later GitHub failure does not require reading any issue again to finish that collection.
func TestARefreshAfterDispatchCompletedReusesItsClosure(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "raw")
	fixture := newFixture(t, out)
	dispatch := newIssueReuseDispatch(t, fixture)
	fixture.refuseAfter(1)
	_, stopped := Collect(context.Background(), fixture.cfg)
	fixture.refuseAfter(0)
	if stopped == nil {
		t.Fatal("the fake GitHub did not stop the collection")
	}
	if _, err := os.Stat(filepath.Join(out, raw.RawManifestFile)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the interrupted collection's manifest: %v, want it absent", err)
	}
	held := rawFiles(t, out)
	dispatch.changeLinks()
	dispatch.changeListing()
	mark := dispatch.reads.count()
	cfg := fixture.cfg
	cfg.Resume, cfg.RefreshLogs = true, true
	collected, err := Collect(context.Background(), cfg)
	if sent := dispatch.reads.since(mark); len(sent) != 0 {
		t.Errorf("the checkpoint refresh sent Dispatch requests: %v", sent)
	}
	if err != nil {
		t.Fatal(err)
	}
	after := rawFiles(t, out)
	for name, content := range held {
		if strings.HasPrefix(name, raw.RawEventsDir+"/") || name == raw.RawSettingsFile || name == "collect-issues.jsonl" {
			if !bytes.Equal(after[name], content) {
				t.Errorf("the checkpoint refresh changed held Dispatch data in %s", name)
			}
		}
	}
	if collected.Issues != 6 || !slices.Equal(collected.Missing, []string{"ACME-404", "OTHERA-99"}) ||
		!slices.Equal(collected.MissingAncestors, []string{"OTHERA-99"}) {
		t.Errorf("the checkpoint refresh lost recorded issue outcomes: %+v", collected)
	}
	requireIssueEventKeys(t, out, []string{"ACME-1", "ACME-9", "LATEST-1", "OTHERA-1", "TOP-1"})
}
