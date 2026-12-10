package collect

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

func TestTheHistoryCarryKeepsOnlyTheScopesIssuesFromItsListedFiles(t *testing.T) {
	t.Parallel()
	fixture, want, source := historyFixture(t)
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatal(err)
	}
	content := readRaw(t, fixture.cfg.Out, raw.RawCarriedHistoryFile)
	var got []string
	for _, line := range linesOf(content) {
		held, _, err := raw.ParseCarriedHistoryLine(line)
		if err != nil {
			t.Fatal(err)
		}
		if held.SourceSHA256 != source {
			t.Errorf("source digest = %s, want complete compressed file digest %s", held.SourceSHA256, source)
		}
		got = append(got, string(held.Line))
	}
	if !slices.Equal(got, want) {
		t.Fatalf("history lines = %q, want exactly %q", got, want)
	}
	log := readRaw(t, fixture.cfg.Out, raw.RawLogFile)
	for _, line := range want {
		if bytes.Contains(log, []byte(line)) {
			t.Errorf("pre-reach line entered log.jsonl: %s", line)
		}
	}
	if !bytes.Contains(log, []byte(historyReachLine)) || bytes.Contains(content, []byte(historyReachLine)) {
		t.Error("reach-boundary line must be in log.jsonl only")
	}
	if _, err := raw.Build(fixture.cfg.Out, raw.BuildOptions{}); err != nil {
		t.Fatal(err)
	}
}

func TestTheHistoryCarryRefusesAScopeFileWithAnotherDigest(t *testing.T) {
	t.Parallel()
	fixture, _, _ := historyFixture(t)
	fixture.cfg.HistoryScopeSHA256 = strings.Repeat("0", 64)
	mark := fixture.mark()
	if _, err := Collect(context.Background(), fixture.cfg); err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("Collect = %v, want scope digest refusal", err)
	}
	if len(fixture.since(mark)) != 0 {
		t.Error("scope refusal sent a request")
	}
	if _, err := os.Stat(fixture.cfg.Out); !os.IsNotExist(err) {
		t.Fatalf("scope refusal touched output directory: %v", err)
	}
	for _, content := range []string{
		`{}`, `{"issues":["ACME-1"],"union":{"file_list":["a.jsonl"]}}`,
		`{"retained_root":"/retained","union":{"file_list":["a.jsonl"]}}`,
		`{"retained_root":"/retained","issues":["ACME-1"]}`,
		`{"retained_root":"/retained","issues":["ACME-1"],"union":{"file_list":["../a.jsonl"]}}`,
	} {
		file := writeInput(t, t.TempDir(), "scope.json", content)
		cfg := fixture.cfg
		cfg.HistoryScope, cfg.HistoryScopeSHA256 = file, historySHA([]byte(content))
		if _, err := Collect(context.Background(), cfg); err == nil {
			t.Errorf("accepted incomplete or escaping scope %s", content)
		}
	}
	for _, missing := range []string{"path", "digest"} {
		cfg := fixture.cfg
		if missing == "path" {
			cfg.HistoryScope = ""
		} else {
			cfg.HistoryScopeSHA256 = ""
		}
		if _, err := Collect(context.Background(), cfg); err == nil {
			t.Errorf("accepted scope without %s", missing)
		}
	}
}

func TestWithoutTheHistoryCarryTheRawDirectoryIsUnchanged(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "raw")
	fixture := newFixture(t, out)
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatal(err)
	}
	files := rawFiles(t, out)
	for _, name := range []string{raw.RawCarriedHistoryFile, raw.RawHistoryScopeFile} {
		if _, held := files[name]; held {
			t.Errorf("a collection without the option wrote %s", name)
		}
	}
	var keys map[string]json.RawMessage
	decodeRaw(t, files[collectMarkerFile], &keys)
	for _, key := range []string{"carriedHistory", "historyScope"} {
		if _, held := keys[key]; held {
			t.Errorf("a collection without the option wrote marker key %s", key)
		}
	}

	carried, _, _ := historyFixture(t)
	if _, err := Collect(context.Background(), carried.cfg); err != nil {
		t.Fatal(err)
	}
	held := rawFiles(t, carried.cfg.Out)
	cfg := carried.cfg
	cfg.HistoryScope, cfg.HistoryScopeSHA256 = "", ""
	cfg.Resume = true
	for _, refresh := range []bool{false, true} {
		cfg.RefreshLogs = refresh
		if _, err := Collect(context.Background(), cfg); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{raw.RawCarriedHistoryFile, raw.RawHistoryScopeFile} {
			if !bytes.Equal(held[name], readRaw(t, cfg.Out, name)) {
				t.Errorf("resume refresh=%v without option changed %s", refresh, name)
			}
		}
		if _, err := raw.Build(cfg.Out, raw.BuildOptions{}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestTheHistoryCarryRecordsItsScopeAndCoverage(t *testing.T) {
	t.Parallel()
	fixture, want, _ := historyFixture(t)
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatal(err)
	}
	var record raw.HistoryScopeRecord
	decodeRaw(t, readRaw(t, fixture.cfg.Out, raw.RawHistoryScopeFile), &record)
	if record.ScopeSHA256 != fixture.cfg.HistoryScopeSHA256 || !slices.Equal(record.Issues, []string{"ACME-1", "ACME-2", "ACME-3", "ACME-4"}) ||
		record.FilesRead != 2 || !slices.Equal(record.MissingFiles, []string{"logs/missing.jsonl.gz"}) {
		t.Errorf("scope record = %+v", record)
	}
	if !strings.Contains(record.CoverageLimit, "not the first historical occurrence") ||
		!strings.Contains(record.CoverageLimit, "retained files start") {
		t.Errorf("scope record lacks coverage limits: %q", record.CoverageLimit)
	}
	if kinds := slices.Sorted(maps.Keys(record.Coverage)); !slices.Equal(kinds, []string{"admission", "adoption", "gate", "leave", "phase"}) {
		t.Errorf("scope record covers kinds %q, want each kind the carry keeps", kinds)
	}
	for kind, count := range map[string]int{"admission": 6, "adoption": 2, "phase": 1, "gate": 3, "leave": 1} {
		coverage := record.Coverage[kind]["ACME-1"]
		if coverage.Lines != count || coverage.First.IsZero() || coverage.Last.Before(coverage.First) {
			t.Errorf("%s/ACME-1 coverage = %+v, want %d lines with instants", kind, coverage, count)
		}
		if zero, exists := record.Coverage[kind]["ACME-4"]; !exists || zero.Lines != 0 || !zero.First.IsZero() || !zero.Last.IsZero() {
			t.Errorf("%s/ACME-4 should explicitly have no evidence: %+v, exists=%v", kind, zero, exists)
		}
	}
	admission := record.Coverage["admission"]["ACME-1"]
	if !admission.First.Equal(at(t, "2001-03-05T07:00:00Z")) || !admission.Last.Equal(at(t, "2001-03-05T08:20:00Z")) {
		t.Errorf("admission instants = %+v", admission)
	}
	for _, issue := range []string{"ACME-2", "ACME-3"} {
		if record.Coverage["admission"][issue].Lines != 1 {
			t.Errorf("pass subject %s was not counted once", issue)
		}
	}
	var marker map[string]json.RawMessage
	decodeRaw(t, readRaw(t, fixture.cfg.Out, collectMarkerFile), &marker)
	if string(marker["carriedHistory"]) != `"carried/history.jsonl"` || string(marker["historyScope"]) != `"carried/history-scope.json"` {
		t.Errorf("collector marker does not cover history and scope: %s", readRaw(t, fixture.cfg.Out, collectMarkerFile))
	}
	var manifest raw.RawManifest
	decodeRaw(t, readRaw(t, fixture.cfg.Out, raw.RawManifestFile), &manifest)
	for _, name := range []string{raw.RawCarriedHistoryFile, raw.RawHistoryScopeFile} {
		if manifest.Files[name] != historySHA(readRaw(t, fixture.cfg.Out, name)) {
			t.Errorf("raw manifest does not digest %s", name)
		}
	}
	before := rawFiles(t, fixture.cfg.Out)
	fixture.cfg.Resume, fixture.cfg.RefreshLogs = true, true
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{raw.RawCarriedHistoryFile, raw.RawHistoryScopeFile} {
		if !bytes.Equal(before[name], readRaw(t, fixture.cfg.Out, name)) {
			t.Errorf("identical refresh changed %s (%d expected lines)", name, len(want))
		}
	}
}

// A resume of a finished collection given the history scope adds the history carry and changes
// nothing else the directory saved. It keeps every answer of GitHub and Dispatch the directory
// holds and sends either no request: not for the merge queue's settings, which an ordinary resume
// reads again, nor for a repository's name, nor for an issue Dispatch did not have, nor for a pull
// request, a timeline or the walk of a base branch GitHub gave the collection none of. The window
// names acme/repo-1 by a name GitHub renamed it from, a repository of another owner whose branch
// GitHub gave no commit and no rules of, and one whose owner the collection holds no token of.
// The collection GitHub refused the queue's ruleset, #77 and the timeline of #20, and GitHub now
// serves all three, at a later moment; a plain resume and a refresh of the gathered logs alike
// keep the saved settings file byte for byte, list each input the collection could not read as
// the saved raw.json lists it, and finish with a GitHub and a Dispatch that refuse every request.
// Every other file stays byte for byte: the two history files are those a collection given the
// scope from the start writes, raw.json is the saved one with those two files named, which is
// that collection's own, and collect.json is the saved one naming them. A copy that lacks a file
// raw.json names is refused before any write or request: the resume would otherwise read that
// answer again or leave the window without it. The rows count one pair of fake servers' requests,
// so they run one after another.
func TestAHistoryCarryResumeOfAFinishedCollectionKeepsEverySavedAnswer(t *testing.T) {
	t.Parallel()
	fixture, want, _ := withHistory(t, newFixtureNamed(t, filepath.Join(t.TempDir(), "raw"), "acme-old/repo-1",
		"other/repo-2", "third/repo-3"))
	fixture.cfg.GitHubTokens = map[string]string{"acme": fixture.tokens["acme"], "acme-old": fixture.tokens["acme-old"],
		"other": fixture.tokens["other"]}
	dirs := t.TempDir()
	scoped, finished := filepath.Join(dirs, "scoped"), filepath.Join(dirs, "finished")
	fixture.refuseRuleset(true)
	fixture.withhold(true)
	fresh := fixture.cfg
	fresh.Out = scoped
	if _, err := Collect(context.Background(), fresh); err != nil {
		t.Fatalf("the collection given the scope: %v", err)
	}
	unscoped := fixture.cfg
	unscoped.Out, unscoped.HistoryScope, unscoped.HistoryScopeSHA256 = finished, "", ""
	if _, err := Collect(context.Background(), unscoped); err != nil {
		t.Fatalf("the collection without the scope: %v", err)
	}
	carried, saved := rawFiles(t, scoped), rawFiles(t, finished)
	history := []string{raw.RawCarriedHistoryFile, raw.RawHistoryScopeFile}
	for _, name := range history {
		if _, held := saved[name]; held {
			t.Fatalf("the collection without the scope wrote %s: this test means nothing", name)
		}
	}
	if lines := linesOf(carried[raw.RawCarriedHistoryFile]); len(lines) != len(want) {
		t.Fatalf("the collection given the scope carried %d lines of history, want %d", len(lines), len(want))
	}
	var savedManifest raw.RawManifest
	decodeRaw(t, saved[raw.RawManifestFile], &savedManifest)
	for _, kind := range []string{"ruleset", "pull-request", "timeline", "repository"} {
		if !slices.ContainsFunc(savedManifest.Unread, func(input window.UnreadableInput) bool { return input.Kind == kind }) {
			t.Fatalf("the saved %s lists no %s among the inputs it lacks: this test means nothing", raw.RawManifestFile, kind)
		}
	}
	if !slices.Equal(savedManifest.Renamed, []raw.RawRenamed{{From: "acme-old/repo-1", To: "acme/repo-1"}}) {
		t.Fatalf("the saved %s records the renames %v: this test means nothing", raw.RawManifestFile, savedManifest.Renamed)
	}
	for _, name := range []string{rawPath(raw.RawMergesDir, "other__repo-2.jsonl"), rawPath(raw.RawRulesetsDir, "other__repo-2", "main.json")} {
		if _, held := saved[name]; held {
			t.Fatalf("the collection wrote %s: this test means nothing", name)
		}
	}
	wantManifest := savedManifest
	wantManifest.Files = maps.Clone(savedManifest.Files)
	for _, name := range history {
		wantManifest.Files[name] = historySHA(carried[name])
	}
	manifest, err := json.MarshalIndent(wantManifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	manifest = append(manifest, '\n')
	if !bytes.Equal(manifest, carried[raw.RawManifestFile]) {
		t.Fatalf("the saved %s naming the history files is\n%s\nand the collection given the scope wrote\n%s",
			raw.RawManifestFile, manifest, carried[raw.RawManifestFile])
	}
	var wantMarker marker
	decodeRaw(t, saved[collectMarkerFile], &wantMarker)
	wantMarker.CarriedHistory, wantMarker.HistoryScope = raw.RawCarriedHistoryFile, raw.RawHistoryScopeFile
	marked, err := json.MarshalIndent(wantMarker, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	marked = append(marked, '\n')

	// One server stands for a GitHub and a Dispatch that refuse every request, as a deployment's
	// broker refuses the reads of a collection whose grant has ended.
	refusing := &served{}
	refuser := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		refusing.record(r)
		http.Error(w, `{"message":"Bad credentials: the request carries no live grant"}`, http.StatusUnauthorized)
	}))
	t.Cleanup(refuser.Close)
	fixture.refuseRuleset(false)
	fixture.withhold(false)
	later := fixture.cfg.Now().Add(24 * time.Hour)
	for _, row := range []struct {
		name             string
		refresh, refused bool
	}{
		{"a resume", false, false},
		{"a refresh of the gathered logs", true, false},
		{"a resume that every request is refused to", false, true},
		{"a refresh that every request is refused to", true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "raw")
			copyRawDir(t, finished, out)
			cfg := fixture.cfg
			cfg.Out, cfg.Resume, cfg.RefreshLogs = out, true, row.refresh
			cfg.Now = func() time.Time { return later }
			if row.refused {
				cfg.GitHubAPI, cfg.DispatchURL = refuser.URL, refuser.URL
			}
			mark, refusals := fixture.mark(), refusing.count()
			if _, err := Collect(context.Background(), cfg); err != nil {
				t.Fatalf("the resume given the scope: %v", err)
			}
			for _, sent := range slices.Concat(fixture.since(mark), refusing.since(refusals)) {
				read := "a read of an answer the directory holds"
				if strings.Contains(sent.path, "/rules/branches/") || strings.Contains(sent.path, "/rulesets/") {
					read = "a read of the merge queue's settings"
				}
				t.Errorf("the resume sent %s %s?%s, %s", sent.method, sent.path, sent.query, read)
			}
			after := rawFiles(t, out)
			for _, name := range changedFiles(saved, after) {
				if !slices.Contains(history, name) && name != raw.RawManifestFile && name != collectMarkerFile {
					t.Errorf("the resume changed %s:\n got %s\nwant %s", name, excerpt(after[name]), excerpt(saved[name]))
				}
			}
			for _, name := range history {
				if !bytes.Equal(after[name], carried[name]) {
					t.Errorf("the resume wrote %s\n%s\nwhere the collection given the scope wrote\n%s", name,
						excerpt(after[name]), excerpt(carried[name]))
				}
			}
			if !bytes.Equal(after[raw.RawManifestFile], manifest) {
				t.Errorf("the resume wrote %s\n%s\nwant the saved one naming the history files\n%s", raw.RawManifestFile,
					after[raw.RawManifestFile], manifest)
			}
			if !bytes.Equal(after[collectMarkerFile], marked) {
				t.Errorf("the resume wrote %s\n%s\nwant the saved one naming the history files\n%s", collectMarkerFile,
					after[collectMarkerFile], marked)
			}
			if _, err := raw.Build(out, raw.BuildOptions{}); err != nil {
				t.Errorf("raw.Build of the resumed directory: %v", err)
			}
		})
	}
	t.Run("a directory that lacks a file raw.json names", func(t *testing.T) {
		out := filepath.Join(t.TempDir(), "raw")
		copyRawDir(t, finished, out)
		lacked := rawPath(raw.RawTimelinesDir, raw.RepoDir("acme/repo-1"), "10.jsonl")
		removeRaw(t, out, lacked)
		held := rawFiles(t, out)
		cfg := fixture.cfg
		cfg.Out, cfg.Resume = out, true
		mark := fixture.mark()
		if _, err := Collect(context.Background(), cfg); err == nil || !strings.Contains(err.Error(), lacked) {
			t.Errorf("the resume of a directory that lacks %s gave %v, want a refusal naming it", lacked, err)
		}
		for _, sent := range fixture.since(mark) {
			t.Errorf("the refused resume sent %s %s?%s", sent.method, sent.path, sent.query)
		}
		if changed := changedFiles(held, rawFiles(t, out)); len(changed) > 0 {
			t.Errorf("the refused resume changed %v", changed)
		}
	})
}

func TestTheHistoryCarryKeepsTheAdoptionsOfItsIssuesAlone(t *testing.T) {
	t.Parallel()
	fixture, _, source := historyFixture(t)
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatal(err)
	}
	var adoptions []string
	for _, line := range linesOf(readRaw(t, fixture.cfg.Out, raw.RawCarriedHistoryFile)) {
		held, _, err := raw.ParseCarriedHistoryLine(line)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(held.Line, []byte(" joined a live tree")) {
			if held.SourceSHA256 != source {
				t.Errorf("adoption source digest = %s, want %s", held.SourceSHA256, source)
			}
			adoptions = append(adoptions, string(held.Line))
		}
	}
	if want := []string{historyQueuedRootJoined, historyClosedMemberJoined}; !slices.Equal(adoptions, want) {
		t.Fatalf("carried adoptions = %q, want exactly the scoped issues' %q", adoptions, want)
	}
	var record raw.HistoryScopeRecord
	decodeRaw(t, readRaw(t, fixture.cfg.Out, raw.RawHistoryScopeFile), &record)
	adoption := record.Coverage["adoption"]
	if got := adoption["ACME-1"]; got.Lines != 2 || !got.First.Equal(at(t, "2001-03-05T08:16:00Z")) || !got.Last.Equal(at(t, "2001-03-05T08:18:00Z")) {
		t.Errorf("adoption/ACME-1 coverage = %+v, want both joins", got)
	}
	// ACME-2 is only the tree an unscoped issue joined, and ACME-3 only the tree it came from.
	for _, issue := range []string{"ACME-2", "ACME-3", "ACME-4"} {
		if got, exists := adoption[issue]; !exists || got.Lines != 0 || !got.First.IsZero() || !got.Last.IsZero() {
			t.Errorf("adoption/%s coverage = %+v (exists=%v), want an explicit zero", issue, got, exists)
		}
	}
}

// The two adoption messages, each naming a scoped issue as its issue.
const (
	historyQueuedRootJoined = `{"time":"2001-03-05T08:16:00Z","level":"INFO","msg":"workflow: a queued root joined a live tree",` +
		`"issue":"ACME-1","tree":"ACME-9","generation":3}`
	historyClosedMemberJoined = `{"time":"2001-03-05T08:18:00Z","level":"INFO","msg":"workflow: a closed tree's member joined a live tree",` +
		`"issue":"ACME-1","tree":"ACME-9","from":"ACME-8","generation":4}`
)

const historyReachLine = `{"time":"2001-03-05T09:00:00Z","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`

func historyFixture(t *testing.T) (*fixture, []string, string) {
	t.Helper()
	return withHistory(t, newFixture(t, filepath.Join(t.TempDir(), "raw")))
}

// withHistory gives the fixture's collection gathered files of pre-reach history and the scope
// of their carry, and answers the lines the carry keeps and the sha256 of their source file.
func withHistory(t *testing.T, fixture *fixture) (*fixture, []string, string) {
	t.Helper()
	root := t.TempDir()
	want := []string{
		`{ "time":"2001-03-05T07:00:00Z", "msg":"admission: a slot held an issue whose worker had no task, so its phase is started again", "issue":"ACME-1", "generation":2 }`,
		`{"time":"2001-03-05T07:10:00Z","msg":"admission: a pass moved slots","slots":1,"cap":4,"given":[{"issue":"ACME-1","kind":"queued_root"}],"taken":[{"issue":"ACME-2","reason":"root_readmitted"}],"passed":[{"issue":"ACME-3","kind":"returning","place":1,"reason":"cap"}]}`,
		`{"time":"2001-03-05T07:20:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-9","from":"planning","to":"implementing","trigger":"planner_completed","status":"in_progress"}`,
		`{"time":"2001-03-05T07:30:00Z","msg":"workflow: design gate registered","issue":"ACME-1","artifact":"spec","version":1,"open":false}`,
		`{"time":"2001-03-05T07:40:00Z","msg":"workflow: design gate opened","issue":"ACME-1","artifact":"spec","version":1,"event":"opened"}`,
		`{"time":"2001-03-05T07:50:00Z","msg":"workflow: design gate closed","issue":"ACME-1","artifact":"spec","version":1,"event":"closed"}`,
		`{"time":"2001-03-05T08:00:00Z","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-1","status":"backlog"}`,
		"{\n  \"time\":\"2001-03-05T08:10:00Z\", \"msg\":\"admission hand-over\", \"issue\":\"ACME-1\", \"tree\":\"ACME-9\"\n}",
		// An accepted hand-over, of either consumer, and an orphan are admission messages: every
		// payload field stays, the hand-over's linger generation among them.
		`{"time":"2001-03-05T08:12:00Z","level":"INFO","msg":"admission hand-over","issue":"ACME-1","tree":"ACME-9","linger":3,"via":"outbox"}`,
		`{"time":"2001-03-05T08:14:00Z","level":"INFO","msg":"admission orphan","issue":"ACME-1","parent":"ACME-9"}`,
		historyQueuedRootJoined,
		historyClosedMemberJoined,
		`{"time":"2001-03-05T08:20:00Z","msg":"admission: slot released","issue":"ACME-1","slots":0,"cap":4}`,
	}
	// An array retains a multiline payload's exact bytes. Files are compressed so the source
	// hash must cover the complete compressed bytes, not the decompressed lines or their prefix.
	all := slices.Clone(want)
	slices.Reverse(all)
	for _, line := range want {
		all = append(all, strings.NewReplacer("ACME-1", "ACME-9", "ACME-2", "ACME-9", "ACME-3", "ACME-9").Replace(line))
	}
	all = append(all, historyReachLine,
		// An unscoped issue joining a scoped tree, from a scoped tree, is no scoped subject.
		`{"time":"2001-03-05T08:17:00Z","level":"INFO","msg":"workflow: a queued root joined a live tree","issue":"ACME-9","tree":"ACME-2","generation":2}`,
		`{"time":"2001-03-05T08:19:00Z","level":"INFO","msg":"workflow: a closed tree's member joined a live tree","issue":"ACME-9","tree":"ACME-2","from":"ACME-3","generation":2}`,
		`{"time":"2001-03-05T08:30:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-implementer","generation":2}`,
		`{"time":"2001-03-05T08:31:00Z","msg":"workflow: a parent waits on its open children","issue":"ACME-1","tree":"ACME-1","from":"planning"}`,
		`{"time":"2001-03-05T08:59:00Z","msg":"not kept","padding":"`+strings.Repeat("x", 1<<16)+`"}`)
	file := filepath.Join(root, "logs", "listed.json.gz")
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	var compressed bytes.Buffer
	zip := gzip.NewWriter(&compressed)
	if _, err := zip.Write([]byte("[" + strings.Join(all, ",\n") + "]")); err != nil {
		t.Fatal(err)
	}
	if err := zip.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, compressed.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	// The second listed source repeats each line with another member order and spelling.
	var duplicate []string
	for _, line := range want {
		var fields map[string]json.RawMessage
		decodeRaw(t, []byte(line), &fields)
		encoded, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		duplicate = append(duplicate, string(encoded))
	}
	copy := writeInput(t, filepath.Join(root, "logs"), "copy.jsonl", strings.Join(duplicate, "\n")+"\n")
	var excludedLines []string
	for _, line := range want {
		excludedLines = append(excludedLines, strings.Replace(line, `"time"`, `"unlisted":true,"time"`, 1))
	}
	// Use arrays again because one of the original payloads has multiple lines.
	excluded := writeInput(t, root, "unlisted.json", "["+strings.Join(excludedLines, ",")+"]")
	outside := writeInput(t, t.TempDir(), "listed.json", "["+strings.Join(excludedLines, ",")+"]")
	fixture.cfg.Logs = append(fixture.cfg.Logs, file, copy, excluded, outside)
	scope, err := json.Marshal(map[string]any{
		"retained_root":   root,
		"issues":          []string{"ACME-1", "ACME-2", "ACME-3", "ACME-4"},
		"union":           map[string]any{"file_list": []string{"logs/listed.json.gz", "logs/copy.jsonl", "logs/missing.jsonl.gz"}},
		"sizing_metadata": "unrelated scope fields are permitted",
	})
	if err != nil {
		t.Fatal(err)
	}
	fixture.cfg.HistoryScope = writeInput(t, t.TempDir(), "scope.json", string(scope))
	fixture.cfg.HistoryScopeSHA256 = historySHA(scope)
	return fixture, want, historySHA(compressed.Bytes())
}

func historySHA(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}
