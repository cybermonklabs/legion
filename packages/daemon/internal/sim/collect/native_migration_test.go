package collect

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// The four native messages an earlier parser read nothing of, as the daemon writes them.
const (
	personMsg   = "workflow: a person's decision on a tree waiting for its slot is kept for its architect's start"
	sessionMsg  = "workflow: a session's decision on a tree waiting for its slot is not kept"
	handOverMsg = "admission hand-over"
	orphanMsg   = "admission orphan"
)

// The native lines these tests restore to a collection that never read them. Within the reach:
// a person's decision of ACME-5 and a session's of ACME-9 on ACME-9's tree waiting for its slot,
// at the moment of the log's own slot taken; ACME-9's hand-over from ACME-404 at the moment of
// the log's read of #10's merge state; and ACME-9's orphan admission. Before the reach: ACME-8's
// orphan admission, which fences the physical phase the collection carried for it
// (nativeEarlyPhase).
const (
	nativePersonLine = `{"time":"2001-03-05T10:05:00Z","level":"INFO","msg":"` + personMsg + `","issue":"ACME-5",` +
		`"root":"ACME-9","ask":"ask-1","decision":"ask-answered","ref":"dispatch://ACME-5/ask/ask-1","actor":"user:person-1"}`
	nativeSessionLine = `{"time":"2001-03-05T10:05:00Z","level":"INFO","msg":"` + sessionMsg + `","issue":"ACME-9",` +
		`"root":"ACME-9","ask":"ask-2","decision":"ask-reply","ref":"dispatch://ACME-9/comment/reply-1","actor":"session:session-1"}`
	nativeHandOverLine = `{"time":"2001-03-05T11:00:00Z","level":"INFO","msg":"admission hand-over","issue":"ACME-9",` +
		`"tree":"ACME-404","linger":1}`
	nativeOrphanLine  = `{"time":"2001-03-05T12:00:00Z","level":"INFO","msg":"admission orphan","issue":"ACME-9","parent":"ACME-1"}`
	nativeEarlyOrphan = `{"time":"2001-03-05T08:00:00Z","level":"INFO","msg":"admission orphan","issue":"ACME-8","parent":"ACME-1"}`
	nativeEarlyPhase  = `{"time":"2001-03-05T07:30:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-8",` +
		`"tree":"ACME-8","from":"planning","to":"implementing","trigger":"planner_completed","status":"in_progress"}`
)

// The native lines of a legacy directory's migration, which name only issues whose events the
// directory saved: a person's decision of ACME-9 on its own tree, and ACME-9's hand-over from
// OTHERA-1, whose parent OTHERA-99 Dispatch does not have.
const (
	legacyPersonLine = `{"time":"2001-03-05T10:05:00Z","level":"INFO","msg":"` + personMsg + `","issue":"ACME-9",` +
		`"root":"ACME-9","ask":"ask-1","decision":"ask-answered","ref":"dispatch://ACME-9/ask/ask-1","actor":"user:person-1"}`
	legacyHandOverLine = `{"time":"2001-03-05T11:00:00Z","level":"INFO","msg":"admission hand-over","issue":"ACME-9",` +
		`"tree":"OTHERA-1","linger":1}`
)

// nativeChildEvent is the event of ACME-9 that names its child ACME-10, which nothing else links.
const nativeChildEvent = `{"id":902,"seq":2,"issue_key":"ACME-9","project":"ACME","type":"issue.child_created",` +
	`"actor":{"kind":"person","id":"person-1"},"created_at":"2001-03-04T09:05:00Z","payload":{"child_key":"ACME-10"}}`

// nativeExport is a log export, a Cloud Logging row each with its payload's members sorted, of
// two lines native.jsonl holds already: ACME-9's orphan admission and ACME-8's before the reach.
func nativeExport() string {
	row := func(payload, stamp string) string {
		return `{"jsonPayload":` + payload + `,"timestamp":"` + stamp + `"}` + "\n"
	}
	return row(`{"issue":"ACME-9","level":"INFO","msg":"admission orphan","parent":"ACME-1","time":"2001-03-05T12:00:00Z"}`,
		"2001-03-05T12:00:00.0001Z") +
		row(`{"issue":"ACME-8","level":"INFO","msg":"admission orphan","parent":"ACME-1","time":"2001-03-05T08:00:00Z"}`,
			"2001-03-05T08:00:00.0001Z")
}

// nativeDetail is the detail Dispatch serves of an issue the native lines' closure holds, "" for
// any other: ACME-1 blocked by ACME-404, which Dispatch does not have; ACME-5, whose detail alone
// links its parent ACME-6 and its blocker ACME-8; and ACME-6, ACME-8, ACME-9 and ACME-10, which
// link nothing.
func nativeDetail(key string) string {
	switch key {
	case "ACME-1":
		return issueReuseDetail(key, "OTHERA-1", []string{"ACME-404"})
	case "ACME-5":
		return issueReuseDetail(key, "ACME-6", []string{"ACME-8"})
	case "ACME-6", "ACME-8", "ACME-9", "ACME-10":
		return issueReuseDetail(key, "", nil)
	}
	return ""
}

// nativeEventsOf is the events Dispatch serves of those issues but ACME-1's, the fixture's own:
// ACME-5's come after the inputs' end, so its first read keeps none, and ACME-9's name its child
// ACME-10.
func nativeEventsOf(key string) (string, bool) {
	switch key {
	case "ACME-5":
		return "[" + issueReuseEvent(key, 1, "2001-03-06T09:00:00Z", "ACME-6", []string{"ACME-8"}) + "]", true
	case "ACME-6", "ACME-8", "ACME-10":
		return "[" + issueReuseEvent(key, 1, "2001-03-04T09:00:00Z", "", nil) + "]", true
	case "ACME-9":
		return "[" + issueReuseEvent(key, 1, "2001-03-04T09:00:00Z", "", nil) + "," + nativeChildEvent + "]", true
	}
	return "", false
}

// serveNativeDispatch has the fixture's Dispatch hold the issues of the native lines' closure
// beside its own, each read recorded with the fixture's: the project lists ACME-5, ACME-8, ACME-9
// and ACME-10 beside ACME-1, and ACME-6 is read as ACME-5's parent alone.
func serveNativeDispatch(t *testing.T, f *fixture) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.dispatch.record(r)
		if r.Header.Get("Authorization") != "Bearer "+fixtureDispatchToken {
			http.Error(w, `{"error":"bad credentials"}`, http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		path := r.URL.Path
		if rest, issue := strings.CutPrefix(path, "/api/v1/issues/"); issue {
			if key, events := strings.CutSuffix(rest, "/events"); events {
				if body, held := nativeEventsOf(key); held {
					fmt.Fprint(w, body)
					return
				}
			} else if detail := nativeDetail(rest); detail != "" {
				fmt.Fprint(w, detail)
				return
			}
		} else if path == "/api/v1/issues" && r.URL.Query().Get("offset") == "0" {
			fmt.Fprintf(w, `{"issues":[%s,%s,%s,%s,%s],"limit":250,"offset":0,"total":5}`, nativeDetail("ACME-1"),
				nativeDetail("ACME-5"), nativeDetail("ACME-8"), nativeDetail("ACME-9"), nativeDetail("ACME-10"))
			return
		}
		f.serveDispatch(t, w, r)
	}))
	t.Cleanup(server.Close)
	f.cfg.DispatchURL = server.URL
}

// nativeExpected is what a migration's manifest binds beside the files: its mode, the native
// lines it restores and the admissions before the reach with their counts and the file their
// first copies come from, and the closure of the issues those lines newly name, each covered
// issue's events sha256 left for bind to read from raw.json.
type nativeExpected struct {
	mode                   string
	added, preReach        []string
	addedCounts, preCounts map[string]int
	source                 string
	named                  []string
	covered                []closureOutcome
}

// clone is the expectation with slices and maps of its own, which a case may change.
func (e nativeExpected) clone() nativeExpected {
	e.added, e.preReach, e.named = slices.Clone(e.added), slices.Clone(e.preReach), slices.Clone(e.named)
	e.addedCounts, e.preCounts = maps.Clone(e.addedCounts), maps.Clone(e.preCounts)
	e.covered = slices.Clone(e.covered)
	return e
}

// nativeHarness is one finished collection of the fixture's window, collected before its native
// lines were gathered, and the migration that restores them: the fixture, the directory it
// collected, the configuration of the migration and the files it adds.
type nativeHarness struct {
	fixture   *fixture
	collected string
	migrate   Config
	native    string
	expect    nativeExpected
}

// newNativeHarness collects the fixture's window with first-read records, from the fixture's
// daemon lines and a file of ACME-8's physical phase before the reach, which the collection
// carries; its migration is given those files, native.jsonl, which holds the four native lines
// and ACME-8's orphan admission, and a log export of two of those, held to its manifest.
func newNativeHarness(t *testing.T) *nativeHarness {
	t.Helper()
	f := newFixture(t, filepath.Join(t.TempDir(), "raw"))
	serveNativeDispatch(t, f)
	f.cfg.Logs = append(slices.Clone(f.cfg.Logs), writeInput(t, t.TempDir(), "phase.jsonl", nativeEarlyPhase+"\n"))
	if _, err := Collect(context.Background(), f.cfg); err != nil {
		t.Fatalf("the collection: %v", err)
	}
	requireIssueEventKeys(t, f.cfg.Out, []string{"ACME-1", "ACME-10", "ACME-6", "ACME-8", "ACME-9", "OTHERA-1"})
	h := &nativeHarness{fixture: f, collected: f.cfg.Out}
	h.native = writeInput(t, t.TempDir(), "native.jsonl", strings.Join([]string{nativePersonLine, nativeSessionLine,
		nativeHandOverLine, nativeOrphanLine, nativeEarlyOrphan}, "\n")+"\n")
	exported := t.TempDir()
	export := writeInput(t, exported, "export.jsonl", nativeExport())
	digest := sha256.Sum256([]byte(nativeExport()))
	manifest := writeInput(t, exported, "manifest.sha256", hex.EncodeToString(digest[:])+"  export.jsonl rows=2\n")
	h.migrate = f.cfg
	h.migrate.Logs = append(slices.Clone(f.cfg.Logs), h.native, export)
	h.migrate.Manifests = []string{manifest}
	h.migrate.Resume, h.migrate.RefreshLogs = true, true
	h.expect = nativeExpected{
		mode:        nativeJournalMode,
		added:       []string{nativePersonLine, nativeSessionLine, nativeHandOverLine, nativeOrphanLine},
		addedCounts: map[string]int{personMsg: 1, sessionMsg: 1, handOverMsg: 1, orphanMsg: 1, "total": 4},
		preReach:    []string{nativeEarlyOrphan},
		preCounts:   map[string]int{handOverMsg: 0, orphanMsg: 1, "total": 1},
		source:      h.native,
		named:       []string{"ACME-404", "ACME-5", "ACME-9"},
		covered: []closureOutcome{{Key: "ACME-10", Events: 1}, {Key: "ACME-404", Missing: true}, {Key: "ACME-5"},
			{Key: "ACME-6", Events: 1}, {Key: "ACME-8", Events: 1}, {Key: "ACME-9", Events: 2}},
	}
	return h
}

// legacy is the harness of the same collection as a finished directory of an older collector,
// which holds no first-read records, and of a migration whose native lines name ACME-9 and
// OTHERA-1 alone, both of which the directory saved events of.
func (h *nativeHarness) legacy(t *testing.T) *nativeHarness {
	t.Helper()
	legacy := *h
	legacy.collected = filepath.Join(t.TempDir(), "legacy")
	copyRawDir(t, h.collected, legacy.collected)
	removeRaw(t, legacy.collected, collectIssuesFile)
	legacy.native = writeInput(t, t.TempDir(), "native.jsonl", strings.Join([]string{legacyPersonLine, nativeSessionLine,
		legacyHandOverLine, nativeOrphanLine, nativeEarlyOrphan}, "\n")+"\n")
	legacy.migrate.Logs = append(slices.Clone(h.fixture.cfg.Logs), legacy.native)
	legacy.migrate.Manifests = nil
	legacy.expect = nativeExpected{
		mode:        nativeLegacyMode,
		added:       []string{legacyPersonLine, nativeSessionLine, legacyHandOverLine, nativeOrphanLine},
		addedCounts: map[string]int{personMsg: 1, sessionMsg: 1, handOverMsg: 1, orphanMsg: 1, "total": 4},
		preReach:    []string{nativeEarlyOrphan},
		preCounts:   map[string]int{handOverMsg: 0, orphanMsg: 1, "total": 1},
		source:      legacy.native,
		named:       []string{"ACME-9", "OTHERA-1"},
		covered: []closureOutcome{{Key: "ACME-10", Events: 1}, {Key: "ACME-9", Events: 2}, {Key: "OTHERA-1", Events: 1},
			{Key: "OTHERA-99", Missing: true}},
	}
	return &legacy
}

// nativeCase is one migration of a copy of the harness's directory: the copy, the migration's
// configuration and expectation, which a case may change, and the manifest bound to both, or the
// text written in its place.
type nativeCase struct {
	dir      string
	cfg      Config
	expect   nativeExpected
	manifest nativeManifest
	text     string
}

// caseOf is a migration of a fresh copy of the harness's directory, with its manifest bound.
func (h *nativeHarness) caseOf(t *testing.T) *nativeCase {
	t.Helper()
	c := &nativeCase{dir: filepath.Join(t.TempDir(), "raw"), cfg: h.migrate, expect: h.expect.clone()}
	copyRawDir(t, h.collected, c.dir)
	c.cfg.Out = c.dir
	c.cfg.Logs = slices.Clone(h.migrate.Logs)
	c.cfg.LauncherLogs = slices.Clone(h.migrate.LauncherLogs)
	c.cfg.Manifests = slices.Clone(h.migrate.Manifests)
	c.bind(t)
	return c
}

// bind binds the case's manifest to its directory and its files as they stand now, and to its
// expectation.
func (c *nativeCase) bind(t *testing.T) {
	t.Helper()
	content := readRaw(t, c.dir, raw.RawManifestFile)
	base := sha256.Sum256(content)
	var saved raw.RawManifest
	decodeRaw(t, content, &saved)
	daemon, err := filesOf(c.cfg.Logs, nil)
	if err != nil {
		t.Fatal(err)
	}
	launcher, err := filesOf(c.cfg.LauncherLogs, signalInputFile)
	if err != nil {
		t.Fatal(err)
	}
	source, err := os.ReadFile(c.expect.source)
	if err != nil {
		t.Fatal(err)
	}
	sourceSum := sha256.Sum256(source)
	before, after := window.Duration(c.cfg.Before), window.Duration(c.cfg.After)
	c.manifest = nativeManifest{
		DiscoveryMode: c.expect.mode, SavedRawSHA256: hex.EncodeToString(base[:]),
		Project: c.cfg.Project, From: c.cfg.From, To: c.cfg.To, Before: &before, After: &after,
		SourceManifests: sourceDigestsOf(t, c.cfg.Manifests),
		DaemonSources:   sourceDigestsOf(t, daemon),
		LauncherSources: sourceDigestsOf(t, launcher),
		Added:           &nativeLines{Counts: maps.Clone(c.expect.addedCounts), Lines: nativeLinesOf(t, c.expect.added, "")},
		PreReach: &nativeLines{Counts: maps.Clone(c.expect.preCounts),
			Lines: nativeLinesOf(t, c.expect.preReach, hex.EncodeToString(sourceSum[:]))},
		Closure: &nativeClosure{Named: slices.Clone(c.expect.named), Covered: []closureOutcome{}},
	}
	for _, outcome := range c.expect.covered {
		if outcome.Events > 0 {
			outcome.EventsSHA256 = saved.Files[rawPath(raw.RawEventsDir, outcome.Key+".jsonl")]
		}
		c.manifest.Closure.Covered = append(c.manifest.Closure.Covered, outcome)
	}
}

// manifestFile writes the case's manifest, or the text that stands in its place, and answers its
// path.
func (c *nativeCase) manifestFile(t *testing.T) string {
	t.Helper()
	text := c.text
	if text == "" {
		encoded, err := json.MarshalIndent(c.manifest, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		text = string(encoded) + "\n"
	}
	return writeInput(t, t.TempDir(), "native-manifest.json", text)
}

// migrate runs the case's migration, with its standard error in stderr.
func (c *nativeCase) migrate(t *testing.T, stderr *bytes.Buffer) (Collected, error) {
	t.Helper()
	cfg := c.cfg
	cfg.NativeEvidenceManifest = c.manifestFile(t)
	if stderr != nil {
		cfg.Stderr = stderr
	}
	return Collect(context.Background(), cfg)
}

// sourceDigestsOf is each file as a manifest's inventory lists it: its absolute path and the
// sha256 of its bytes.
func sourceDigestsOf(t *testing.T, files []string) []sourceDigest {
	t.Helper()
	digests := []sourceDigest{}
	for _, file := range files {
		path, err := filepath.Abs(file)
		if err != nil {
			t.Fatal(err)
		}
		content, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(content)
		digests = append(digests, sourceDigest{Path: path, SHA256: hex.EncodeToString(sum[:])})
	}
	return digests
}

// nativeLinesOf is each line as a manifest lists it: its message, its identity and the sha256 of
// its bytes, and source, the sha256 of the file of its first copy, where it is a line before the
// reach.
func nativeLinesOf(t *testing.T, lines []string, source string) []nativeLine {
	t.Helper()
	listed := []nativeLine{}
	for _, line := range lines {
		parsed, err := raw.ParseLogLine([]byte(line))
		if err != nil || parsed == nil {
			t.Fatalf("%s reads as %v (%v)", line, parsed, err)
		}
		identity, err := lineIdentity([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		payload := sha256.Sum256([]byte(line))
		listed = append(listed, nativeLine{Class: parsed.Head().Msg, Identity: hex.EncodeToString(identity[:]),
			PayloadSHA256: hex.EncodeToString(payload[:]), SourceSHA256: source})
	}
	return listed
}

// sha256Of is the sha256 of a file's bytes, as lower-case hex.
func sha256Of(t *testing.T, file string) string {
	t.Helper()
	content, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

// resave writes one saved input of a finished directory anew, and its sha256 into raw.json, as a
// collection that had saved those bytes would have recorded them.
func resave(t *testing.T, dir, name string, content []byte) {
	t.Helper()
	writeRaw(t, dir, name, content)
	var saved raw.RawManifest
	decodeRaw(t, readRaw(t, dir, raw.RawManifestFile), &saved)
	sum := sha256.Sum256(content)
	saved.Files[name] = hex.EncodeToString(sum[:])
	rewriteRawManifest(t, dir, saved)
}

// rewriteRawManifest writes raw.json of the directory as a collection writes it.
func rewriteRawManifest(t *testing.T, dir string, saved raw.RawManifest) {
	t.Helper()
	encoded, err := json.MarshalIndent(saved, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeRaw(t, dir, raw.RawManifestFile, append(encoded, '\n'))
}

// dropIssueRecord takes the first-read record of key out of the directory's collect-issues.jsonl.
func dropIssueRecord(t *testing.T, dir, key string) {
	t.Helper()
	content := string(readRaw(t, dir, collectIssuesFile))
	var kept strings.Builder
	dropped := false
	for _, line := range strings.SplitAfter(content, "\n") {
		if strings.HasPrefix(line, `{"issue":{"key":"`+key+`",`) {
			dropped = true
			continue
		}
		kept.WriteString(line)
	}
	if !dropped {
		t.Fatalf("%s holds no first-read record of %s:\n%s", collectIssuesFile, key, content)
	}
	writeRaw(t, dir, collectIssuesFile, []byte(kept.String()))
}

// seedCutWrites leaves in the directory what a stop cuts: a part of an events file, a walk
// record cut inside its line and, where the directory holds first-read records, one of those cut
// too. A refused migration must leave each of them as it stands.
func seedCutWrites(t *testing.T, dir string) {
	t.Helper()
	writeRaw(t, dir, "events/ACME-1.cut.part", []byte(`{"seq":`))
	writeRaw(t, dir, collectWalkFile, []byte(`{"repo":"acme/repo-1","pull":`))
	journal := filepath.Join(dir, collectIssuesFile)
	if _, err := os.Stat(journal); errors.Is(err, fs.ErrNotExist) {
		return
	}
	appendTo(t, journal, `{"issue":{"key":"ACME-`)
}

// copyInto is a copy of the gathered file in a directory of the test's own.
func copyInto(t *testing.T, file string) string {
	t.Helper()
	content, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return writeInput(t, t.TempDir(), filepath.Base(file), string(content))
}

// A collection whose gathered lines an earlier parser read lacks the lines of the four native
// messages it omitted. A migration under a manifest that binds the finished directory, its window,
// every file given and each restored line restores them to log.jsonl, at their moments after the
// log's lines of the same moment and in the order the files give them, each once and as the first
// copy's bytes stand. The admission before the reach stays out of the log and fences the physical
// phase the collection carried, which the migration reports with the line that fenced it. Every
// answer of Dispatch and GitHub and every git verdict stays byte for byte, the migration sends
// Dispatch nothing and reads no held GitHub answer again, and the directory's window inputs and
// recorded work are those a fresh collection of the same files writes. An ordinary resume then
// carries the migrated directory on.
func TestANativeEvidenceMigrationRestoresTheFourNativeMessagesOfAFinishedCollection(t *testing.T) {
	t.Parallel()
	h := newNativeHarness(t)
	c := h.caseOf(t)
	before := rawFiles(t, c.dir)
	var stderr bytes.Buffer
	mark, commands := h.fixture.mark(), len(h.fixture.gitCommands())
	collected, err := c.migrate(t, &stderr)
	if err != nil {
		t.Fatalf("the migration: %v", err)
	}
	after := rawFiles(t, c.dir)

	lines := strings.Split(strings.TrimSuffix(string(before[raw.RawLogFile]), "\n"), "\n")
	if len(lines) != 6 {
		t.Fatalf("the collected log holds %d lines, where the fixture's window holds 6:\n%s", len(lines),
			before[raw.RawLogFile])
	}
	want := slices.Insert(slices.Clone(lines), 5, nativeOrphanLine)
	want = slices.Insert(want, 3, nativeHandOverLine)
	want = slices.Insert(want, 2, nativePersonLine, nativeSessionLine)
	if got := string(after[raw.RawLogFile]); got != strings.Join(want, "\n")+"\n" {
		t.Errorf("the migrated %s is\n%s\nwant\n%s", raw.RawLogFile, got, strings.Join(want, "\n"))
	}
	if changed := changedFiles(before, after); !slices.Equal(changed, []string{raw.RawCarriedPhasesFile,
		collectMarkerFile, raw.RawLogFile, raw.RawManifestFile}) {
		t.Errorf("the migration changed %v, want the log, the phase carry, their digests in %s and %s alone",
			changed, raw.RawManifestFile, collectMarkerFile)
	}
	var carried raw.SourcedLine
	decodeRaw(t, bytes.TrimSpace(before[raw.RawCarriedPhasesFile]), &carried)
	if string(carried.Line) != nativeEarlyPhase {
		t.Fatalf("the collection carried %s, want ACME-8's phase before the reach", before[raw.RawCarriedPhasesFile])
	}
	if len(after[raw.RawCarriedPhasesFile]) != 0 {
		t.Errorf("the migration still carries %s, which ACME-8's admission before the reach fences",
			after[raw.RawCarriedPhasesFile])
	}

	report := collected.NativeMigration
	if report == nil {
		t.Fatal("the migration reported nothing of what it restored")
	}
	if report.Mode != nativeJournalMode || !maps.Equal(report.Added, h.expect.addedCounts) ||
		!maps.Equal(report.PreReach, h.expect.preCounts) || !slices.Equal(report.Named, h.expect.named) ||
		!slices.Equal(report.Covered, []string{"ACME-10", "ACME-404", "ACME-5", "ACME-6", "ACME-8", "ACME-9"}) {
		t.Errorf("the migration reported %+v", report)
	}
	nativeSum := sha256Of(t, h.native)
	if len(report.Phases) != 1 || report.Phases[0].Issue != "ACME-8" || report.Phases[0].After != nil ||
		!bytes.Equal(bytes.TrimSpace(before[raw.RawCarriedPhasesFile]), report.Phases[0].Before) ||
		!strings.Contains(report.Phases[0].Why, nativeEarlyOrphan) || !strings.Contains(report.Phases[0].Why, nativeSum) {
		t.Errorf("the migration reported the carry changes %+v, want ACME-8's phase fenced by its orphan admission "+
			"in the file of sha256 %s", report.Phases, nativeSum)
	}
	for _, says := range []string{"restored 4 native lines", "counted 1 admission lines before the reach",
		"no longer carries the phase", nativeEarlyOrphan, nativeSum} {
		if !strings.Contains(stderr.String(), says) {
			t.Errorf("the migration said\n%s\nwant %q in it", stderr.String(), says)
		}
	}

	for _, sent := range h.fixture.dispatch.since(mark.dispatch) {
		t.Errorf("the migration sent Dispatch %s %s?%s", sent.method, sent.path, sent.query)
	}
	for _, sent := range h.fixture.github.since(mark.github) {
		if name := answeredFile(sent); name != "" {
			if _, held := before[name]; held {
				t.Errorf("the migration read %s?%s again, whose answer the directory held as %s", sent.path, sent.query, name)
			}
		}
	}
	if merges := mergeCommands(h.fixture.gitCommands()[commands:]); len(merges) > 0 {
		t.Errorf("the migration made the merges %v, whose verdicts the directory held", merges)
	}

	w, err := raw.Build(c.dir, raw.BuildOptions{})
	if err != nil {
		t.Fatalf("raw.Build of the migrated directory: %v", err)
	}
	if root := w.Issues["ACME-9"]; root == nil || len(root.Timeline.QueuedDecisions) != 2 {
		t.Errorf("the migrated window lost ACME-9's queued decisions: %+v", root)
	}

	fresh := h.migrate
	fresh.Out, fresh.Resume, fresh.RefreshLogs = filepath.Join(t.TempDir(), "fresh"), false, false
	if _, err := Collect(context.Background(), fresh); err != nil {
		t.Fatalf("a fresh collection of the migration's files: %v", err)
	}
	if control := readRaw(t, fresh.Out, raw.RawLogFile); !bytes.Equal(after[raw.RawLogFile], control) {
		t.Errorf("the migrated log is not the one a fresh collection of the same files writes:\n%s", control)
	}
	var migrated, control raw.RawManifest
	decodeRaw(t, after[raw.RawManifestFile], &migrated)
	decodeRaw(t, readRaw(t, fresh.Out, raw.RawManifestFile), &control)
	migratedWork, err := raw.ReadWork(c.dir, migrated)
	if err != nil {
		t.Fatal(err)
	}
	controlWork, err := raw.ReadWork(fresh.Out, control)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(migratedWork, controlWork) {
		t.Errorf("the migrated directory's recorded work is\n  %+v\nand a fresh collection's\n  %+v", migratedWork, controlWork)
	}
	// A fresh collection carries no phase and writes no carry; the migrated directory owns its
	// emptied one.
	inputs := maps.Clone(migrated.Files)
	delete(inputs, raw.RawCarriedPhasesFile)
	if !maps.Equal(inputs, control.Files) {
		t.Errorf("the migrated window's inputs are\n  %v\nand a fresh collection's\n  %v", inputs, control.Files)
	}

	resume := h.migrate
	resume.Out, resume.RefreshLogs = c.dir, false
	if _, err := Collect(context.Background(), resume); err != nil {
		t.Fatalf("an ordinary resume of the migrated collection: %v", err)
	}
	if got := readRaw(t, c.dir, raw.RawLogFile); !bytes.Equal(got, after[raw.RawLogFile]) {
		t.Errorf("the ordinary resume wrote the log\n%s\nwhere the migration left\n%s", got, after[raw.RawLogFile])
	}
}

// A finished directory of an older collector holds no first-read records. A manifest that names
// the legacy mode migrates it all the same, proving the closure of every issue the restored lines
// name from the saved events alone: ACME-9's child, which only its events name, and OTHERA-1's
// parent, which raw.json lists among the ancestors Dispatch does not have. The migration says
// which totals and links such a directory never recorded, and sends Dispatch nothing.
func TestANativeEvidenceMigrationOfAFinishedLegacyDirectoryRestsOnItsSavedEvents(t *testing.T) {
	t.Parallel()
	h := newNativeHarness(t).legacy(t)
	c := h.caseOf(t)
	before := rawFiles(t, c.dir)
	var stderr bytes.Buffer
	mark := h.fixture.mark()
	collected, err := c.migrate(t, &stderr)
	if err != nil {
		t.Fatalf("the migration: %v", err)
	}
	after := rawFiles(t, c.dir)
	lines := strings.Split(strings.TrimSuffix(string(before[raw.RawLogFile]), "\n"), "\n")
	if len(lines) != 6 {
		t.Fatalf("the collected log holds %d lines, where the fixture's window holds 6", len(lines))
	}
	want := slices.Insert(slices.Clone(lines), 5, nativeOrphanLine)
	want = slices.Insert(want, 3, legacyHandOverLine)
	want = slices.Insert(want, 2, legacyPersonLine, nativeSessionLine)
	if got := string(after[raw.RawLogFile]); got != strings.Join(want, "\n")+"\n" {
		t.Errorf("the migrated %s is\n%s\nwant\n%s", raw.RawLogFile, got, strings.Join(want, "\n"))
	}
	if changed := changedFiles(before, after); !slices.Equal(changed, []string{raw.RawCarriedPhasesFile,
		collectMarkerFile, raw.RawLogFile, raw.RawManifestFile}) {
		t.Errorf("the migration changed %v", changed)
	}
	report := collected.NativeMigration
	if report == nil || report.Mode != nativeLegacyMode || !slices.Equal(report.Named, []string{"ACME-9", "OTHERA-1"}) ||
		!slices.Equal(report.Covered, []string{"ACME-10", "ACME-9", "OTHERA-1", "OTHERA-99"}) || len(report.Phases) != 1 {
		t.Errorf("the migration reported %+v", report)
	}
	if !collected.IssueTotalsUnavailable {
		t.Error("the migration of a legacy directory claimed its issue totals")
	}
	for _, says := range []string{"holds no first-read records", "saved events alone", "no longer carries the phase"} {
		if !strings.Contains(stderr.String(), says) {
			t.Errorf("the migration said\n%s\nwant %q in it", stderr.String(), says)
		}
	}
	for _, sent := range h.fixture.dispatch.since(mark.dispatch) {
		t.Errorf("the migration sent Dispatch %s %s?%s", sent.method, sent.path, sent.query)
	}
}

// A migration writes raw.json again, so the saved base its manifest bound is no more: the same
// manifest given again is refused by that base before any write or request, and the lines the
// first migration restored stand in the log once each.
func TestASecondNativeEvidenceMigrationWithTheSameManifestIsRefusedByItsSavedBase(t *testing.T) {
	t.Parallel()
	h := newNativeHarness(t)
	c := h.caseOf(t)
	if _, err := c.migrate(t, nil); err != nil {
		t.Fatalf("the first migration: %v", err)
	}
	migrated := rawFiles(t, c.dir)
	mark := h.fixture.mark()
	_, err := c.migrate(t, nil)
	if err == nil {
		t.Fatal("the second migration with the same manifest ran")
	}
	for _, says := range []string{raw.RawManifestFile + " of sha256 " + c.manifest.SavedRawSHA256, "wrote nothing"} {
		if !strings.Contains(err.Error(), says) {
			t.Errorf("the second migration was refused with\n%v\nwant %q in it", err, says)
		}
	}
	for _, sent := range h.fixture.since(mark) {
		t.Errorf("the refused migration sent %s %s?%s", sent.method, sent.path, sent.query)
	}
	if changed := changedFiles(migrated, rawFiles(t, c.dir)); len(changed) > 0 {
		t.Errorf("the refused migration changed %v", changed)
	}
	for _, line := range h.expect.added {
		if count := strings.Count(string(migrated[raw.RawLogFile]), line+"\n"); count != 1 {
			t.Errorf("the log holds %d copies of %s", count, line)
		}
	}
}

// A migration keeps every answer of GitHub the finished directory holds, the merge queue's
// settings among them, which an ordinary resume reads again. Where GitHub now serves other
// settings than the saved ones, refusing the ruleset it served the collection and answering at a
// later moment, the migration sends none of the settings requests and keeps the saved settings
// file byte for byte, its sha256 in raw.json the saved one. A branch whose settings the directory
// holds no file of, since GitHub had no rules of it, is read no more than the others: the
// migration writes no settings file of it and lists the input the collection could not read as
// raw.json listed it. The rows count one fake GitHub's requests, so they run one after another.
func TestANativeEvidenceMigrationKeepsTheSavedQueueSettings(t *testing.T) {
	t.Parallel()
	h := newNativeHarness(t)
	settings := rawPath(raw.RawRulesetsDir, raw.RepoDir("acme/repo-1"), "main.json")
	noRules := window.UnreadableInput{Kind: "branch-rules", Subject: "acme/repo-1:main", Reason: "http-404",
		Detail: "GitHub has no rules of the branch"}
	h.fixture.refuseRuleset(true)
	later := h.migrate.Now().Add(24 * time.Hour)
	for _, row := range []struct {
		name  string
		saved bool
	}{{"the directory holds the settings", true}, {"the directory holds no settings of the branch", false}} {
		t.Run(row.name, func(t *testing.T) {
			c := h.caseOf(t)
			c.cfg.Now = func() time.Time { return later }
			if !row.saved {
				removeRaw(t, c.dir, settings)
				var saved raw.RawManifest
				decodeRaw(t, readRaw(t, c.dir, raw.RawManifestFile), &saved)
				delete(saved.Files, settings)
				saved.Unread = append(saved.Unread, noRules)
				rewriteRawManifest(t, c.dir, saved)
				c.bind(t)
			}
			before := rawFiles(t, c.dir)
			var saved raw.RawManifest
			decodeRaw(t, before[raw.RawManifestFile], &saved)
			if _, held := before[settings]; held != row.saved {
				t.Fatalf("the directory holding %s is %v, want %v: this test means nothing", settings, held, row.saved)
			}
			mark := h.fixture.mark()
			collected, err := c.migrate(t, nil)
			if err != nil {
				t.Fatalf("the migration: %v", err)
			}
			for _, sent := range h.fixture.github.since(mark.github) {
				if strings.Contains(sent.path, "/rules/branches/") || strings.Contains(sent.path, "/rulesets/") {
					t.Errorf("the migration sent GitHub %s %s, a read of the merge queue's settings", sent.method, sent.path)
				}
			}
			after := rawFiles(t, c.dir)
			var migrated raw.RawManifest
			decodeRaw(t, after[raw.RawManifestFile], &migrated)
			isSettings := func(input window.UnreadableInput) bool {
				return input.Kind == "branch-rules" || input.Kind == "ruleset"
			}
			if row.saved {
				if !bytes.Equal(after[settings], before[settings]) {
					t.Errorf("the migration wrote %s\n%s\nwhere the directory held\n%s", settings, after[settings],
						before[settings])
				}
				if got, want := migrated.Files[settings], saved.Files[settings]; got != want {
					t.Errorf("the migrated %s gives %s the sha256 %q, where the saved one gives %q", raw.RawManifestFile,
						settings, got, want)
				}
				if slices.ContainsFunc(migrated.Unread, isSettings) || slices.ContainsFunc(collected.Unread, isSettings) {
					t.Errorf("the migration lists among the inputs it lacks %+v, a read of the settings among them",
						migrated.Unread)
				}
				return
			}
			if content, wrote := after[settings]; wrote {
				t.Errorf("the migration wrote %s, of which the directory held none:\n%s", settings, content)
			}
			if digest, named := migrated.Files[settings]; named {
				t.Errorf("the migrated %s names %s, of sha256 %s", raw.RawManifestFile, settings, digest)
			}
			if !slices.Contains(migrated.Unread, noRules) || !slices.Contains(collected.Unread, noRules) {
				t.Errorf("the migration lists among the inputs it lacks %+v, and not %+v, which the saved %s lists",
					migrated.Unread, noRules, raw.RawManifestFile)
			}
		})
	}
}

// nativeRefusal is a migration its preflight refuses: what the case changes of the directory,
// the files or the manifest, and what the refusal says.
type nativeRefusal struct {
	name   string
	change func(t *testing.T, c *nativeCase)
	says   []string
}

// refuses runs each refusal on a copy of the harness's directory that holds a part file and cut
// records besides: each is refused naming what differs, sends no request, and leaves every file of
// the directory as it stood. The rows count one pair of fake servers' requests, so they run one
// after another.
func (h *nativeHarness) refuses(t *testing.T, rows []nativeRefusal) {
	t.Helper()
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			c := h.caseOf(t)
			row.change(t, c)
			seedCutWrites(t, c.dir)
			held := rawFiles(t, c.dir)
			mark := h.fixture.mark()
			_, err := c.migrate(t, nil)
			if err == nil {
				t.Fatal("the migration ran, and it is one to refuse")
			}
			for _, says := range row.says {
				if !strings.Contains(err.Error(), says) {
					t.Errorf("the migration was refused with\n%v\nwant %q in it", err, says)
				}
			}
			for _, sent := range h.fixture.since(mark) {
				t.Errorf("the refused migration sent %s %s?%s", sent.method, sent.path, sent.query)
			}
			if changed := changedFiles(held, rawFiles(t, c.dir)); len(changed) > 0 {
				t.Errorf("the refused migration changed %v of the directory", changed)
			}
		})
	}
}

// A migration restores the four native messages and nothing else, of the finished directory and
// the files its manifest binds alone, and the saved directory must prove the discovery closure
// of each issue those lines newly name. Each other case is refused before any write or request:
// an added line of other work; a line of the log the files lack or give otherwise; a source file
// missing, not listed, unlisted, reordered or changed, a manifest of them or a launcher file
// changed; another saved base, project or span; a finished directory that lacks a file its
// raw.json names; the legacy mode on a directory with first-read records, or one that did not
// finish; added lines or admissions before the reach other than those the files give; a newly
// named issue, a blocker or parent its first-read detail alone links, or a child its events alone
// name, with no first-read record; events that no longer match raw.json, are cut short or do not
// parse; a declared closure other than the saved one; and a manifest with a field it does not
// know or a value after it.
func TestANativeEvidenceMigrationRefusesWhatItsManifestDoesNotBind(t *testing.T) {
	t.Parallel()
	h := newNativeHarness(t)
	zeros := strings.Repeat("0", 64)
	daemonLog := h.fixture.cfg.Logs[0]
	h.refuses(t, []nativeRefusal{
		{
			name: "an added slot release, which is no native line",
			change: func(t *testing.T, c *nativeCase) {
				c.cfg.Logs = append(c.cfg.Logs, writeInput(t, t.TempDir(), "released.jsonl",
					`{"time":"2001-03-05T11:50:00Z","level":"INFO","msg":"admission: slot released","issue":"ACME-1","slots":0,"cap":4}`+"\n"))
				c.bind(t)
			},
			says: []string{`"admission: slot released" at 2001-03-05T11:50:00Z`, "--native-evidence-manifest restores",
				"--verdicts-from"},
		},
		{
			name: "an added phase move",
			change: func(t *testing.T, c *nativeCase) {
				c.cfg.Logs = append(c.cfg.Logs, writeInput(t, t.TempDir(), "moved.jsonl",
					`{"time":"2001-03-05T11:15:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1",`+
						`"tree":"ACME-1","from":"implementing","to":"testing","trigger":"implementation_ready","status":"in_progress"}`+"\n"))
				c.bind(t)
			},
			says: []string{`"workflow: phase changed" at 2001-03-05T11:15:00Z`, "the files give lines it does not hold"},
		},
		{
			name: "a line of the log the files no longer give",
			change: func(t *testing.T, c *nativeCase) {
				content := string(readRawFile(t, daemonLog))
				var kept []string
				for _, line := range strings.Split(strings.TrimSuffix(content, "\n"), "\n") {
					if !strings.Contains(line, "left the merge queue") {
						kept = append(kept, line)
					}
				}
				c.cfg.Logs[0] = writeInput(t, t.TempDir(), "daemon.jsonl", strings.Join(kept, "\n")+"\n")
				c.bind(t)
			},
			says: []string{"it holds lines no file given holds", "at 2001-03-05T11:30:00Z"},
		},
		{
			name: "a line of the log the files give otherwise",
			change: func(t *testing.T, c *nativeCase) {
				content := string(readRawFile(t, daemonLog))
				read10 := `"mergeable":"MERGEABLE","mergeState":"clean","readAt":"2001-03-05T11:00:00Z"`
				if !strings.Contains(content, read10) {
					t.Fatalf("the daemon's lines hold no read of #10's merge state answered %s", read10)
				}
				c.cfg.Logs[0] = writeInput(t, t.TempDir(), "daemon.jsonl", strings.Replace(content, read10,
					`"mergeable":"CONFLICTING","mergeState":"dirty","readAt":"2001-03-05T11:00:00Z"`, 1))
				c.bind(t)
			},
			says: []string{`"workflow: GitHub's merge state of a pull request was read" at 2001-03-05T11:00:00Z`},
		},
		{
			name: "a source file that is missing",
			change: func(t *testing.T, c *nativeCase) {
				c.cfg.Logs = append(c.cfg.Logs, filepath.Join(t.TempDir(), "gone.jsonl"))
			},
			says: []string{"cannot be listed", "gone.jsonl"},
		},
		{
			name:   "a source file the manifest lists that the collection is not given",
			change: func(t *testing.T, c *nativeCase) { c.cfg.Logs = c.cfg.Logs[:len(c.cfg.Logs)-1] },
			says:   []string{"daemonSources", "export.jsonl at 4"},
		},
		{
			name: "a source file the manifest does not list",
			change: func(t *testing.T, c *nativeCase) {
				c.cfg.Logs = append(c.cfg.Logs, copyInto(t, daemonLog))
			},
			says: []string{"daemonSources", "at 5, past the 4 files it lists"},
		},
		{
			name: "a source file whose bytes changed",
			change: func(t *testing.T, c *nativeCase) {
				native := copyInto(t, h.native)
				c.cfg.Logs[2], c.expect.source = native, native
				c.bind(t)
				appendTo(t, native, "\n")
			},
			says: []string{"daemonSources are not the files read", "the file read has"},
		},
		{
			name: "source files in another order",
			change: func(t *testing.T, c *nativeCase) {
				c.cfg.Logs[2], c.cfg.Logs[3] = c.cfg.Logs[3], c.cfg.Logs[2]
			},
			says: []string{"daemonSources", "native.jsonl at 3"},
		},
		{
			name: "a manifest of the source files whose bytes changed",
			change: func(t *testing.T, c *nativeCase) {
				exported := t.TempDir()
				c.cfg.Logs[3] = writeInput(t, exported, "export.jsonl", string(readRawFile(t, c.cfg.Logs[3])))
				c.cfg.Manifests[0] = writeInput(t, exported, "manifest.sha256", string(readRawFile(t, c.cfg.Manifests[0])))
				c.bind(t)
				appendTo(t, c.cfg.Manifests[0], "\n")
			},
			says: []string{"sourceManifests"},
		},
		{
			name: "a launcher file whose bytes changed",
			change: func(t *testing.T, c *nativeCase) {
				c.cfg.LauncherLogs = []string{copyInto(t, c.cfg.LauncherLogs[0])}
				c.bind(t)
				appendTo(t, c.cfg.LauncherLogs[0], "\n")
			},
			says: []string{"launcherSources are not the files read"},
		},
		{
			name:   "another saved base",
			change: func(t *testing.T, c *nativeCase) { c.manifest.SavedRawSHA256 = zeros },
			says:   []string{raw.RawManifestFile + " of sha256 " + zeros},
		},
		{
			name:   "another project",
			change: func(t *testing.T, c *nativeCase) { c.manifest.Project = "ACMEB" },
			says:   []string{"it binds ACMEB"},
		},
		{
			name:   "another span",
			change: func(t *testing.T, c *nativeCase) { c.manifest.To = c.manifest.To.Add(time.Hour) },
			says:   []string{"2001-03-05T14:00:00Z"},
		},
		{
			name: "a finished directory that lacks a file its raw.json names",
			change: func(t *testing.T, c *nativeCase) {
				removeRaw(t, c.dir, rawPath(raw.RawRulesetsDir, raw.RepoDir("acme/repo-1"), "main.json"))
			},
			says: []string{"does not hold 1 of the files its " + raw.RawManifestFile + " names",
				"rulesets/acme__repo-1/main.json"},
		},
		{
			name:   "the legacy mode on a directory with first-read records",
			change: func(t *testing.T, c *nativeCase) { c.manifest.DiscoveryMode = nativeLegacyMode },
			says:   []string{nativeLegacyMode, "holds " + collectIssuesFile},
		},
		{
			name:   "a directory whose collection did not finish",
			change: func(t *testing.T, c *nativeCase) { removeRaw(t, c.dir, raw.RawManifestFile) },
			says:   []string{"holds no " + raw.RawManifestFile + " of a collection that finished"},
		},
		{
			name: "an added line the manifest does not count",
			change: func(t *testing.T, c *nativeCase) {
				c.manifest.Added.Counts[orphanMsg], c.manifest.Added.Counts["total"] = 0, 3
			},
			says: []string{"its added lines"},
		},
		{
			name:   "an added line of other bytes",
			change: func(t *testing.T, c *nativeCase) { c.manifest.Added.Lines[0].PayloadSHA256 = zeros },
			says:   []string{"its added lines", "and the files give"},
		},
		{
			name: "no admission before the reach",
			change: func(t *testing.T, c *nativeCase) {
				c.manifest.PreReach = &nativeLines{Counts: map[string]int{handOverMsg: 0, orphanMsg: 0, "total": 0},
					Lines: []nativeLine{}}
			},
			says: []string{"preReachAdmissions"},
		},
		{
			name:   "an admission before the reach from another source",
			change: func(t *testing.T, c *nativeCase) { c.manifest.PreReach.Lines[0].SourceSHA256 = zeros },
			says:   []string{"preReachAdmissions", zeros},
		},
		{
			name:   "a newly named issue with no first-read record",
			change: func(t *testing.T, c *nativeCase) { dropIssueRecord(t, c.dir, "ACME-9") },
			says:   []string{"first-read record", "of ACME-9"},
		},
		{
			name:   "a blocker only the first-read detail links, with no first-read record",
			change: func(t *testing.T, c *nativeCase) { dropIssueRecord(t, c.dir, "ACME-8") },
			says:   []string{"first-read record", "of ACME-8"},
		},
		{
			name:   "a child only an event's child_key names, with no first-read record",
			change: func(t *testing.T, c *nativeCase) { dropIssueRecord(t, c.dir, "ACME-10") },
			says:   []string{"first-read record", "of ACME-10"},
		},
		{
			name:   "a parent only the first-read detail names, with no first-read record",
			change: func(t *testing.T, c *nativeCase) { dropIssueRecord(t, c.dir, "ACME-6") },
			says:   []string{"first-read record", "of ACME-6"},
		},
		{
			name:   "saved events whose bytes no longer match raw.json",
			change: func(t *testing.T, c *nativeCase) { appendTo(t, filepath.Join(c.dir, "events", "ACME-9.jsonl"), "\n") },
			says:   []string{"events/ACME-9.jsonl does not match the sha256"},
		},
		{
			name: "saved events cut short at a line's end",
			change: func(t *testing.T, c *nativeCase) {
				first, _, _ := strings.Cut(string(readRaw(t, c.dir, "events/ACME-9.jsonl")), "\n")
				resave(t, c.dir, "events/ACME-9.jsonl", []byte(first+"\n"))
				c.bind(t)
			},
			says: []string{"holds 1 events of ACME-9", "records 2"},
		},
		{
			name: "saved events that do not parse",
			change: func(t *testing.T, c *nativeCase) {
				resave(t, c.dir, "events/ACME-9.jsonl", []byte(`{"seq":`+"\n"))
				c.bind(t)
			},
			says: []string{"an event of ACME-9"},
		},
		{
			name: "a closure that gives a missing issue events",
			change: func(t *testing.T, c *nativeCase) {
				for i, outcome := range c.manifest.Closure.Covered {
					if outcome.Key == "ACME-404" {
						c.manifest.Closure.Covered[i] = closureOutcome{Key: outcome.Key, Events: 1, EventsSHA256: zeros}
					}
				}
			},
			says: []string{"discoveryClosure", "ACME-404 missing"},
		},
		{
			name:   "a closure that names other newly named issues",
			change: func(t *testing.T, c *nativeCase) { c.manifest.Closure.Named = []string{"ACME-5", "ACME-9"} },
			says:   []string{"discoveryClosure", "newly named"},
		},
		{
			name: "a manifest with a field it does not know",
			change: func(t *testing.T, c *nativeCase) {
				encoded, err := json.Marshal(c.manifest)
				if err != nil {
					t.Fatal(err)
				}
				c.text = strings.Replace(string(encoded), "{", `{"extra":1,`, 1)
			},
			says: []string{`unknown field "extra"`},
		},
		{
			name: "a manifest with a value after it",
			change: func(t *testing.T, c *nativeCase) {
				encoded, err := json.Marshal(c.manifest)
				if err != nil {
					t.Fatal(err)
				}
				c.text = string(encoded) + "\n{}\n"
			},
			says: []string{"more than one JSON value"},
		},
	})
}

// The legacy mode holds a finished directory of an older collector to its saved events alone,
// and is refused all the same before any write or request: on a directory with no raw.json, or
// one holding a part of collect-issues.jsonl; under a manifest of the first-read mode; and where
// a named issue, a blocker or child its events name, or an ancestor raw.json does not list as
// missing has no events file raw.json names, or where saved events no longer match raw.json.
func TestANativeEvidenceMigrationOfALegacyDirectoryRefusesAnUnprovedClosure(t *testing.T) {
	t.Parallel()
	h := newNativeHarness(t).legacy(t)
	ninth := func(t *testing.T, c *nativeCase, blocked []string, child string) {
		t.Helper()
		events := issueReuseEvent("ACME-9", 1, "2001-03-04T09:00:00Z", "", blocked) + "\n" +
			strings.Replace(nativeChildEvent, `"child_key":"ACME-10"`, `"child_key":"`+child+`"`, 1) + "\n"
		resave(t, c.dir, "events/ACME-9.jsonl", []byte(events))
		c.bind(t)
	}
	h.refuses(t, []nativeRefusal{
		{
			name:   "a manifest of the first-read mode",
			change: func(t *testing.T, c *nativeCase) { c.manifest.DiscoveryMode = nativeJournalMode },
			says:   []string{nativeJournalMode, "holds no " + collectIssuesFile},
		},
		{
			name: "a part of collect-issues.jsonl",
			change: func(t *testing.T, c *nativeCase) {
				writeRaw(t, c.dir, collectIssuesFile+".123"+partSuffix, []byte(`{"discovery":`))
			},
			says: []string{"a part of " + collectIssuesFile},
		},
		{
			name:   "no raw.json and no collect-issues.jsonl",
			change: func(t *testing.T, c *nativeCase) { removeRaw(t, c.dir, raw.RawManifestFile) },
			says:   []string{collectIssuesFile, raw.RawManifestFile},
		},
		{
			name: "a named issue with no events file",
			change: func(t *testing.T, c *nativeCase) {
				line := strings.Replace(legacyPersonLine, `"time":"2001-03-05T10:05:00Z"`, `"time":"2001-03-05T10:30:00Z"`, 1)
				line = strings.Replace(line, `"issue":"ACME-9"`, `"issue":"ACME-5"`, 1)
				native := writeInput(t, t.TempDir(), "native.jsonl", string(readRawFile(t, h.native))+line+"\n")
				c.cfg.Logs[len(c.cfg.Logs)-1], c.expect.source = native, native
				c.expect.added = append(c.expect.added, line)
				c.expect.addedCounts[personMsg], c.expect.addedCounts["total"] = 2, 5
				c.bind(t)
			},
			says: []string{"events file", "of ACME-5"},
		},
		{
			name:   "a blocker its events name with no events file",
			change: func(t *testing.T, c *nativeCase) { ninth(t, c, []string{"ACME-77"}, "ACME-10") },
			says:   []string{"of ACME-77"},
		},
		{
			name:   "a child its events name with no events file",
			change: func(t *testing.T, c *nativeCase) { ninth(t, c, nil, "ACME-78") },
			says:   []string{"of ACME-78"},
		},
		{
			name: "an ancestor raw.json does not list as missing",
			change: func(t *testing.T, c *nativeCase) {
				var saved raw.RawManifest
				decodeRaw(t, readRaw(t, c.dir, raw.RawManifestFile), &saved)
				saved.MissingAncestors = nil
				rewriteRawManifest(t, c.dir, saved)
				c.bind(t)
			},
			says: []string{"missingAncestors", "of OTHERA-99"},
		},
		{
			name:   "saved events whose bytes no longer match raw.json",
			change: func(t *testing.T, c *nativeCase) { appendTo(t, filepath.Join(c.dir, "events", "ACME-9.jsonl"), "\n") },
			says:   []string{"events/ACME-9.jsonl does not match the sha256"},
		},
	})
}

// readRawFile is the bytes of a gathered file.
func readRawFile(t *testing.T, file string) []byte {
	t.Helper()
	content, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return content
}

// A refresh with no native-evidence manifest keeps its boundary: it refuses a line of each of the
// four native messages that the log lacks, as it refuses any other added work line, before any
// write or request, and names the new collection that would take it.
func TestARefreshWithNoNativeEvidenceManifestRefusesTheFourNativeMessages(t *testing.T) {
	t.Parallel()
	collected := filepath.Join(t.TempDir(), "raw")
	fixture := newFixture(t, collected)
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatalf("the collection: %v", err)
	}
	// The rows read one pair of fake servers, whose requests each row counts from its own mark,
	// so they run one after another.
	for _, row := range []struct{ msg, line string }{
		{personMsg, nativePersonLine}, {sessionMsg, nativeSessionLine},
		{handOverMsg, nativeHandOverLine}, {orphanMsg, nativeOrphanLine},
	} {
		t.Run(row.msg, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "raw")
			copyRawDir(t, collected, dir)
			held := rawFiles(t, dir)
			refresh := fixture.cfg
			refresh.Logs = append(slices.Clone(fixture.cfg.Logs), writeInput(t, t.TempDir(), "native.jsonl", row.line+"\n"))
			refresh.Out, refresh.Resume, refresh.RefreshLogs = dir, true, true
			mark := fixture.mark()
			_, err := Collect(context.Background(), refresh)
			if err == nil {
				t.Fatal("the refresh took a native line in with no manifest")
			}
			for _, says := range []string{refreshCorrects, fmt.Sprintf("%q at", row.msg), "--verdicts-from"} {
				if !strings.Contains(err.Error(), says) {
					t.Errorf("the refresh was refused with\n%v\nwant %q in it", err, says)
				}
			}
			for _, sent := range fixture.since(mark) {
				t.Errorf("the refused refresh sent %s %s?%s", sent.method, sent.path, sent.query)
			}
			if changed := changedFiles(held, rawFiles(t, dir)); len(changed) > 0 {
				t.Errorf("the refused refresh changed %v of the directory", changed)
			}
		})
	}
}

// A native-evidence manifest is a refresh's alone: a collection given one that is no resume, a
// resume that is no refresh, and the git wants of a raw directory are each refused before any
// read, any request and any directory is made.
func TestANativeEvidenceManifestNeedsAResumedRefreshOfItsOutput(t *testing.T) {
	t.Parallel()
	fixture := newFixture(t, filepath.Join(t.TempDir(), "raw"))
	manifest := writeInput(t, t.TempDir(), "native-manifest.json", "{}\n")
	for _, row := range []struct {
		name   string
		change func(cfg *Config)
		says   string
	}{
		{name: "a collection that is no resume", change: func(*Config) {}, says: "--native-evidence-manifest"},
		{name: "a resume that is no refresh", change: func(cfg *Config) { cfg.Resume = true }, says: "--native-evidence-manifest"},
		{name: "a refresh that is no resume", change: func(cfg *Config) { cfg.RefreshLogs = true }, says: "--resume"},
	} {
		t.Run(row.name, func(t *testing.T) {
			cfg := fixture.cfg
			cfg.Out = filepath.Join(t.TempDir(), "raw")
			cfg.NativeEvidenceManifest = manifest
			row.change(&cfg)
			mark := fixture.mark()
			_, err := Collect(context.Background(), cfg)
			if err == nil || !strings.Contains(err.Error(), row.says) || !strings.Contains(err.Error(), "--refresh-logs") {
				t.Errorf("the collection ended with %v, want a refusal naming %s and --refresh-logs", err, row.says)
			}
			if _, err := os.Stat(cfg.Out); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the refused collection made %s (%v)", cfg.Out, err)
			}
			for _, sent := range fixture.since(mark) {
				t.Errorf("the refused collection sent %s %s?%s", sent.method, sent.path, sent.query)
			}
		})
	}
	t.Run("git wants", func(t *testing.T) {
		cfg := fixture.cfg
		cfg.Raw, cfg.NativeEvidenceManifest = t.TempDir(), manifest
		mark := fixture.mark()
		if _, err := GitWants(context.Background(), cfg); err == nil || !strings.Contains(err.Error(), "--native-evidence-manifest") {
			t.Errorf("git wants ended with %v, want a refusal naming --native-evidence-manifest", err)
		}
		for _, sent := range fixture.since(mark) {
			t.Errorf("the refused git wants sent %s %s?%s", sent.method, sent.path, sent.query)
		}
	})
}

// The closure proof and the refresh restore are separate readers. Observe the restored facts,
// not just the preflight's already-correct closure: an explicit zero-event read still has its
// original parent and blocker links, with no invented events or fresh Dispatch request.
func TestARefreshRestoresTheFirstReadLinksOfAnIssueWithNoKeptEvents(t *testing.T) {
	t.Parallel()
	h := newNativeHarness(t)
	for _, migration := range []bool{false, true} {
		t.Run(fmt.Sprintf("native migration=%t", migration), func(t *testing.T) {
			c := h.caseOf(t)
			cfg := c.cfg
			if migration {
				cfg.NativeEvidenceManifest = c.manifestFile(t)
			} else {
				cfg = h.fixture.cfg
				cfg.Out, cfg.Resume, cfg.RefreshLogs = c.dir, true, true
			}
			before := rawFiles(t, c.dir)
			mark := h.fixture.mark()
			restored, err := newCollection(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if err := restored.readLogs(); err != nil {
				t.Fatal(err)
			}
			if err := restored.readDispatch(context.Background()); err != nil {
				t.Fatal(err)
			}
			read, held := restored.keptIssue("ACME-5")
			if !held || read.Missing || read.Events != 0 || read.Parent != "ACME-6" ||
				!slices.Equal(read.BlockedBy, []string{"ACME-8"}) {
				t.Fatalf("the first read lost its explicit zero-event outcome or detail links: %+v", read)
			}
			facts := restored.issues["ACME-5"]
			if facts == nil || !slices.Equal(facts.parents, []string{"ACME-6"}) ||
				!slices.Equal(facts.related, []string{"ACME-8"}) {
				t.Errorf("the refresh discarded the zero-event issue's restored links: %+v", facts)
			}
			if _, present := rawFiles(t, c.dir)["events/ACME-5.jsonl"]; present {
				t.Error("the refresh fabricated an events file for the zero-event outcome")
			}
			for _, sent := range h.fixture.since(mark) {
				t.Errorf("restoring the saved Dispatch inputs sent %s %s?%s", sent.method, sent.path, sent.query)
			}
			after := rawFiles(t, c.dir)
			for name, content := range before {
				if strings.HasPrefix(name, raw.RawEventsDir+"/") || name == collectIssuesFile {
					if !bytes.Equal(content, after[name]) {
						t.Errorf("the refresh changed the saved answer %s", name)
					}
				}
			}
			if len(restored.issues) != 7 || !slices.Equal(restored.missing, []string{"ACME-404", "OTHERA-99"}) ||
				restored.counts.IssueTotalsUnavailable {
				t.Errorf("the refresh changed the recorded issue outcomes: issues=%d missing=%v unavailable=%t",
					len(restored.issues), restored.missing, restored.counts.IssueTotalsUnavailable)
			}
		})
	}
}

// Read the structured report through its JSON form so the regressions also compile on the
// collector before rejected-candidate reporting existed. A missing record must fail an
// assertion, not compilation against a new field or type.
type nativeRejectedPhaseReport struct {
	Issue     string
	Candidate json.RawMessage
	Why       string
}

func rejectedPhaseReports(t *testing.T, report *NativeMigration) []nativeRejectedPhaseReport {
	t.Helper()
	content, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		RejectedPhases []nativeRejectedPhaseReport
	}
	decodeRaw(t, content, &decoded)
	return decoded.RejectedPhases
}

// An older finished directory may have no phase carry at all. Its gathered phase can still be
// rejected by an admission fence. Report that candidate and its fence without claiming the
// missing file held a phase, counting a file change, replaying it, or sending a historical read.
func TestANativeEvidenceMigrationReportsAFencedPhaseWithoutAPreviousCarryFile(t *testing.T) {
	t.Parallel()
	h := newNativeHarness(t).legacy(t)
	c := h.caseOf(t)
	removeRaw(t, c.dir, phaseCarryPath)
	var saved raw.RawManifest
	decodeRaw(t, readRaw(t, c.dir, raw.RawManifestFile), &saved)
	delete(saved.Files, phaseCarryPath)
	rewriteRawManifest(t, c.dir, saved)
	var marked marker
	decodeRaw(t, readRaw(t, c.dir, collectMarkerFile), &marked)
	marked.CarriedPhases = ""
	encoded, err := json.MarshalIndent(marked, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeRaw(t, c.dir, collectMarkerFile, append(encoded, '\n'))
	c.bind(t)
	before := rawFiles(t, c.dir)
	mark := h.fixture.mark()
	var stderr bytes.Buffer
	collected, err := c.migrate(t, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	if report := collected.NativeMigration; report == nil || len(report.Phases) != 0 {
		t.Fatalf("a rejected candidate was reported as a change to the absent carry: %+v", report)
	}
	rejected := rejectedPhaseReports(t, collected.NativeMigration)
	if len(rejected) != 1 || rejected[0].Issue != "ACME-8" {
		t.Fatalf("the migration omitted or reordered the rejected candidate: %+v", rejected)
	}
	candidate, _, err := raw.ParseCarriedPhaseLine(rejected[0].Candidate)
	if err != nil {
		t.Fatal(err)
	}
	phaseSum := sha256Of(t, h.fixture.cfg.Logs[1])
	nativeSum := sha256Of(t, h.native)
	if string(candidate.Line) != nativeEarlyPhase || candidate.SourceSHA256 != phaseSum ||
		!strings.Contains(rejected[0].Why, nativeEarlyOrphan) || !strings.Contains(rejected[0].Why, nativeSum) {
		t.Errorf("the rejection lost its candidate or exact admission fence: %+v", rejected[0])
	}
	for _, says := range []string{nativeEarlyPhase, phaseSum, nativeEarlyOrphan, nativeSum,
		"changed 0 carried phases of " + phaseCarryPath + " and left 0 as they stood"} {
		if !strings.Contains(stderr.String(), says) {
			t.Errorf("the migration said\n%s\nwant %q in it", stderr.String(), says)
		}
	}
	if strings.Contains(stderr.String(), "no longer carries the phase") {
		t.Errorf("the migration claimed a removed phase in an absent file:\n%s", stderr.String())
	}
	after := rawFiles(t, c.dir)
	if _, present := after[phaseCarryPath]; present || bytes.Contains(after[raw.RawLogFile], []byte(nativeEarlyPhase)) ||
		bytes.Contains(after[raw.RawLogFile], []byte(nativeEarlyOrphan)) {
		t.Error("the migration wrote or replayed the fenced pre-reach candidate")
	}
	if changed := changedFiles(before, after); !slices.Equal(changed, []string{collectMarkerFile, raw.RawLogFile, raw.RawManifestFile}) {
		t.Errorf("the migration changed saved inputs other than the log and its manifests: %v", changed)
	}
	for _, sent := range h.fixture.dispatch.since(mark.dispatch) {
		t.Errorf("the migration sent Dispatch %s %s?%s", sent.method, sent.path, sent.query)
	}
}

// A Dispatch generation fence is its exact saved source event, not just an issue and a time.
// Leave a later event after it so retaining the scanner's last element cannot pass, and retain
// the source file's digest so the event is bound to the saved answer that supplied it.
func TestANativeEvidenceMigrationReportsTheExactSavedGenerationFence(t *testing.T) {
	t.Parallel()
	h := newNativeHarness(t).legacy(t)
	c := h.caseOf(t)
	status := func(seq int, clock, value string) string {
		return strings.ReplaceAll(acmeOneStatus(seq, clock, value), "ACME-1", "ACME-8")
	}
	fence := strings.Replace(status(3, "08:00:00", "todo"), `"id":"person-1"`, `"id":"person-\u0031"`, 1)
	events := strings.Join([]string{status(1, "07:00:00", "todo"), status(2, "07:45:00", "backlog"),
		fence, status(4, "08:30:00", "in_progress")}, "\n") + "\n"
	resave(t, c.dir, "events/ACME-8.jsonl", []byte(events))
	// Without the native orphan fence the retained Dispatch todo is the rejecting evidence.
	c.cfg.Logs[len(c.cfg.Logs)-1] = writeInput(t, t.TempDir(), "native.jsonl",
		strings.Replace(string(readRawFile(t, h.native)), nativeEarlyOrphan+"\n", "", 1))
	c.expect.source = c.cfg.Logs[len(c.cfg.Logs)-1]
	c.expect.preReach = []string{}
	c.expect.preCounts = map[string]int{handOverMsg: 0, orphanMsg: 0, "total": 0}
	c.bind(t)
	before := rawFiles(t, c.dir)
	eventSum := sha256Of(t, filepath.Join(c.dir, "events", "ACME-8.jsonl"))
	mark := h.fixture.mark()
	var stderr bytes.Buffer
	collected, err := c.migrate(t, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	report := collected.NativeMigration
	if report == nil || len(report.Phases) != 1 || report.Phases[0].Issue != "ACME-8" ||
		report.Phases[0].After != nil || !bytes.Equal(report.Phases[0].Before, bytes.TrimSpace(before[phaseCarryPath])) {
		t.Fatalf("the migration lost the saved phase's actual before/after: %+v", report)
	}
	for _, says := range []string{fence, eventSum, "starts a later generation"} {
		if !strings.Contains(report.Phases[0].Why, says) || !strings.Contains(stderr.String(), says) {
			t.Errorf("the fence report lost %q:\n%+v\n%s", says, report.Phases[0], stderr.String())
		}
	}
	rejected := rejectedPhaseReports(t, report)
	if len(rejected) != 1 || rejected[0].Issue != "ACME-8" || rejected[0].Why != report.Phases[0].Why {
		t.Errorf("the structured report lost the rejected generation candidate: %+v", rejected)
	}
	after := rawFiles(t, c.dir)
	if !bytes.Equal(before["events/ACME-8.jsonl"], after["events/ACME-8.jsonl"]) || len(after[phaseCarryPath]) != 0 {
		t.Error("the migration changed the saved fence source or retained the fenced phase")
	}
	if !strings.Contains(stderr.String(), "changed 1 carried phases of "+phaseCarryPath+" and left 0 as they stood") {
		t.Errorf("the migration counted rejected candidates as additional carry changes:\n%s", stderr.String())
	}
	w, err := raw.Build(c.dir, raw.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := w.Issues["ACME-8"].Timeline; len(got.Moves) != 0 || len(got.Segments) != 0 {
		t.Errorf("the migration replayed a phase fenced by the saved Dispatch generation: %+v", got)
	}
	for _, sent := range h.fixture.dispatch.since(mark.dispatch) {
		t.Errorf("the migration sent Dispatch %s %s?%s", sent.method, sent.path, sent.query)
	}
}
