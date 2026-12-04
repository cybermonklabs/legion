package collect

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// The git phase of one repository is the longest part of a collection of a busy one: a merge for
// each head against the base commits it meets, thousands of them, over hours. A collection a stop
// ends in the middle of that phase keeps every block it finished in a record of its own, and a
// resume writes those blocks into the git file and carries on from the pull request after them:
// the files it leaves are the ones an uninterrupted collection leaves, and no merge the blocks it
// took record is made again.
func TestAResumeCarriesOnAGitPhaseFromTheBlocksItFinished(t *testing.T) {
	t.Parallel()
	dirs := t.TempDir()
	whole, stopped := filepath.Join(dirs, "whole"), filepath.Join(dirs, "stopped")
	fixture := newFixture(t, whole)
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatalf("the uninterrupted collection: %v", err)
	}

	// The same window into another directory, stopped where the git phase begins the second pull
	// request of the repository: the first one's block is finished, and the record holds it.
	ctx, stop := context.WithCancel(context.Background())
	cfg := fixture.cfg
	cfg.Out = stopped
	cfg.OnGit = func(argv []string) {
		fixture.recordGit(argv)
		if gitSubcommand(argv) == "merge-base" && slices.Contains(argv, fixture.head20) {
			stop()
		}
	}
	if _, err := Collect(ctx, cfg); err == nil {
		t.Fatal("the collection the stop ended returned no error")
	}
	kept := gitLines(t, filepath.Join(stopped, CollectGitDir, "acme__repo-1.jsonl"))
	if !slices.ContainsFunc(kept, func(line raw.GitLine) bool { return line.Kind == raw.GitDoneLine && line.PR == 10 }) {
		t.Fatalf("the git record holds %d lines and no finished block of #10; this test resumes nothing without one",
			len(kept))
	}
	if _, err := os.Stat(filepath.Join(stopped, raw.RawGitDir, "acme__repo-1.jsonl")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the collection the stop ended left a whole git file (%v), so this test resumes nothing", err)
	}
	took := mergesOf(kept)
	if len(took) == 0 {
		t.Fatal("the blocks the record holds record no merge, so this test proves nothing of the merges a resume makes")
	}

	cfg.OnGit = fixture.recordGit
	cfg.Resume = true
	mark := len(fixture.gitCommands())
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatalf("the resumed collection: %v", err)
	}
	made := mergedPairs(t, fixture.gitCommands()[mark:])
	if len(made) == 0 {
		t.Error("the resumed collection merged nothing at all, so it merged none of the pull requests it had not read")
	}
	for _, pair := range made {
		if slices.Contains(took, pair) {
			t.Errorf("the resumed collection merged %s with %s again, which the blocks it took record", pair[0], pair[1])
		}
	}
	sameRawDirectories(t, whole, stopped)
}

// A collector before this one wrote each repository's git file under a part name, through a
// buffer of a megabyte, so the stop that ended it cut the file wherever that buffer stood: in the
// middle of a line as often as not. A resume takes the blocks of it that are whole, reads the
// pull requests after them again and removes the part, leaving what an uninterrupted collection
// leaves.
func TestAResumeTakesTheWholeBlocksOfAGitFileAStopCut(t *testing.T) {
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

	// The directory as that collector's stop left it: no manifest and no marker of its own, the
	// git file under a part name cut in the middle of the line after the first pull request's
	// block, and no pair verdicts, which it writes once the git file is whole.
	for _, name := range []string{raw.RawManifestFile, CollectMarkerFile,
		rawPath(raw.RawGitPairsDir, "acme__repo-1.jsonl")} {
		if err := os.Remove(filepath.Join(older, name)); err != nil {
			t.Fatal(err)
		}
	}
	git := filepath.Join(older, raw.RawGitDir, "acme__repo-1.jsonl")
	content, err := os.ReadFile(git)
	if err != nil {
		t.Fatal(err)
	}
	done := fmt.Appendf(nil, `{"kind":"done","pr":10,"rule":%q}`+"\n", raw.GitRuleReadHeads)
	at := bytes.Index(content, done)
	if at < 0 {
		t.Fatalf("the git file holds no finished block of #10:\n%s", content)
	}
	blocks := at + len(done)
	cut := content[:blocks+20]
	if blocks+20 >= len(content) || cut[len(cut)-1] == '\n' {
		t.Fatalf("the cut of %d bytes of a file of %d ends at a line's end; this test means a cut in the middle of one",
			len(cut), len(content))
	}
	part := git + ".4242" + partSuffix
	if err := os.WriteFile(part, cut, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(git); err != nil {
		t.Fatal(err)
	}
	// The newest file of the directory is the one its collector was writing; every other file was
	// closed more than the cut window before it, and a resume takes those as whole.
	newest := time.Now()
	for name := range rawFiles(t, older) {
		touch(t, filepath.Join(older, name), newest.Add(-10*time.Minute))
	}
	touch(t, filepath.Join(older, rawPath(raw.RawMergesDir, "acme__repo-1.jsonl")), newest)

	took := mergesOf(parseGitLines(t, content[:blocks]))
	if len(took) == 0 {
		t.Fatal("the whole blocks of the part record no merge, so this test proves nothing of the merges a resume makes")
	}
	cfg.Resume = true
	mark := len(fixture.gitCommands())
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatalf("the resumed collection: %v", err)
	}
	if _, err := os.Stat(part); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the resumed collection left %s (%v), whose whole blocks it took", part, err)
	}
	made := mergedPairs(t, fixture.gitCommands()[mark:])
	if len(made) == 0 {
		t.Error("the resumed collection merged nothing at all, so it read none of the pull requests the cut left out")
	}
	for _, pair := range made {
		if slices.Contains(took, pair) {
			t.Errorf("the resumed collection merged %s with %s again, which the whole blocks of the part record",
				pair[0], pair[1])
		}
	}
	sameRawDirectories(t, whole, older)
}

// A repository's pair verdicts are its longest merges after its heads': one for each pair of pull
// requests whose stretches and paths meet, up to twenty thousand of them. A collection writes the
// lines of each batch it merges into a record of its own as it merges it, and a resume takes the
// verdicts that record holds and merges only the pairs after them.
func TestAResumeTakesThePairVerdictsItsRecordHolds(t *testing.T) {
	t.Parallel()
	dirs := t.TempDir()
	whole, stopped := filepath.Join(dirs, "whole"), filepath.Join(dirs, "stopped")
	fixture := newFixture(t, whole)
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatalf("the uninterrupted collection: %v", err)
	}
	cfg := fixture.cfg
	cfg.Out = stopped
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatalf("the collection of the directory the stop ended: %v", err)
	}

	// The directory as a stop between the last batch of merges and the write of the pairs file
	// leaves it: the manifest away, and the verdicts in the record alone.
	name := rawPath(raw.RawGitPairsDir, "acme__repo-1.jsonl")
	verdicts, err := os.ReadFile(filepath.Join(stopped, name))
	if err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(stopped, CollectGitPairsDir, "acme__repo-1.jsonl")
	if err := os.MkdirAll(filepath.Dir(record), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(record, verdicts, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, away := range []string{raw.RawManifestFile, name} {
		if err := os.Remove(filepath.Join(stopped, away)); err != nil {
			t.Fatal(err)
		}
	}

	cfg.Resume = true
	mark := len(fixture.gitCommands())
	collected, err := Collect(context.Background(), cfg)
	if err != nil {
		t.Fatalf("the resumed collection: %v", err)
	}
	if merges := mergeCommands(fixture.gitCommands()[mark:]); len(merges) > 0 {
		t.Errorf("the resumed collection ran %d merges, and its directory holds every reading and every pair verdict "+
			"it would have made: %v", len(merges), merges)
	}
	if collected.Pairs == 0 {
		t.Errorf("the resumed collection counted %d pairs merged, want those its record holds", collected.Pairs)
	}
	sameRawDirectories(t, whole, stopped)
}

// gitLines is the collector's git lines of the file, read as the readers of a raw directory read
// them.
func gitLines(t *testing.T, path string) []raw.GitLine {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return parseGitLines(t, content)
}

// parseGitLines is the collector's git lines of content.
func parseGitLines(t *testing.T, content []byte) []raw.GitLine {
	t.Helper()
	var lines []raw.GitLine
	for _, line := range bytes.Split(bytes.TrimSuffix(content, []byte("\n")), []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		read, err := raw.ParseGitLine(line)
		if err != nil {
			t.Fatalf("the git line %s: %v", line, err)
		}
		lines = append(lines, read)
	}
	return lines
}

// mergesOf is each merge of a head with a base commit the git lines record, as the pair of
// commits a merge names them.
func mergesOf(lines []raw.GitLine) [][2]string {
	var merged [][2]string
	for _, line := range lines {
		if line.Kind != raw.GitReadingLine {
			continue
		}
		for _, verdict := range line.Head.Verdicts {
			merged = append(merged, [2]string{verdict.Base, line.Head.SHA})
		}
	}
	return merged
}

// mergeCommands is every `git merge-tree` of the command lines, in order.
func mergeCommands(argv [][]string) [][]string {
	var merges [][]string
	for _, command := range argv {
		if gitSubcommand(command) == "merge-tree" {
			merges = append(merges, command)
		}
	}
	return merges
}

// mergedPairs is the pair of commits each `git merge-tree` of the command lines merged. A
// collection merges in batches read from standard input, which name no commit on their command
// line, and this fixture's repository has a merge a command for every pair: a batch here would
// leave the test counting nothing, and fails it.
func mergedPairs(t *testing.T, argv [][]string) [][2]string {
	t.Helper()
	var merged [][2]string
	for _, command := range mergeCommands(argv) {
		pair := [2]string{command[len(command)-2], command[len(command)-1]}
		if !raw.IsCommitSHA(pair[0]) || !raw.IsCommitSHA(pair[1]) {
			t.Fatalf("the collection ran %v, which names no pair of commits of its own", command)
		}
		merged = append(merged, pair)
	}
	return merged
}
