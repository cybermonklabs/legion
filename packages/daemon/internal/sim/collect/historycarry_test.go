package collect

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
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
	for kind, count := range map[string]int{"admission": 4, "phase": 1, "gate": 3, "leave": 1} {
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

const historyReachLine = `{"time":"2001-03-05T09:00:00Z","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`

func historyFixture(t *testing.T) (*fixture, []string, string) {
	t.Helper()
	fixture := newFixture(t, filepath.Join(t.TempDir(), "raw"))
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
