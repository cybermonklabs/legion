package collect

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// A collection the deployment's broker cut off part way is run again with Resume: it reuses every
// file the run before it wrote whole, sends neither Dispatch nor GitHub a request whose answer
// one of those files holds, and leaves the raw directory an uninterrupted collection of the same
// window writes, byte for byte.
func TestAResumedCollectionLeavesTheDirectoryAnUninterruptedOneLeaves(t *testing.T) {
	t.Parallel()
	dirs := t.TempDir()
	whole, resumed := filepath.Join(dirs, "whole"), filepath.Join(dirs, "resumed")
	fixture := newFixture(t, whole)
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatalf("the uninterrupted collection: %v", err)
	}

	// The same window into another directory, with the fake GitHub refusing every read past the
	// sixth, as the broker refused the reads of a collection whose grant had ended.
	cfg := fixture.cfg
	cfg.Out = resumed
	fixture.refuseAfter(6)
	if _, err := Collect(context.Background(), cfg); err == nil {
		t.Fatal("the collection the fake GitHub refused ended with no error")
	}
	fixture.refuseAfter(0)
	left := rawFiles(t, resumed)
	for _, name := range []string{raw.RawLogFile, "events/ACME-1.jsonl", "pulls/acme__repo-1/10.json",
		"timelines/acme__repo-1/10.jsonl", "runs/acme__repo-1/merge_group.jsonl"} {
		if _, held := left[name]; !held {
			t.Fatalf("the collection that stopped left %v; this test means nothing without %s among them",
				slices.Sorted(maps.Keys(left)), name)
		}
	}
	if _, held := left[raw.RawManifestFile]; held {
		t.Fatalf("the collection that stopped wrote %s, and it did not finish", raw.RawManifestFile)
	}

	mark := fixture.mark()
	cfg.Resume = true
	collected, err := Collect(context.Background(), cfg)
	if err != nil {
		t.Fatalf("the resumed collection: %v", err)
	}
	for _, sent := range fixture.since(mark) {
		name := answeredFile(sent)
		if name == "" {
			continue
		}
		if _, held := left[name]; held {
			t.Errorf("the resumed collection read %s?%s again, whose answer the collection before it had written as %s",
				sent.path, sent.query, name)
		}
	}
	if collected.Reused == 0 {
		t.Error("the resumed collection reused no file of the collection before it")
	}
	sameRawDirectories(t, whole, resumed)
}

// A collection's git phase merges each head with the base commits it meets and each pair of
// pull requests whose stretches and paths meet, which is the longest part of a collection of a
// busy repository. A resume whose directory holds a repository's git file and its pair verdicts
// makes no merge of it and reads no head of it: the readings and the verdicts it holds are
// git's own. The one command it runs of such a repository is the batch that asks the clone
// which of the commits the file names as ones no clone held it holds now, since a commit an
// operator has fetched since is one git can read rather than the model (gitread.go's
// holdsUnreachable).
func TestAResumeMergesARepositoryItHasAlreadyReadNoMore(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "raw")
	fixture := newFixture(t, out)
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatalf("the collection: %v", err)
	}
	before := rawFiles(t, out)
	if len(fixture.gitCommands()) == 0 {
		t.Fatal("the collection ran no git command, so this test means nothing")
	}
	// The manifest away: the collection it was written by reads as one that did not finish.
	if err := os.Remove(filepath.Join(out, raw.RawManifestFile)); err != nil {
		t.Fatal(err)
	}
	delete(before, raw.RawManifestFile)

	mark := len(fixture.gitCommands())
	cfg := fixture.cfg
	cfg.Resume = true
	collected, err := Collect(context.Background(), cfg)
	if err != nil {
		t.Fatalf("the resumed collection: %v", err)
	}
	for _, argv := range fixture.gitCommands()[mark:] {
		if gitSubcommand(argv) != "cat-file" {
			t.Errorf("the resumed collection ran `%s` of a repository whose git file it holds",
				strings.Join(argv, " "))
		}
	}
	if collected.Verdicts == 0 || collected.Pairs == 0 {
		t.Errorf("the resumed collection counted %d verdicts and %d pairs merged, want the counts of the readings "+
			"its directory holds", collected.Verdicts, collected.Pairs)
	}
	after := rawFiles(t, out)
	delete(after, raw.RawManifestFile)
	for name, content := range before {
		if !bytes.Equal(after[name], content) {
			t.Errorf("the resumed collection changed %s, which the collection before it had written whole", name)
		}
	}
}

// A collector that merged every head with the base commits it meets left git files of another
// rule, whose blocks name none: the verdicts of such a file, where every head of it is a head
// a read names, stand exactly where this collection's own would. A resume reads such a file
// again whole, saying so on its standard error, and leaves the directory an uninterrupted
// collection of this collector leaves.
func TestAResumeReadsAgainAGitFileOfAnotherRule(t *testing.T) {
	t.Parallel()
	dirs := t.TempDir()
	whole, older := filepath.Join(dirs, "whole"), filepath.Join(dirs, "older")
	fixture := newFixture(t, whole)
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatalf("the uninterrupted collection: %v", err)
	}
	cfg := fixture.cfg
	cfg.Out = older
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatalf("the collection of the older directory: %v", err)
	}
	// The directory as a collector that named no rule left it: no manifest of its own, and
	// every block of its git file ending at a done line that names no rule.
	if err := os.Remove(filepath.Join(older, raw.RawManifestFile)); err != nil {
		t.Fatal(err)
	}
	git := filepath.Join(older, raw.RawGitDir, "acme__repo-1.jsonl")
	content, err := os.ReadFile(git)
	if err != nil {
		t.Fatal(err)
	}
	// A done line of that collector names neither this collection's rule nor the clone it read
	// the repository from.
	named := fmt.Appendf(nil, `,"rule":%q,"clone":true}`, raw.GitRuleReadHeads)
	if !bytes.Contains(content, named) {
		t.Fatalf("the git file names this collector's rule nowhere, so this test proves nothing:\n%s", content)
	}
	if err := os.WriteFile(git, bytes.ReplaceAll(content, named, []byte("}")), 0o644); err != nil {
		t.Fatal(err)
	}

	var said strings.Builder
	cfg.Resume = true
	cfg.Stderr = &said
	mark := len(fixture.gitCommands())
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatalf("the resumed collection: %v", err)
	}
	if ran := fixture.gitCommands()[mark:]; len(ran) == 0 {
		t.Error("the resumed collection ran no git command of the repository whose git file names another rule")
	}
	if !strings.Contains(said.String(), "acme/repo-1") {
		t.Errorf("the resumed collection did not say which repository it reads again: %q", said.String())
	}
	sameRawDirectories(t, whole, older)
}

// A raw directory an older collector left holds no marker of its own and no manifest, and the
// stop that left it could have cut its last file in the middle of a line, which no reader parses,
// or at a line boundary, which parses whole and is short all the same. A resume of it takes every
// file whose lines parse that was written more than a minute before the directory's newest file,
// reads the other two again, says on its standard error that it holds the directory for an
// unfinished collection of an older collector, and leaves what an uninterrupted collection writes.
func TestAResumeOfAnOlderDirectoryReadsAgainWhatAStopCouldHaveCut(t *testing.T) {
	t.Parallel()
	dirs := t.TempDir()
	whole, older := filepath.Join(dirs, "whole"), filepath.Join(dirs, "older")
	fixture := newFixture(t, whole)
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatalf("the uninterrupted collection: %v", err)
	}
	cfg := fixture.cfg
	cfg.Out = older
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatalf("the collection of the older directory: %v", err)
	}

	// An older collector wrote neither the marker nor the manifest of a collection that did not
	// finish. One file is cut in the middle of its last line and one at a line boundary.
	for _, name := range []string{raw.RawManifestFile, collectMarkerFile} {
		if err := os.Remove(filepath.Join(older, name)); err != nil {
			t.Fatal(err)
		}
	}
	cutMidLine := filepath.Join(older, "events", "ACME-1.jsonl")
	cutWhole := filepath.Join(older, raw.RawLogFile)
	cutFile(t, cutMidLine, 1, 20)
	cutFile(t, cutWhole, 2, 0)
	// The directory's newest file is the one the stop was writing: every other file was closed
	// before it, and the one cut at a line boundary is taken for such a file by its time alone.
	newest := time.Now()
	for name := range rawFiles(t, older) {
		touch(t, filepath.Join(older, name), newest.Add(-10*time.Minute))
	}
	touch(t, cutWhole, newest)

	mark := fixture.mark()
	cfg.Resume = true
	var stderr bytes.Buffer
	cfg.Stderr = &stderr
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatalf("the resumed collection: %v", err)
	}
	read := map[string]bool{}
	for _, sent := range fixture.since(mark) {
		if name := answeredFile(sent); name != "" {
			read[name] = true
		}
	}
	if !read["events/ACME-1.jsonl"] {
		t.Error("the resumed collection did not read the events of ACME-1 again, whose file was cut in the middle of a line")
	}
	for name := range read {
		if name != "events/ACME-1.jsonl" {
			t.Errorf("the resumed collection read %s again, which was whole and older than the directory's newest file", name)
		}
	}
	if !strings.Contains(stderr.String(), collectMarkerFile) {
		t.Errorf("the resumed collection said %q; want it to name the %s it did not find", stderr.String(), collectMarkerFile)
	}
	sameRawDirectories(t, whole, older)
}

// A resume is refused where the directory is not the same collection's: one whose marker names
// another window, by each field that differs, and one collected with a clone of a repository
// this collection was given none of, whose readings it cannot make again.
func TestAResumeRefusesAMarkerThatDiffers(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "raw")
	fixture := newFixture(t, out)
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatalf("the collection: %v", err)
	}
	// The manifest away: a collection of this window that did not finish, which a resume of
	// another window is refused for.
	if err := os.Remove(filepath.Join(out, raw.RawManifestFile)); err != nil {
		t.Fatal(err)
	}

	for _, row := range []struct {
		name   string
		change func(cfg *Config)
		says   string
	}{
		{
			name:   "another project",
			change: func(cfg *Config) { cfg.Project = "OTHERA" },
			says:   "project",
		},
		{
			name:   "another end of the window",
			change: func(cfg *Config) { cfg.To = cfg.To.Add(time.Hour) },
			says:   "to",
		},
		{
			name:   "another run-out",
			change: func(cfg *Config) { cfg.After = cfg.After + time.Hour },
			says:   "after",
		},
		{
			name:   "a repository skipped",
			change: func(cfg *Config) { cfg.SkipRepositories = []string{"acme/repo-2"} },
			says:   "skipRepositories",
		},
		{
			name:   "another file of the daemon's lines",
			change: func(cfg *Config) { cfg.Logs = []string{filepath.Join(t.TempDir(), "other.jsonl")} },
			says:   "logs",
		},
		{
			name:   "no clone of the repository the directory was collected with",
			change: func(cfg *Config) { cfg.GitDirs = map[string]string{"acme/repo-2": fixture.clone} },
			says:   "clones",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			// The directory the rows read is written once, and a refused resume writes nothing.
			cfg := fixture.cfg
			cfg.Resume = true
			row.change(&cfg)
			_, err := Collect(context.Background(), cfg)
			// differences writes each field it refuses as its name and a parenthesis, which the
			// advice that ends every refusal ("into an empty one") does not hold.
			if err == nil || !strings.Contains(err.Error(), row.says+" (") {
				t.Errorf("the resume of a directory of another collection gave %v, want a refusal naming the field %s",
					err, row.says)
			}
		})
	}
}

// A collection that finished leaves a directory a resume carries on all the same: the merges of
// a window are hours of work, and a reading git failed to give is one the collection can make
// again now that the clone holds what it needed. Such a resume reads again what holds such a
// failure, writes the window's files again, and sends neither GitHub nor Dispatch a request for
// an answer the directory already holds whole, the walk of each base branch among them.
func TestAResumeOfAFinishedDirectoryReadsAgainWhatGitFailedToGive(t *testing.T) {
	t.Parallel()
	dirs := t.TempDir()
	whole, finished := filepath.Join(dirs, "whole"), filepath.Join(dirs, "finished")
	fixture := newFixture(t, whole)
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatalf("the uninterrupted collection: %v", err)
	}
	if _, err := os.Stat(filepath.Join(whole, raw.RawManifestFile)); err != nil {
		t.Fatalf("the collection wrote no %s, so this test resumes no finished directory: %v", raw.RawManifestFile, err)
	}
	copyRawDir(t, whole, finished)
	gitFile := rawPath(raw.RawGitDir, "acme__repo-1.jsonl")
	content, failed := withGitErrors(t, readRaw(t, finished, gitFile), 10)
	writeRaw(t, finished, gitFile, content)

	cfg := fixture.cfg
	cfg.Out = finished
	cfg.Resume = true
	mark, commands := fixture.mark(), len(fixture.gitCommands())
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatalf("the resume of the finished directory: %v", err)
	}

	held := rawFiles(t, whole)
	for _, sent := range fixture.since(mark) {
		if name := answeredFile(sent); name != "" {
			if _, there := held[name]; there {
				t.Errorf("the resume read %s?%s again, whose answer the finished collection had written as %s",
					sent.path, sent.query, name)
			}
		}
		if strings.HasSuffix(sent.path, "/commits") || strings.Contains(sent.path, "/commits/") {
			t.Errorf("the resume walked the base branch again (%s?%s), and the directory holds the merges that walk "+
				"wrote whole", sent.path, sent.query)
		}
	}
	made := mergedPairs(t, fixture.gitCommands()[commands:])
	for _, pair := range failed {
		if !slices.Contains(made, pair) {
			t.Errorf("the resume merged %v and not %s with %s, which git failed to give", made, pair[0], pair[1])
		}
	}
	sameRawDirectories(t, whole, finished)
}

// A collection of several days outlives the collector that started it: the fix that lets it
// resume is a commit of the collector's own repository, and the resume runs from that commit. The
// collector is the one field of the marker a resume may differ in, and the manifest, the marker
// and the collection's standard error name each commit that wrote part of the directory, in
// order, so the window says what read it.
func TestAResumeByAnotherCollectorNamesEachCommitThatWroteTheDirectory(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "raw")
	fixture := newFixture(t, out)
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatalf("the collection: %v", err)
	}
	// The manifest away: the directory reads as the collection that did not finish, which a
	// resume carries on.
	if err := os.Remove(filepath.Join(out, raw.RawManifestFile)); err != nil {
		t.Fatal(err)
	}

	newer := strings.Repeat("c", 40)
	cfg := fixture.cfg
	cfg.Resume = true
	cfg.Collector = newer
	var stderr bytes.Buffer
	cfg.Stderr = &stderr
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatalf("the resume by another collector: %v", err)
	}

	wrote := []string{fixture.cfg.Collector, newer}
	content, err := os.ReadFile(filepath.Join(out, raw.RawManifestFile))
	if err != nil {
		t.Fatal(err)
	}
	var manifest raw.RawManifest
	if err := json.Unmarshal(content, &manifest); err != nil {
		t.Fatalf("read %s: %v", raw.RawManifestFile, err)
	}
	if !slices.Equal(manifest.Collectors, wrote) {
		t.Errorf("%s names the collectors %v, want %v in that order", raw.RawManifestFile, manifest.Collectors, wrote)
	}
	if manifest.Collector != newer {
		t.Errorf("%s names the collector %s, want %s, the one that finished the collection", raw.RawManifestFile,
			manifest.Collector, newer)
	}
	held, marked, err := readMarker(out)
	if err != nil || !marked {
		t.Fatalf("read %s: %v", collectMarkerFile, err)
	}
	if !slices.Equal(held.Collectors, wrote) {
		t.Errorf("%s names the collectors %v, want %v in that order, so a third collector that resumes the directory "+
			"names all three", collectMarkerFile, held.Collectors, wrote)
	}
	for _, commit := range wrote {
		if !strings.Contains(stderr.String(), commit) {
			t.Errorf("the resume said\n%s\nwant %s among the commits it names as having written the directory",
				stderr.String(), commit)
		}
	}
}

// A directory a collector finished before collections marked their directories holds the
// manifest and no marker of its own. Its manifest names the collectors that wrote it, and a
// resume by another collector carries those on with its own, as it carries on the collectors a
// marker names, so the manifest and the marker it writes name each commit that wrote the
// directory, in order.
func TestAResumeOfAFinishedDirectoryWithNoMarkerNamesTheCollectorsOfItsManifest(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "raw")
	fixture := newFixture(t, out)
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatalf("the collection: %v", err)
	}
	removeRaw(t, out, collectMarkerFile)

	newer := strings.Repeat("c", 40)
	cfg := fixture.cfg
	cfg.Resume, cfg.Collector = true, newer
	var stderr bytes.Buffer
	cfg.Stderr = &stderr
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatalf("the resume by another collector: %v", err)
	}

	wrote := []string{fixture.cfg.Collector, newer}
	var manifest raw.RawManifest
	decodeRaw(t, readRaw(t, out, raw.RawManifestFile), &manifest)
	if !slices.Equal(manifest.Collectors, wrote) {
		t.Errorf("%s names the collectors %v, want %v in that order", raw.RawManifestFile, manifest.Collectors, wrote)
	}
	held, marked, err := readMarker(out)
	if err != nil || !marked {
		t.Fatalf("read %s: %v", collectMarkerFile, err)
	}
	if !slices.Equal(held.Collectors, wrote) {
		t.Errorf("%s names the collectors %v, want %v in that order", collectMarkerFile, held.Collectors, wrote)
	}
	for _, commit := range wrote {
		if !strings.Contains(stderr.String(), commit) {
			t.Errorf("the resume said\n%s\nwant %s among the commits it names as having written the directory",
				stderr.String(), commit)
		}
	}
}

// A collection writes the marker of its own configuration at its start, so a resume of a
// directory it leaves is held to the window it was collecting, and the marker carries no token.
func TestACollectionWritesAMarkerOfItsConfigurationAndNoToken(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "raw")
	fixture := newFixture(t, out)
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatalf("the collection: %v", err)
	}
	content, err := os.ReadFile(filepath.Join(out, collectMarkerFile))
	if err != nil {
		t.Fatalf("read the collection's marker: %v", err)
	}
	marker := string(content)
	for _, want := range []string{`"project": "ACME"`, fixtureFrom, fixtureTo, "acme/repo-1"} {
		if !strings.Contains(marker, want) {
			t.Errorf("the marker is\n%s\nwant %s in it", marker, want)
		}
	}
	for _, secret := range []string{fixtureDispatchToken, fixtureGitHubToken} {
		if strings.Contains(marker, secret) {
			t.Errorf("the marker holds a token:\n%s", marker)
		}
	}
}

// An operator names the raw directory as a shell completes it, with a slash at its end, or from
// the directory they stand in: a resume of it and git-wants of it read the directory its plain
// name names, and git-wants names what it names given that plain name.
func TestAResumeAndGitWantsReadADirectoryHoweverItsNameIsSpelled(t *testing.T) {
	// The names from the directory the test stands in are names from the test's own directory,
	// which it moves into, so it runs alone.
	here := t.TempDir()
	t.Chdir(here)
	out := filepath.Join(here, "raw")
	fixture := newFixture(t, out)
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatalf("the collection: %v", err)
	}
	plain := fixture.cfg
	plain.Out, plain.Raw = "", out
	want, err := GitWants(context.Background(), plain)
	if err != nil {
		t.Fatalf("git-wants of %s: %v", out, err)
	}
	for _, row := range []struct {
		name, dir string
	}{
		{name: "with a slash at its end", dir: out + string(filepath.Separator)},
		{name: "from the directory it stands in", dir: "." + string(filepath.Separator) + "raw"},
		{name: "from there with a slash at its end", dir: "raw" + string(filepath.Separator)},
	} {
		t.Run(row.name, func(t *testing.T) {
			cfg := fixture.cfg
			cfg.Out, cfg.Resume = row.dir, true
			if _, err := Collect(context.Background(), cfg); err != nil {
				t.Errorf("the resume of %s: %v", row.dir, err)
			}
			wants := fixture.cfg
			wants.Out, wants.Raw = "", row.dir
			got, err := GitWants(context.Background(), wants)
			if err != nil {
				t.Fatalf("git-wants of %s: %v", row.dir, err)
			}
			if !slices.Equal(got, want) {
				t.Errorf("git-wants of %s named %v, and of %s %v", row.dir, got, out, want)
			}
		})
	}
}

// An input a collection could not read is one the window lacks, until a collection reads it.
// A resume of a finished directory reads the merge queue's settings again, and the manifest it
// writes lists no more the ruleset GitHub refused the collection before it once GitHub serves
// it: the directory it leaves is the one a collection GitHub served it to leaves.
func TestAResumeListsNoMoreAnInputItReadAgain(t *testing.T) {
	t.Parallel()
	dirs := t.TempDir()
	whole, refused := filepath.Join(dirs, "whole"), filepath.Join(dirs, "refused")
	fixture := newFixture(t, whole)
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatalf("the collection GitHub served the ruleset to: %v", err)
	}
	isRuleset := func(input window.UnreadableInput) bool {
		return input.Kind == "ruleset" && input.Subject == fmt.Sprintf("acme/repo-1:%d", fixtureRuleset)
	}

	cfg := fixture.cfg
	cfg.Out = refused
	fixture.refuseRuleset(true)
	collected, err := Collect(context.Background(), cfg)
	fixture.refuseRuleset(false)
	if err != nil {
		t.Fatalf("the collection GitHub refused the ruleset: %v", err)
	}
	if !slices.ContainsFunc(collected.Unread, isRuleset) {
		t.Fatalf("the collection GitHub refused the ruleset lacks the inputs %+v, and none of them is the ruleset: this "+
			"test means nothing", collected.Unread)
	}

	cfg.Resume = true
	resumed, err := Collect(context.Background(), cfg)
	if err != nil {
		t.Fatalf("the resume: %v", err)
	}
	if slices.ContainsFunc(resumed.Unread, isRuleset) {
		t.Errorf("the resume, which GitHub served the ruleset, lacks the inputs %+v, the ruleset among them",
			resumed.Unread)
	}
	sameRawDirectories(t, whole, refused)
}

// answeredFile is the file of the raw directory one request's answer is written as, and "" for a
// request whose answer is no file of its own, such as an issue's detail or a repository's name: a
// resumed collection sends no request of the first kind for a file the collection before it
// wrote.
func answeredFile(sent request) string {
	if key, held := strings.CutPrefix(sent.path, "/api/v1/issues/"); held {
		if key, events := strings.CutSuffix(key, "/events"); events {
			return rawPath(raw.RawEventsDir, key+".jsonl")
		}
		return ""
	}
	parts := strings.Split(strings.TrimPrefix(sent.path, "/"), "/")
	if len(parts) < 4 || parts[0] != "repos" {
		return ""
	}
	dir, rest := parts[1]+"__"+parts[2], parts[3:]
	switch {
	case len(rest) == 2 && rest[0] == "pulls":
		return rawPath(raw.RawPullsDir, dir, rest[1]+".json")
	case len(rest) == 3 && rest[0] == "issues" && rest[2] == "timeline":
		return rawPath(raw.RawTimelinesDir, dir, rest[1]+".jsonl")
	case len(rest) == 2 && rest[0] == "actions" && rest[1] == "runs":
		query, err := url.ParseQuery(sent.query)
		if err != nil || query.Get("event") == "" {
			return ""
		}
		return rawPath(raw.RawRunsDir, dir, query.Get("event")+".jsonl")
	}
	return ""
}

// rawFiles is every file under dir, by its slash-separated name from dir, with its bytes.
func rawFiles(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	files := map[string][]byte{}
	err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		name, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		files[filepath.ToSlash(name)] = content
		return nil
	})
	if err != nil {
		t.Fatalf("read the raw directory %s: %v", dir, err)
	}
	return files
}

// sameRawDirectories fails for each file one directory holds that the other does not, and each
// whose bytes differ.
func sameRawDirectories(t *testing.T, want, got string) {
	t.Helper()
	left, right := rawFiles(t, want), rawFiles(t, got)
	for _, name := range slices.Sorted(maps.Keys(left)) {
		held, there := right[name]
		switch {
		case !there:
			t.Errorf("%s holds no %s, which the uninterrupted collection wrote", got, name)
		case !bytes.Equal(left[name], held):
			t.Errorf("%s's %s is not the uninterrupted collection's:\n got %s\nwant %s", got, name,
				excerpt(held), excerpt(left[name]))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(right)) {
		if _, there := left[name]; !there {
			t.Errorf("%s holds %s, which the uninterrupted collection did not write", got, name)
		}
	}
}

// excerpt is the start of a file's bytes, for a failure that names what differs.
func excerpt(content []byte) string {
	if len(content) > 300 {
		return string(content[:300]) + "..."
	}
	return string(content)
}

// cutFile cuts the file after lines lines and partial bytes of the line that follows, as a stop
// leaves a file a collector was writing.
func cutFile(t *testing.T, path string, lines, partial int) {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	at := 0
	for range lines {
		end := bytes.IndexByte(content[at:], '\n')
		if end < 0 {
			t.Fatalf("%s holds fewer than %d lines", path, lines)
		}
		at += end + 1
	}
	if at+partial > len(content) {
		t.Fatalf("%s is shorter than the %d lines and %d bytes the cut asks for", path, lines, partial)
	}
	if err := os.WriteFile(path, content[:at+partial], 0o644); err != nil {
		t.Fatal(err)
	}
}

// touch sets the file's time, which an older directory's completeness is read by.
func touch(t *testing.T, path string, at time.Time) {
	t.Helper()
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}
