package collect

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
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
// holds and sends no request: not for the merge queue's settings, which an ordinary resume reads
// again, nor for a repository's name, nor for an issue Dispatch did not have, nor for a pull
// request, a timeline or the walk of a base branch GitHub gave the collection none of. It keeps
// every git verdict too and runs no git command: not for a reading git failed to give, nor for a
// commit the git file names as one no clone held that the clone given holds now. The window
// names acme/repo-1 by a name GitHub renamed it from, a repository of another owner whose branch
// GitHub gave no commit and no rules of, and one whose owner the collection holds no token of.
// The collection GitHub refused the queue's ruleset, #77 and the timeline of #20, and GitHub now
// serves all three, at a later moment.
//
// Three finished directories are resumed: the collection's own, a copy whose git file holds
// merges git failed to give, and the directory of a collection whose clone lacked the head of
// #20, which the clone given now holds. Of each, a plain resume and a refresh of the
// gathered logs alike keep the settings, git, pairs and merges files byte for byte, list each
// input the collection could not read as the saved raw.json lists it, and finish with a GitHub
// and a Dispatch that refuse every request and a clone that does not exist. Every other file
// stays byte for byte: the two history files are those a collection given the scope from the
// start writes, raw.json is the saved one with those two files named, and collect.json is the
// saved one naming them.
//
// A copy that lacks a file raw.json names is refused before any write or request: the resume
// would otherwise read that answer again or leave the window without it. So is a copy whose saved
// phase carry is not the one the gathered files give, and a refresh whose gathered files change
// log.jsonl: the work ends the saved git files were read for rest on both. The rows count one
// pair of fake servers' requests and one record of git commands, so they run one after another.
func TestAHistoryCarryResumeOfAFinishedCollectionKeepsEverySavedAnswer(t *testing.T) {
	t.Parallel()
	fixture, want, _ := withHistory(t, newFixtureNamed(t, filepath.Join(t.TempDir(), "raw"), "acme-old/repo-1",
		"other/repo-2", "third/repo-3"))
	fixture.cfg.GitHubTokens = map[string]string{"acme": fixture.tokens["acme"], "acme-old": fixture.tokens["acme-old"],
		"other": fixture.tokens["other"]}
	dirs := t.TempDir()
	scoped, finished := filepath.Join(dirs, "scoped"), filepath.Join(dirs, "finished")
	errored, lacking := filepath.Join(dirs, "errored"), filepath.Join(dirs, "lacking")
	fixture.refuseRuleset(true)
	fixture.withhold(true)
	fresh := fixture.cfg
	fresh.Out = scoped
	if _, err := Collect(context.Background(), fresh); err != nil {
		t.Fatalf("the collection given the scope: %v", err)
	}
	unscoped := fixture.cfg
	unscoped.Out, unscoped.HistoryScope, unscoped.HistoryScopeSHA256 = finished, "", ""
	whole, err := Collect(context.Background(), unscoped)
	if err != nil {
		t.Fatalf("the collection without the scope: %v", err)
	}
	lackingClone, _ := cloneOfBranches(t, fixture.clone, "main", "head-10")
	unscoped.Out, unscoped.GitDirs = lacking, map[string]string{"acme/repo-1": lackingClone}
	if _, err := Collect(context.Background(), unscoped); err != nil {
		t.Fatalf("the collection whose clone lacks the head of #20: %v", err)
	}
	gitFile := rawPath(raw.RawGitDir, "acme__repo-1.jsonl")
	if !slices.ContainsFunc(gitLines(t, filepath.Join(lacking, gitFile)), func(line raw.GitLine) bool {
		return line.Kind == raw.GitMissingLine && line.Missing.Head == fixture.head20 &&
			line.Missing.Reason == raw.GitHeadUnreachable
	}) {
		t.Fatalf("the collection whose clone lacks the head of #20 wrote no %s of it: this test means nothing",
			raw.GitHeadUnreachable)
	}
	copyRawDir(t, finished, errored)
	content, failed := withGitErrors(t, readRaw(t, errored, gitFile), 10)
	if len(failed) == 0 {
		t.Fatal("the copy holds no merge git failed to give: this test means nothing")
	}
	resave(t, errored, gitFile, content)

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
	// expect is what a resume given the scope leaves of the finished directory: its files, the
	// saved raw.json naming the history files, and the saved collect.json naming them.
	expect := func(dir string) (map[string][]byte, []byte, []byte) {
		t.Helper()
		files := rawFiles(t, dir)
		var manifest raw.RawManifest
		decodeRaw(t, files[raw.RawManifestFile], &manifest)
		for _, name := range history {
			manifest.Files[name] = historySHA(carried[name])
		}
		named, err := json.MarshalIndent(manifest, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		var held marker
		decodeRaw(t, files[collectMarkerFile], &held)
		held.CarriedHistory, held.HistoryScope = raw.RawCarriedHistoryFile, raw.RawHistoryScopeFile
		marked, err := json.MarshalIndent(held, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		return files, append(named, '\n'), append(marked, '\n')
	}
	if _, manifest, _ := expect(finished); !bytes.Equal(manifest, carried[raw.RawManifestFile]) {
		t.Fatalf("the saved %s naming the history files is\n%s\nand the collection given the scope wrote\n%s",
			raw.RawManifestFile, manifest, carried[raw.RawManifestFile])
	}

	// One server stands for a GitHub and a Dispatch that refuse every request, as a deployment's
	// broker refuses the reads of a collection whose grant has ended.
	refusing := &served{}
	refuser := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		refusing.record(r)
		http.Error(w, `{"message":"Bad credentials: the request carries no live grant"}`, http.StatusUnauthorized)
	}))
	t.Cleanup(refuser.Close)
	noClone := filepath.Join(t.TempDir(), "no-clone")
	fixture.refuseRuleset(false)
	fixture.withhold(false)
	later := fixture.cfg.Now().Add(24 * time.Hour)
	// resumed runs the resume cfg names of a copy of dir, and fails for each request it sends to
	// GitHub or Dispatch and each git command it runs; it answers the directory it resumed and what
	// Collect answered.
	resumed := func(t *testing.T, dir string, change func(cfg *Config)) (string, Collected, error) {
		t.Helper()
		out := filepath.Join(t.TempDir(), "raw")
		copyRawDir(t, dir, out)
		cfg := fixture.cfg
		cfg.Out, cfg.Resume = out, true
		cfg.Now = func() time.Time { return later }
		change(&cfg)
		mark, refusals, commands := fixture.mark(), refusing.count(), len(fixture.gitCommands())
		collected, err := Collect(context.Background(), cfg)
		for _, sent := range slices.Concat(fixture.since(mark), refusing.since(refusals)) {
			read := "a read of an answer the directory holds"
			if strings.Contains(sent.path, "/rules/branches/") || strings.Contains(sent.path, "/rulesets/") {
				read = "a read of the merge queue's settings"
			}
			t.Errorf("the resume sent %s %s?%s, %s", sent.method, sent.path, sent.query, read)
		}
		if ran := fixture.gitCommands()[commands:]; len(ran) > 0 {
			t.Errorf("the resume ran %d git commands, the first `%s`, and keeps every git verdict the directory holds",
				len(ran), strings.Join(ran[0], " "))
		}
		return out, collected, err
	}
	for _, dir := range []struct{ name, path string }{
		{"the collection's own directory", finished},
		{"a directory whose git file holds merges git failed to give", errored},
		{"a directory whose git file names a head no clone held, which the clone given holds now", lacking},
	} {
		saved, manifest, marked := expect(dir.path)
		for _, row := range []struct {
			name             string
			refresh, refused bool
		}{
			{"a resume", false, false},
			{"a refresh of the gathered logs", true, false},
			{"a resume that every request is refused to", false, true},
			{"a refresh that every request is refused to", true, true},
		} {
			t.Run(dir.name+", "+row.name, func(t *testing.T) {
				out, collected, err := resumed(t, dir.path, func(cfg *Config) {
					cfg.RefreshLogs = row.refresh
					if row.refused {
						cfg.GitHubAPI, cfg.DispatchURL = refuser.URL, refuser.URL
						cfg.GitDirs = map[string]string{"acme/repo-1": noClone}
					}
				})
				if err != nil {
					t.Fatalf("the resume given the scope: %v", err)
				}
				counted := [5]int{collected.Heads, collected.Verdicts, collected.Conflicts, collected.Pairs,
					collected.PairConflicts}
				want := [5]int{whole.Heads, whole.Verdicts, whole.Conflicts, whole.Pairs, whole.PairConflicts}
				if dir.path == finished && counted != want {
					t.Errorf("the resume counted heads, verdicts, conflicts, pairs and pair conflicts %v, and the git files "+
						"it kept hold %v", counted, want)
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
					t.Errorf("the resume wrote %s\n%s\nwant the saved one naming the history files\n%s",
						raw.RawManifestFile, after[raw.RawManifestFile], manifest)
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
	}

	if len(linesOf(saved[raw.RawCarriedPhasesFile])) == 0 {
		t.Fatalf("the collection carried no physical phase: this test means nothing")
	}
	lacked := rawPath(raw.RawTimelinesDir, raw.RepoDir("acme/repo-1"), "10.jsonl")
	// rephased is the copy as a collector whose rules carried no physical phase left it.
	rephased := func(t *testing.T, dir string) { resave(t, dir, raw.RawCarriedPhasesFile, nil) }
	// The start of a role's process in ACME-1's pod and the pod's teardown, which log.jsonl lacks.
	pods := writeInput(t, t.TempDir(), "pods.jsonl", refreshPodLines[1]+"\n"+refreshTeardown+"\n")
	for _, row := range []struct {
		name string
		// change makes the copy the resume reads, where set; refresh and logs are what the
		// resume is given beside the collection's own flags.
		change  func(t *testing.T, dir string)
		refresh bool
		logs    []string
		says    []string
	}{
		{
			name:   "a directory that lacks a file raw.json names",
			change: func(t *testing.T, dir string) { removeRaw(t, dir, lacked) },
			says:   []string{lacked},
		},
		{
			name:   "a directory whose saved phase carry is not the one the gathered files give",
			change: rephased,
			says:   []string{raw.RawCarriedPhasesFile, "ACME-1"},
		},
		{
			name:    "a refresh of a directory whose saved phase carry is not the one the gathered files give",
			change:  rephased,
			refresh: true,
			says:    []string{raw.RawCarriedPhasesFile, "ACME-1"},
		},
		{
			name:    "a refresh whose gathered files hold pod lines log.jsonl lacks",
			refresh: true,
			logs:    []string{pods},
			says:    []string{raw.RawLogFile, "2 lines of an issue pod"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "changed")
			copyRawDir(t, finished, dir)
			if row.change != nil {
				row.change(t, dir)
			}
			held := rawFiles(t, dir)
			out, _, err := resumed(t, dir, func(cfg *Config) {
				cfg.RefreshLogs = row.refresh
				cfg.Logs = slices.Concat(cfg.Logs, row.logs)
			})
			if err == nil {
				t.Fatal("the resume given the scope ran, and it is one to refuse")
			}
			for _, says := range row.says {
				if !strings.Contains(err.Error(), says) {
					t.Errorf("the resume was refused with\n%v\nwant %q in it", err, says)
				}
			}
			if changed := changedFiles(held, rawFiles(t, out)); len(changed) > 0 {
				t.Errorf("the refused resume changed %v", changed)
			}
		})
	}
}

// A resume of a finished collection given the history scope keeps the git file as the answer it
// is: it reads the file once, a line at a time, and holds none of its blocks, so the memory it
// takes does not grow with the file, which for a busy repository is gigabytes. The directory's
// git file here is commits' blocks whose every path is a path of its own, so a reader that kept
// the blocks would hold more than the file itself; the live heap the resume holds while it reads
// the file may grow by a quarter of the file at most, and the resume leaves the file as it stands,
// its sha256 in raw.json.
//
// The git file is a named pipe the test writes the saved file into, rawFileBuffer bytes at a time,
// so the resume waits in its read of the file at points the test chooses (pipedResume). The heap
// is read (liveHeap) once before the resume begins, and then only while the resume waits there,
// having read every byte written so far: once before the first byte, and once after each part.
// Nothing allocates while a reading runs, since the resume has not begun or waits for bytes, and
// the test reads the heap, so a reading counts the objects the process still reaches and no
// others: a block the resume keeps is counted by every reading after it read the block, and the
// buffers it read each gathered log file through, which it dropped before it opened the git file,
// by none. The growth is the most of the readings in the git phase less the reading before the
// resume.
//
// Nothing the resume does before its git phase opens, sizes or hashes the git file: the directory
// is marked, so its files are whole whatever their times (scanEarlier), and the git phase is the
// first to open the file (keepGit). A pipe keeps none of the bytes the resume read, so the test
// holds them to the saved file without reading the file back: the pipe is still the file at the
// git file's path once the resume has ended, which a resume that wrote the file anew would have
// replaced; the test wrote the saved file into it whole; and raw.json gives the git file the saved
// file's sha256, which the resume hashed from the bytes it read through the pipe.
//
// The test reads the process's heap, so it runs on its own: it is not parallel, and the runner
// holds every parallel test of the package until the tests that are not parallel have run.
func TestAHistoryCarryResumeHoldsNoBlockOfAGitFile(t *testing.T) {
	fixture, _, _ := historyFixture(t)
	unscoped := fixture.cfg
	unscoped.HistoryScope, unscoped.HistoryScopeSHA256 = "", ""
	if _, err := Collect(context.Background(), unscoped); err != nil {
		t.Fatalf("the collection without the scope: %v", err)
	}
	gitFile := rawPath(raw.RawGitDir, "acme__repo-1.jsonl")
	size, digest := writeManyPaths(t, fixture.cfg.Out, gitFile, 32<<20)
	path := filepath.Join(fixture.cfg.Out, filepath.FromSlash(gitFile))
	saved := filepath.Join(t.TempDir(), "saved.jsonl")
	if err := os.Rename(path, saved); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(path, 0o644); err != nil {
		t.Fatal(err)
	}
	planted, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	source, err := os.Open(saved)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()

	cfg := fixture.cfg
	cfg.Resume = true
	resume := newPipedResume()
	part := make([]byte, rawFileBuffer)
	written := sha256.New()
	var wrote int64
	before := liveHeap()
	resume.start(cfg)
	pipe := resume.open(t, path)
	t.Cleanup(func() {
		// A resume the test stops early reads the end of the pipe, and returns before the test's
		// directories are removed.
		_ = pipe.Close()
		_ = resume.end()
	})
	resume.waits(t)
	first := liveHeap()
	most, readings := first, 1
	for {
		n, err := io.ReadFull(source, part)
		if n > 0 {
			if _, err := pipe.Write(part[:n]); err != nil {
				_ = pipe.Close()
				t.Fatalf("write %s: %v; the resume given the scope: %v", gitFile, err, resume.end())
			}
			written.Write(part[:n])
			wrote += int64(n)
			resume.waits(t)
			most, readings = max(most, liveHeap()), readings+1
		}
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := pipe.Close(); err != nil {
		t.Fatal(err)
	}
	if err := resume.end(); err != nil {
		t.Fatalf("the resume given the scope: %v", err)
	}
	grew := most - before
	t.Logf("the resume held %d bytes more of live heap at its most than before it, of a git file of %d bytes: "+
		"%d bytes more when it opened the file, then %d readings while it read the file", grew, size, first-before,
		readings)
	if grew > size/4 {
		t.Errorf("the resume held %d bytes more of live heap at its most than before it, of a git file of %d bytes: "+
			"it holds what it reads of the file rather than streaming it", grew, size)
	}
	if got := hex.EncodeToString(written.Sum(nil)); wrote != size || got != digest {
		t.Errorf("the test wrote %d bytes of sha256 %s into the pipe, want the saved file's %d bytes of sha256 %s",
			wrote, got, size, digest)
	}
	if now, err := os.Lstat(path); err != nil {
		t.Errorf("the resume left no %s: %v", gitFile, err)
	} else if !os.SameFile(planted, now) {
		t.Errorf("the resume replaced %s, the named pipe it read, by a file of mode %v: it keeps the git file as it "+
			"stands", gitFile, now.Mode())
	}
	if named := rawManifest(t, fixture.cfg.Out).Files[gitFile]; named != digest {
		t.Errorf("the resumed %s gives %s the sha256 %s, want the saved file's %s", raw.RawManifestFile, gitFile,
			named, digest)
	}
}

// liveHeap is the bytes the process's heap holds once a collection has run: what its objects that
// are still reachable take. The collection keeps every object allocated while it marks, and the
// heap counts each object allocated after it until the heap is read, so that is all it counts only
// where nothing allocates meanwhile, which its caller sees to.
func liveHeap() int64 {
	runtime.GC()
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	return int64(stats.HeapAlloc)
}

// pipedResume is a resume run in a goroutine of its own whose git file is a named pipe the test
// writes: the resume opens and reads the pipe as it would the file, and waits in its read whenever
// it has read every byte written so far.
type pipedResume struct {
	// header names the resume's goroutine in a dump of every goroutine (goroutineHeader), and
	// stacks is the buffer each such dump is written into.
	header string
	stacks []byte
	done   chan error
	ended  bool
	err    error
}

// newPipedResume is a resume not yet started, which holds every buffer the test reads it with.
func newPipedResume() *pipedResume {
	return &pipedResume{stacks: make([]byte, 1<<20), done: make(chan error, 1)}
}

// start starts the resume cfg names.
func (r *pipedResume) start(cfg Config) {
	headers := make(chan string, 1)
	go func() {
		headers <- goroutineHeader()
		_, err := Collect(context.Background(), cfg)
		r.done <- err
	}()
	r.header = <-headers
}

// open opens the named pipe at path for writing once the resume has opened it to read, which its
// git phase is the first to do, and fails the test where the resume returns first. An open for
// writing that does not wait is refused (ENXIO) while no reader holds the pipe.
func (r *pipedResume) open(t *testing.T, path string) *os.File {
	t.Helper()
	for {
		pipe, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0)
		switch {
		case err == nil:
			return pipe
		case !errors.Is(err, syscall.ENXIO):
			t.Fatal(err)
		case r.returned():
			t.Fatalf("the resume given the scope returned before it opened %s: %v", path, r.err)
		}
		time.Sleep(time.Millisecond)
	}
}

// waits returns once the resume waits in its read of the pipe having read every byte written into
// it, and fails the test where the resume returns first. A dump of every goroutine shows a read
// that waits (waitsInARead), and a read can still show as waiting just after a write, until the
// scheduler polls for the bytes; so each dump follows a pause of the test, in which the scheduler
// polls, and two dumps in a row must show the wait. While it waits, the resume runs nothing until
// the test writes again.
func (r *pipedResume) waits(t *testing.T) {
	t.Helper()
	for shown := 0; shown < 2; {
		if r.returned() {
			t.Fatalf("the resume given the scope returned before it read all the test wrote: %v", r.err)
		}
		time.Sleep(time.Millisecond)
		if r.waitsInARead() {
			shown++
		} else {
			shown = 0
		}
	}
}

// waitsInARead is whether a dump of every goroutine shows the resume's goroutine waiting to read a
// named pipe (pipeWait).
func (r *pipedResume) waitsInARead() bool {
	n := runtime.Stack(r.stacks, true)
	for n == len(r.stacks) {
		r.stacks = make([]byte, 2*len(r.stacks))
		n = runtime.Stack(r.stacks, true)
	}
	dump := r.stacks[:n]
	at := bytes.Index(dump, []byte(r.header))
	return at >= 0 && bytes.HasPrefix(dump[at+len(r.header):], []byte(pipeWait()))
}

// returned says whether the resume has returned, without waiting for it.
func (r *pipedResume) returned() bool {
	if !r.ended {
		select {
		case r.err = <-r.done:
			r.ended = true
		default:
		}
	}
	return r.ended
}

// end waits for the resume to return and answers its error.
func (r *pipedResume) end() error {
	if !r.ended {
		r.err, r.ended = <-r.done, true
	}
	return r.err
}

// pipeWait is the state a dump of every goroutine gives a goroutine waiting to read a named pipe
// that holds no bytes: the runtime's poller holds such a read ("IO wait"), but Darwin's poller
// takes no named pipe (os.OpenFile), and there the read waits in its system call.
func pipeWait() string {
	if runtime.GOOS == "darwin" || runtime.GOOS == "ios" {
		return "syscall"
	}
	return "IO wait"
}

// goroutineHeader is the first line of the calling goroutine's stack dump, "goroutine N [running]:",
// cut to its "goroutine N [" prefix, which names that goroutine in a dump of every goroutine.
func goroutineHeader() string {
	buf := make([]byte, 64)
	buf = buf[:runtime.Stack(buf, false)]
	header, _, _ := strings.Cut(string(buf), "[")
	return header + "["
}

// writeManyPaths writes the git file name of the raw directory dir as commits' blocks whose every
// path is a path of its own, at least size bytes of them, and gives raw.json its sha256. It
// answers the file's size and sha256, and holds no more of it than one block.
func writeManyPaths(t *testing.T, dir, name string, size int64) (int64, string) {
	t.Helper()
	file, err := os.Create(filepath.Join(dir, filepath.FromSlash(name)))
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.New()
	out := bufio.NewWriter(io.MultiWriter(file, digest))
	done := jsonLine(t, raw.GitDoneFields{Kind: raw.GitDoneLine, Rule: raw.GitRuleReadHeads, Clone: true})
	var written int64
	for block := 1; written < size; block++ {
		paths := make([]string, 1000)
		for i := range paths {
			paths[i] = fmt.Sprintf("dir-%06d/file-%04d.go", block, i)
		}
		commit := jsonLine(t, raw.GitCommitFields{Kind: raw.GitCommitLine, SHA: fmt.Sprintf("%040x", block), Paths: paths})
		for _, line := range [][]byte{commit, done} {
			if _, err := out.Write(line); err != nil {
				t.Fatal(err)
			}
			written += int64(len(line))
		}
	}
	if err := out.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	sum := hex.EncodeToString(digest.Sum(nil))
	saved := rawManifest(t, dir)
	saved.Files[name] = sum
	rewriteRawManifest(t, dir, saved)
	return written, sum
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
