package collect

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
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
	kept := gitLines(t, filepath.Join(stopped, collectGitDir, "acme__repo-1.jsonl"))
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
	for _, name := range []string{raw.RawManifestFile, collectMarkerFile,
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
	done := jsonLine(t, raw.GitDoneFields{Kind: raw.GitDoneLine, PR: 10, Rule: raw.GitRuleReadHeads, Clone: true})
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
	record := filepath.Join(stopped, collectGitPairsDir, "acme__repo-1.jsonl")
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

// A verdict git failed to give is a failure of the collection and no fact of the window: the
// merge of two commits a clone holds answers the same way every time it is made, and a reading
// the window lacks is one the model decides where git could have answered it. A resume reads
// again every block of the git record, every pair of its pairs record and every whole file of
// either that holds one, keeping in its memo the verdicts they hold, so that only the merges git
// failed to give are made again and the directory it leaves is the one an uninterrupted
// collection leaves.
func TestAResumeReadsAgainWhatGitFailedToGive(t *testing.T) {
	t.Parallel()
	gitFile := rawPath(raw.RawGitDir, "acme__repo-1.jsonl")
	pairsFile := rawPath(raw.RawGitPairsDir, "acme__repo-1.jsonl")
	for _, row := range []struct {
		name string
		// holds leaves the directory as the collection that met the failures left it, and
		// answers each merge git failed to give, which the resume must make again.
		holds func(t *testing.T, dir string) [][2]string
	}{
		{
			name: "the git record of a collection a stop ended in its git phase",
			holds: func(t *testing.T, dir string) [][2]string {
				t.Helper()
				record, failed := withGitErrors(t, readRaw(t, dir, gitFile), 10)
				writeRecord(t, dir, rawPath(collectGitDir, "acme__repo-1.jsonl"), record)
				removeRaw(t, dir, raw.RawManifestFile, gitFile, pairsFile)
				return failed
			},
		},
		{
			name: "the whole git file of a collection that reached its pair verdicts",
			holds: func(t *testing.T, dir string) [][2]string {
				t.Helper()
				content, failed := withGitErrors(t, readRaw(t, dir, gitFile), 10)
				writeRaw(t, dir, gitFile, content)
				removeRaw(t, dir, raw.RawManifestFile)
				return failed
			},
		},
		{
			name: "the pairs record of a collection a stop ended in its pairs",
			holds: func(t *testing.T, dir string) [][2]string {
				t.Helper()
				record, failed := withPairErrors(t, readRaw(t, dir, pairsFile))
				writeRecord(t, dir, rawPath(collectGitPairsDir, "acme__repo-1.jsonl"), record)
				removeRaw(t, dir, raw.RawManifestFile, pairsFile)
				return failed
			},
		},
		{
			name: "the whole pair verdicts of a collection that wrote them",
			holds: func(t *testing.T, dir string) [][2]string {
				t.Helper()
				content, failed := withPairErrors(t, readRaw(t, dir, pairsFile))
				writeRaw(t, dir, pairsFile, content)
				removeRaw(t, dir, raw.RawManifestFile)
				return failed
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			dirs := t.TempDir()
			whole, failed := filepath.Join(dirs, "whole"), filepath.Join(dirs, "failed")
			fixture := newFixture(t, whole)
			if _, err := Collect(context.Background(), fixture.cfg); err != nil {
				t.Fatalf("the uninterrupted collection: %v", err)
			}
			// The same directory as the collection whose merges git refused left it: the two
			// collections of one window write one directory, byte for byte.
			copyRawDirectory(t, whole, failed)
			again := row.holds(t, failed)
			if len(again) == 0 {
				t.Fatal("the directory holds no merge git failed to give, so this test proves nothing")
			}

			cfg := fixture.cfg
			cfg.Out = failed
			cfg.Resume = true
			var said strings.Builder
			cfg.Stderr = &said
			mark := len(fixture.gitCommands())
			if _, err := Collect(context.Background(), cfg); err != nil {
				t.Fatalf("the resumed collection: %v", err)
			}

			made := mergedPairs(t, fixture.gitCommands()[mark:])
			for _, pair := range again {
				if !slices.Contains(made, pair) {
					t.Errorf("the resumed collection merged %v and not %s with %s, which git failed to give",
						made, pair[0], pair[1])
				}
			}
			held := mergesOf(gitLines(t, filepath.Join(whole, gitFile)))
			for _, pair := range made {
				if slices.Contains(held, pair) && !slices.Contains(again, pair) {
					t.Errorf("the resumed collection merged %s with %s again, whose verdict its memo holds from the "+
						"readings it took", pair[0], pair[1])
				}
			}
			if !strings.Contains(said.String(), "acme/repo-1") {
				t.Errorf("the resumed collection said %q, and said nowhere which repository it reads again", said.String())
			}
			sameRawDirectories(t, whole, failed)
		})
	}
}

// A collection that finished wrote its pair verdicts whole and took its record of merged
// verdicts away with it. A resume of its directory whose pairs file holds a pair git failed to
// give before pairs git gave a verdict of merges the failed pair alone: the verdicts after it are
// git's own, and stand in its memo as the lines before it do.
func TestAResumeMergesAgainOnlyThePairGitFailedToGive(t *testing.T) {
	t.Parallel()
	dirs := t.TempDir()
	whole, failed := filepath.Join(dirs, "whole"), filepath.Join(dirs, "failed")
	fixture := newFixtureOfThreePairs(t, whole)
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatalf("the uninterrupted collection: %v", err)
	}
	pairsFile := rawPath(raw.RawGitPairsDir, "acme__repo-1.jsonl")
	copyRawDirectory(t, whole, failed)
	content, again := withPairErrors(t, readRaw(t, failed, pairsFile))
	writeRaw(t, failed, pairsFile, content)
	lines := pairVerdicts(t, failed)
	if len(again) != 1 || len(lines) < 2 || lines[0].Kind != raw.GitPairMissingKind ||
		!slices.ContainsFunc(lines[1:], func(line raw.PairVerdictLine) bool { return line.Kind == raw.GitPairKind }) {
		t.Fatalf("the pairs file holds %+v, and this test means nothing unless its first line is a pair git failed "+
			"to give and a verdict git gave follows it", lines)
	}

	cfg := fixture.cfg
	cfg.Out = failed
	cfg.Resume = true
	mark := len(fixture.gitCommands())
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatalf("the resume: %v", err)
	}
	merges := mergeCommands(fixture.gitCommands()[mark:])
	if len(merges) != 1 || !slices.Equal(merges[0][len(merges[0])-2:], again[0][:]) {
		t.Errorf("the resume ran the merges %v, want the one merge of %s with %s, which git failed to give",
			merges, again[0][0], again[0][1])
	}
	sameRawDirectories(t, whole, failed)
}

// A head or a base commit the clone does not hold is a fact of the clone and no failure of the
// collection: the resume takes the block of the git record that holds it as it stands, merges
// nothing of it again, and writes what that block holds into the git file.
func TestAResumeTakesABlockWhoseHeadTheCloneLacks(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "raw")
	fixture := newFixture(t, out)
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatalf("the collection: %v", err)
	}
	gitFile := rawPath(raw.RawGitDir, "acme__repo-1.jsonl")
	record, unreachable := withHeadsUnreachable(t, readRaw(t, out, gitFile), 20)
	writeRecord(t, out, rawPath(collectGitDir, "acme__repo-1.jsonl"), record)
	removeRaw(t, out, raw.RawManifestFile, gitFile, rawPath(raw.RawGitPairsDir, "acme__repo-1.jsonl"))

	cfg := fixture.cfg
	cfg.Resume = true
	// The clone this resume is given holds every commit of the repository but the head of #20,
	// which the record names as one no clone held: a resume whose clone holds that commit reads
	// the block again instead (TestAResumeReadsAgainACommitTheCloneHoldsNow).
	clone, _ := cloneOfBranches(t, fixture.clone, "main", "head-10")
	cfg.GitDirs = map[string]string{"acme/repo-1": clone}
	mark := len(fixture.gitCommands())
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatalf("the resumed collection: %v", err)
	}

	written := readRaw(t, out, gitFile)
	if !bytes.Contains(written, unreachable) {
		t.Errorf("the git file the resume wrote holds\n%s\nwant the block of #20 the record holds, with %s",
			written, unreachable)
	}
	for _, pair := range mergedPairs(t, fixture.gitCommands()[mark:]) {
		if pair[1] == fixture.head20 || pair[0] == fixture.head20 {
			t.Errorf("the resumed collection merged %s with %s, and the record it took holds the head of #20 as one "+
				"the clone does not hold", pair[0], pair[1])
		}
	}
}

// A head or a base commit no clone held is an input the window lacks until an operator fetches
// that commit by its sha, which the simulator's page has them do before the collection that
// follows: most of the commits the tool names are heads a force push replaced, which no refspec
// of a pull request reaches. A resume given a clone that holds the commit now reads the block
// naming it again, whether that block stands in the git record of a collection a stop ended or
// in the whole git file of one that finished, so the readings that rest on it are git's own
// rather than the model's. One whose clone still lacks it takes that block as it stands and
// merges nothing at all.
func TestAResumeReadsAgainACommitTheCloneHoldsNow(t *testing.T) {
	t.Parallel()
	gitFile := rawPath(raw.RawGitDir, "acme__repo-1.jsonl")
	for _, row := range []struct {
		name string
		// branches are the branches of the repository the clone of the collection before this
		// one held, and fetched the ones the operator's fetch brings into it after that
		// collection; pr and head are the pull request and the head whose reading it lacked,
		// and reason what the git file gives for it.
		branches, fetched []string
		pr                int
		head              func(f *fixture) string
		reason            string
	}{
		{
			name: "a head of a pull request", branches: []string{"main", "head-10"}, fetched: []string{"head-20"},
			pr: 20, head: func(f *fixture) string { return f.head20 }, reason: raw.GitHeadUnreachable,
		},
		{
			name: "the base commits the heads are read against", branches: []string{"head-10", "head-20"},
			fetched: []string{"main"},
			pr:      20, head: func(f *fixture) string { return f.head20 }, reason: raw.GitBaseUnreachable,
		},
	} {
		for _, carrier := range []struct {
			name  string
			holds func(t *testing.T, dir string)
		}{
			{
				name: "its git record",
				holds: func(t *testing.T, dir string) {
					t.Helper()
					writeRecord(t, dir, rawPath(collectGitDir, "acme__repo-1.jsonl"), readRaw(t, dir, gitFile))
					removeRaw(t, dir, raw.RawManifestFile, gitFile)
				},
			},
			{
				name: "its whole git file",
				holds: func(t *testing.T, dir string) {
					t.Helper()
					removeRaw(t, dir, raw.RawManifestFile)
				},
			},
		} {
			t.Run(row.name+", "+carrier.name, func(t *testing.T) {
				t.Parallel()
				dirs := t.TempDir()
				whole, lacked := filepath.Join(dirs, "whole"), filepath.Join(dirs, "lacked")
				fixture := newFixture(t, whole)
				if _, err := Collect(context.Background(), fixture.cfg); err != nil {
					t.Fatalf("the collection whose clone holds every commit: %v", err)
				}
				// The same window collected against a clone the operator had not fetched that
				// commit into: git could read nothing that rests on it.
				clone, fetch := cloneOfBranches(t, fixture.clone, row.branches...)
				cfg := fixture.cfg
				cfg.Out = lacked
				cfg.GitDirs = map[string]string{"acme/repo-1": clone}
				if _, err := Collect(context.Background(), cfg); err != nil {
					t.Fatalf("the collection whose clone lacks the commit: %v", err)
				}
				head := row.head(fixture)
				if !slices.ContainsFunc(gitLines(t, filepath.Join(lacked, gitFile)), func(line raw.GitLine) bool {
					return line.Kind == raw.GitMissingLine && line.Missing.PR == row.pr &&
						line.Missing.Head == head && line.Missing.Reason == row.reason
				}) {
					t.Fatalf("the collection wrote no %s of the head %s of #%d, so this test proves nothing:\n%s",
						row.reason, head, row.pr, readRaw(t, lacked, gitFile))
				}

				// A resume whose clone still lacks the commit: the fact is the clone's own, and
				// the block stands as the collection before this one wrote it.
				stands := filepath.Join(dirs, "stands")
				copyRawDirectory(t, lacked, stands)
				carrier.holds(t, stands)
				cfg.Out = stands
				cfg.Resume = true
				var stood strings.Builder
				cfg.Stderr = &stood
				mark := len(fixture.gitCommands())
				if _, err := Collect(context.Background(), cfg); err != nil {
					t.Fatalf("the resume whose clone still lacks the commit: %v", err)
				}
				if merges := mergeCommands(fixture.gitCommands()[mark:]); len(merges) > 0 {
					t.Errorf("the resume whose clone still lacks the commit made %d merges, the first `%s`; the "+
						"blocks it took hold every reading it has", len(merges), strings.Join(merges[0], " "))
				}
				sameRawDirectories(t, lacked, stands)

				// The operator's fetch of that commit, and the resume that reads it.
				fetch(row.fetched...)
				again := filepath.Join(dirs, "again")
				copyRawDirectory(t, lacked, again)
				carrier.holds(t, again)
				cfg.Out = again
				var said strings.Builder
				cfg.Stderr = &said
				if _, err := Collect(context.Background(), cfg); err != nil {
					t.Fatalf("the resume whose clone holds the commit: %v", err)
				}
				read, held := headReading(gitLines(t, filepath.Join(again, gitFile)), row.pr, head)
				switch {
				case !held:
					t.Errorf("the git file the resume wrote holds no reading of the head %s of #%d:\n%s",
						head, row.pr, readRaw(t, again, gitFile))
				case len(read.Verdicts) == 0:
					t.Errorf("the resume read the head %s of #%d against no base commit of its chain, and the "+
						"clone holds the commit the collection before it lacked", head, row.pr)
				}
				if !strings.Contains(said.String(), "acme/repo-1") {
					t.Errorf("the resume said %q, and said nowhere which repository it reads again", said.String())
				}
				sameRawDirectories(t, whole, again)
			})
		}
	}
}

// The commit a pull request's tip is read from is a fact of this collection's own reading of
// the repository: a collector that read a tip from the window's merges alone wrote the pull
// line of such a pull request naming no commit at all, and left every head of one whose base
// branch those merges name no commit of unread (readTip). A resume reads such a block again,
// whichever carrier the directory holds it in, and says why on its standard error: the verdicts
// the block holds stand in the memo, so no merge is made twice, and the heads gain their
// readings once the clone holds that commit. The git file and the pair verdicts it leaves are
// the ones an uninterrupted collection of this window writes.
func TestAResumeReadsAgainABlockNamingAnotherMergeCommitThanThisCollectionsOwn(t *testing.T) {
	t.Parallel()
	gitFile := rawPath(raw.RawGitDir, "acme__repo-1.jsonl")
	for _, carrier := range []struct {
		name  string
		holds func(t *testing.T, dir string, blocks []byte)
	}{
		{
			name: "its git record",
			holds: func(t *testing.T, dir string, blocks []byte) {
				t.Helper()
				writeRecord(t, dir, rawPath(collectGitDir, "acme__repo-1.jsonl"), blocks)
				removeRaw(t, dir, raw.RawManifestFile, gitFile)
			},
		},
		{
			name: "its whole git file",
			holds: func(t *testing.T, dir string, blocks []byte) {
				t.Helper()
				writeRaw(t, dir, gitFile, blocks)
				removeRaw(t, dir, raw.RawManifestFile)
			},
		},
	} {
		t.Run(carrier.name, func(t *testing.T) {
			t.Parallel()
			dirs := t.TempDir()
			whole, lacked := filepath.Join(dirs, "whole"), filepath.Join(dirs, "lacked")
			fixture := newFixtureOnADeletedBase(t, whole)
			if _, err := Collect(context.Background(), fixture.cfg); err != nil {
				t.Fatalf("the collection whose clone holds every commit: %v", err)
			}
			// The same window collected against a clone of the pull requests' heads, which
			// holds no commit GitHub records a pull request merged as.
			clone, fetch := cloneOfBranches(t, fixture.clone, "main", "head-10", "head-20")
			cfg := fixture.cfg
			cfg.Out = lacked
			cfg.GitDirs = map[string]string{"acme/repo-1": clone}
			if _, err := Collect(context.Background(), cfg); err != nil {
				t.Fatalf("the collection whose clone lacks that commit: %v", err)
			}

			// Those blocks as the collector that read a tip from the window's merges alone
			// wrote them, and the operator's fetch of the commit this collection reads it from.
			blocks := withoutTheMergeCommit(t, readRaw(t, lacked, gitFile), 20)
			again := filepath.Join(dirs, "again")
			copyRawDirectory(t, lacked, again)
			carrier.holds(t, again, blocks)
			fetch("merge-20")
			cfg.Out = again
			cfg.Resume = true
			var said strings.Builder
			cfg.Stderr = &said
			if _, err := Collect(context.Background(), cfg); err != nil {
				t.Fatalf("the resume of the blocks of another reading: %v", err)
			}

			read, held := headReading(gitLines(t, filepath.Join(again, gitFile)), 20, fixture.head20)
			switch {
			case !held:
				t.Errorf("the git file the resume wrote holds no reading of the head %s of #20:\n%s",
					fixture.head20, readRaw(t, again, gitFile))
			case len(read.Verdicts) == 0:
				t.Errorf("the resume read the head of #20 against no base commit of its chain, and the clone " +
					"holds the commit its tip is read from")
			}
			if !strings.Contains(said.String(), fixture.merge20) {
				t.Errorf("the resume said %q, and said nowhere that the block of #20 names another commit than "+
					"%s, the one it reads that pull request's tip from", said.String(), fixture.merge20)
			}
			// The files of the repository an uninterrupted collection of this window writes: the
			// block read again carries the commit this collection reads the tip from, and the
			// readings and pair verdicts that rest on it.
			for _, name := range []string{gitFile, rawPath(raw.RawGitPairsDir, "acme__repo-1.jsonl")} {
				if got, want := readRaw(t, again, name), readRaw(t, whole, name); !bytes.Equal(got, want) {
					t.Errorf("the %s the resume wrote is not the uninterrupted collection's:\n got %s\nwant %s",
						name, got, want)
				}
			}
		})
	}
}

// withoutTheMergeCommit is the git lines with the commit the pull request's pull line names as
// the one GitHub records it merged as taken away, as a collector that read a tip from the
// window's merges alone wrote them.
func withoutTheMergeCommit(t *testing.T, content []byte, pr int) []byte {
	t.Helper()
	var written []byte
	named := false
	for _, line := range parseGitLines(t, content) {
		if line.Kind == raw.GitPullLine && line.PR == pr && line.Pull.Merge != "" {
			line.Pull.Merge, named = "", true
		}
		written = append(written, gitLineBytes(t, line)...)
	}
	if !named {
		t.Fatalf("the block of #%d names no merge commit, so this test proves nothing:\n%s", pr, content)
	}
	return written
}

// Four repositories of the recorded windows were read with no clone given, so every head and
// base commit of them is an input the window lacks. A resume given a clone of one of them reads
// it again, whether its readings stand in the git record of a collection a stop ended or in the
// whole git file of one that finished, and says on its standard error why.
func TestAResumeGivenACloneReadsAgainWhatWasReadWithNone(t *testing.T) {
	t.Parallel()
	gitFile := rawPath(raw.RawGitDir, "acme__repo-1.jsonl")
	for _, row := range []struct {
		name  string
		holds func(t *testing.T, dir string)
	}{
		{
			name: "its git record",
			holds: func(t *testing.T, dir string) {
				t.Helper()
				writeRecord(t, dir, rawPath(collectGitDir, "acme__repo-1.jsonl"), readRaw(t, dir, gitFile))
				removeRaw(t, dir, raw.RawManifestFile, gitFile)
			},
		},
		{
			name: "its whole git file",
			holds: func(t *testing.T, dir string) {
				t.Helper()
				removeRaw(t, dir, raw.RawManifestFile)
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			dirs := t.TempDir()
			whole, none := filepath.Join(dirs, "whole"), filepath.Join(dirs, "none")
			fixture := newFixture(t, whole)
			if _, err := Collect(context.Background(), fixture.cfg); err != nil {
				t.Fatalf("the collection with the clone given: %v", err)
			}
			// The same window collected with no clone of the repository at all: git read
			// nothing of it, and every head and base commit of it is an input it lacks.
			noClone := fixture.cfg
			noClone.Out = none
			noClone.GitDirs = nil
			if _, err := Collect(context.Background(), noClone); err != nil {
				t.Fatalf("the collection with no clone: %v", err)
			}
			if read := gitLines(t, filepath.Join(none, gitFile)); slices.ContainsFunc(read,
				func(line raw.GitLine) bool { return line.Kind == raw.GitReadingLine }) {
				t.Fatal("the collection with no clone read a head all the same, so this test proves nothing")
			}
			row.holds(t, none)

			cfg := fixture.cfg
			cfg.Out = none
			cfg.Resume = true
			var said strings.Builder
			cfg.Stderr = &said
			mark := len(fixture.gitCommands())
			if _, err := Collect(context.Background(), cfg); err != nil {
				t.Fatalf("the resume given the clone: %v", err)
			}
			if made := mergedPairs(t, fixture.gitCommands()[mark:]); len(made) == 0 {
				t.Error("the resume given the clone merged nothing, and the record it read holds no verdict of git's")
			}
			if !strings.Contains(said.String(), "acme/repo-1") {
				t.Errorf("the resume said %q, and said nowhere which repository it reads again", said.String())
			}
			sameRawDirectories(t, whole, none)
		})
	}
}

// A resume carries a repository's git phase on from the blocks its record holds: the blocks at
// its start go into the git file first, and each block the record holds after one the resume
// reads again goes in at its own place. Each is the record's own bytes, however long its lines
// run: a commit line of a busy repository names thousands of paths, hundreds of kilobytes, and
// the record of one is gigabytes.
func TestAResumeWritesTheBlocksOfAGitRecordItKeepsAsTheRecordHoldsThem(t *testing.T) {
	t.Parallel()
	gitFile := rawPath(raw.RawGitDir, "acme__repo-1.jsonl")
	dirs := t.TempDir()
	whole, failed := filepath.Join(dirs, "whole"), filepath.Join(dirs, "failed")
	fixture := newFixture(t, whole)
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatalf("the uninterrupted collection: %v", err)
	}
	content := readRaw(t, whole, gitFile)
	// The git file with the paths of each base commit and of #20's readings run long. The
	// verdicts and the pairs are chosen by those paths as before: no head changes a path padded
	// in. Whitespace on the padded lines must survive too, not just their parsed values.
	long := withLongPaths(t, content, 20)
	// The record of a collection whose merges of #10's heads git failed to give: the base
	// commits' block stands at its start, #10's is read again, and #20's after it is kept.
	record, again := withGitErrors(t, content, 10)
	record = withLongPaths(t, record, 20)
	if len(again) == 0 {
		t.Fatal("the record holds no merge git failed to give, so the resume reads no block again and this test " +
			"proves nothing of the blocks after one")
	}
	copyRawDirectory(t, whole, failed)
	writeRecord(t, failed, rawPath(collectGitDir, "acme__repo-1.jsonl"), record)
	removeRaw(t, failed, raw.RawManifestFile, gitFile, rawPath(raw.RawGitPairsDir, "acme__repo-1.jsonl"))

	cfg := fixture.cfg
	cfg.Out = failed
	cfg.Resume = true
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatalf("the resumed collection: %v", err)
	}
	if got := readRaw(t, failed, gitFile); !bytes.Equal(got, long) {
		at := 0
		for at < min(len(got), len(long)) && got[at] == long[at] {
			at++
		}
		t.Errorf("the git file the resume wrote, of %d bytes, is not the record's blocks with #10's read again, "+
			"of %d bytes: the two differ from byte %d", len(got), len(long), at)
	}

	// The next resume takes that finished git file without writing its blocks again. Its
	// manifest must name the digest of all of those original bytes, including the whitespace.
	reused, err := Collect(context.Background(), cfg)
	if err != nil {
		t.Fatalf("the resume of the finished git file: %v", err)
	}
	if got, want := reused.Files[gitFile], fmt.Sprintf("%x", sha256.Sum256(long)); got != want {
		t.Errorf("the resumed git file has the digest %s; want %s, of its original bytes", got, want)
	}
}

// A resume of a directory whose git file holds no whole block past some byte, which a disk that
// lost the file's tail or a hand edit leaves, refuses it, naming that byte and why the bytes
// there hold no whole block, however long the lines before them run: the operator reads from it
// which file to collect again.
func TestAResumeRefusesAGitFileThatHoldsNoWholeBlockPastAByte(t *testing.T) {
	t.Parallel()
	gitFile := rawPath(raw.RawGitDir, "acme__repo-1.jsonl")
	dirs := t.TempDir()
	whole := filepath.Join(dirs, "whole")
	fixture := newFixture(t, whole)
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatalf("the collection: %v", err)
	}
	// The whole block, the base commits', of one commit line longer than the buffer a reader of
	// lines starts with, and the lines of #20's block after it.
	commits := jsonLine(t, raw.GitCommitFields{Kind: raw.GitCommitLine, SHA: fixture.base2,
		Paths: paddedPaths("shared.txt")})
	commits = append(commits, jsonLine(t, raw.GitDoneFields{Kind: raw.GitDoneLine, Rule: raw.GitRuleReadHeads,
		Clone: true})...)
	pull := jsonLine(t, raw.GitPullFields{Kind: raw.GitPullLine, PR: 20, Base: "main", BaseChanges: []time.Time{},
		Heads: 1})
	head := jsonLine(t, raw.GitHeadFields{Kind: raw.GitHeadLine, PR: 20, SHA: fixture.head20,
		At: at(t, "2001-03-05T09:55:00Z"), From: raw.GitHeadCommit})
	reading := jsonLine(t, raw.GitReadingFields{Kind: raw.GitReadingLine, PR: 20, SHA: fixture.head20,
		Tip: fixture.base3, MergeBase: fixture.base1, Paths: paddedPaths("shared.txt"), Verdicts: []raw.GitVerdict{}})
	for _, row := range []struct {
		name    string
		tail    []byte
		refusal string
	}{
		{name: "a long line that lacks its line break", tail: reading[:len(reading)-1],
			refusal: "its last line does not end"},
		{name: "a long line cut in the middle after the first line of a block",
			tail:    append(slices.Clone(pull), reading[:len(reading)/2]...),
			refusal: "it ends in the middle of a block, at no done line"},
		{name: "a block whose lines end before its done line", tail: append(slices.Clone(pull), head...),
			refusal: "it ends in the middle of a block, at no done line"},
		{name: "a line of no kind the format holds", tail: []byte(`{"kind":"commits"}` + "\n"),
			refusal: `a git line of the kind "commits", which the format holds none of`},
	} {
		t.Run(row.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "raw")
			copyRawDirectory(t, whole, dir)
			removeRaw(t, dir, raw.RawManifestFile)
			writeRaw(t, dir, gitFile, append(slices.Clone(commits), row.tail...))
			cfg := fixture.cfg
			cfg.Out = dir
			cfg.Resume = true
			_, err := Collect(context.Background(), cfg)
			want := fmt.Sprintf("the git file of acme/repo-1 of the collection before this one holds no whole block "+
				"past its byte %d: %s", len(commits), row.refusal)
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("the resume ended with %v; want an error saying %q", err, want)
			}
		})
	}
}

// withLongPaths is the git lines with the paths of each base commit and of each reading of the
// pull request padded with paths no commit of the fixture's repository changes, as the lines of
// a busy repository run.
func withLongPaths(t *testing.T, content []byte, pr int) []byte {
	t.Helper()
	var written []byte
	commits, readings := 0, 0
	for _, line := range parseGitLines(t, content) {
		padded := false
		switch {
		case line.Kind == raw.GitCommitLine:
			line.Commit.Paths = paddedPaths(line.Commit.Paths...)
			commits++
			padded = true
		case line.Kind == raw.GitReadingLine && line.PR == pr:
			line.Head.Paths = paddedPaths(line.Head.Paths...)
			readings++
			padded = true
		}
		if padded {
			written = append(written, ' ', '\t')
		}
		written = append(written, gitLineBytes(t, line)...)
	}
	if commits == 0 || readings == 0 {
		t.Fatalf("the git lines hold %d commit lines and %d readings of #%d, so this test proves nothing:\n%s",
			commits, readings, pr, content)
	}
	return written
}

// paddedPaths is the paths with seventy thousand paths no commit of the fixture's repository
// changes, sorted: a list that runs a git line past the reader's buffer as well as 64 KiB.
func paddedPaths(paths ...string) []string {
	padded := slices.Clone(paths)
	for i := range 70000 {
		padded = append(padded, fmt.Sprintf("pad/%05d.txt", i))
	}
	slices.Sort(padded)
	return padded
}

// withGitErrors is the git lines with the verdicts of each reading of the pull request taken
// away and an input of the reason git-error in their place, as the collection whose merge lost
// the directory it was writing its objects into recorded them, and each merge so taken away.
func withGitErrors(t *testing.T, content []byte, pr int) ([]byte, [][2]string) {
	t.Helper()
	var written []byte
	var failed [][2]string
	for _, line := range parseGitLines(t, content) {
		if line.Kind != raw.GitReadingLine || line.PR != pr || len(line.Head.Verdicts) == 0 {
			written = append(written, gitLineBytes(t, line)...)
			continue
		}
		head := line.Head
		for _, verdict := range head.Verdicts {
			failed = append(failed, [2]string{verdict.Base, head.SHA})
		}
		written = append(written, jsonLine(t, raw.GitReadingFields{Kind: raw.GitReadingLine, PR: pr, SHA: head.SHA,
			Tip: head.Tip, MergeBase: head.MergeBase, Paths: orEmpty(head.Paths), Verdicts: []raw.GitVerdict{}})...)
		written = append(written, jsonLine(t, raw.GitMissingFields{Kind: raw.GitMissingLine, PR: pr, Head: head.SHA,
			Base: head.Verdicts[0].Base, Reason: raw.GitError,
			Detail: "git merge-tree of the head with the base commit exited 128: error: unable to create temporary " +
				"file: No such file or directory"})...)
	}
	return written, failed
}

// withHeadsUnreachable is the git lines with each reading of the pull request taken away and the
// head as one the clone does not hold in its place, and the line it wrote for the last of them.
func withHeadsUnreachable(t *testing.T, content []byte, pr int) ([]byte, []byte) {
	t.Helper()
	var written, missing []byte
	for _, line := range parseGitLines(t, content) {
		if line.Kind != raw.GitReadingLine || line.PR != pr {
			written = append(written, gitLineBytes(t, line)...)
			continue
		}
		missing = jsonLine(t, raw.GitMissingFields{Kind: raw.GitMissingLine, PR: pr, Head: line.Head.SHA,
			Reason: raw.GitHeadUnreachable,
			Detail: "the clone does not hold the head, and a collection asks the remote for nothing"})
		written = append(written, missing...)
	}
	if len(missing) == 0 {
		t.Fatalf("no reading of #%d stands in\n%s", pr, content)
	}
	return written, missing
}

// withPairErrors is the pair verdicts with git's verdict of the first pair taken away and the
// reason git-error in its place, and the pair of heads so taken away.
func withPairErrors(t *testing.T, content []byte) ([]byte, [][2]string) {
	t.Helper()
	var written []byte
	var failed [][2]string
	for _, line := range bytes.Split(bytes.TrimSuffix(content, []byte("\n")), []byte("\n")) {
		verdict, err := raw.ParsePairLine(line)
		if err != nil {
			t.Fatalf("the pair verdict %s: %v", line, err)
		}
		if verdict.Kind != raw.GitPairKind || len(failed) > 0 {
			written = append(append(written, line...), '\n')
			continue
		}
		failed = append(failed, [2]string{verdict.Head1, verdict.Head2})
		written = append(written, jsonLine(t, raw.PairVerdictLine{Kind: raw.GitPairMissingKind, PR1: verdict.PR1,
			Head1: verdict.Head1, PR2: verdict.PR2, Head2: verdict.Head2, Reason: raw.GitError,
			Detail: "git merge-tree of the two heads exited 128: fatal: not a git repository"})...)
	}
	return written, failed
}

// gitLineBytes is one git line as the collector writes it.
func gitLineBytes(t *testing.T, line raw.GitLine) []byte {
	t.Helper()
	switch line.Kind {
	case raw.GitCommitLine:
		return jsonLine(t, raw.GitCommitFields{Kind: line.Kind, SHA: line.Commit.SHA, Paths: orEmpty(line.Commit.Paths)})
	case raw.GitPullLine:
		return jsonLine(t, raw.GitPullFields{Kind: line.Kind, PR: line.PR, Merge: line.Pull.Merge, Base: line.Pull.Base,
			BaseChanges: orEmpty(line.Pull.BaseChanges), Heads: line.Heads})
	case raw.GitHeadLine:
		return jsonLine(t, raw.GitHeadFields{Kind: line.Kind, PR: line.PR, SHA: line.Head.SHA, At: line.Head.At,
			From: line.Head.From})
	case raw.GitReadingLine:
		return jsonLine(t, raw.GitReadingFields{Kind: line.Kind, PR: line.PR, SHA: line.Head.SHA, Tip: line.Head.Tip,
			MergeBase: line.Head.MergeBase, Paths: orEmpty(line.Head.Paths), Verdicts: orEmpty(line.Head.Verdicts)})
	case raw.GitMissingLine:
		return jsonLine(t, raw.GitMissingFields{Kind: line.Kind, PR: line.Missing.PR, Head: line.Missing.Head,
			Base: line.Missing.Base, Reason: line.Missing.Reason, Detail: line.Missing.Detail})
	}
	return jsonLine(t, raw.GitDoneFields{Kind: line.Kind, PR: line.PR, Rule: line.Rule, Clone: line.Clone})
}

// jsonLine is one line of a file of the raw directory, as the collector writes it.
func jsonLine(t *testing.T, value any) []byte {
	t.Helper()
	line, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode a line: %v", err)
	}
	return append(line, '\n')
}

// readRaw is the bytes of one file of the raw directory.
func readRaw(t *testing.T, dir, name string) []byte {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return content
}

// writeRaw writes one file of the raw directory, as the collection before this one left it.
func writeRaw(t *testing.T, dir, name string, content []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(name)), content, 0o644); err != nil {
		t.Fatal(err)
	}
}

// writeRecord writes one of the collector's own records of a collection that did not finish.
func writeRecord(t *testing.T, dir, name string, content []byte) {
	t.Helper()
	file := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, content, 0o644); err != nil {
		t.Fatal(err)
	}
}

// removeRaw takes each file away, as the stop that ended a collection left it unwritten.
func removeRaw(t *testing.T, dir string, names ...string) {
	t.Helper()
	for _, name := range names {
		if err := os.Remove(filepath.Join(dir, filepath.FromSlash(name))); err != nil {
			t.Fatal(err)
		}
	}
}

// cloneOfBranches is a bare clone of the repository in from holding the branches named and the
// commits they reach, and no others: the clone an operator made before fetching the commits the
// tool names, each of which the collection records as an input the window lacks. The fetch it
// answers brings the commits of further branches in, as the operator's own fetch of a commit
// the tool names brings that commit in; the page fetches by sha, which GitHub serves and a
// repository of this machine's does not advertise.
func cloneOfBranches(t *testing.T, from string, branches ...string) (string, func(...string)) {
	t.Helper()
	run := fixturegit.Isolated(t, t.TempDir())
	dir := filepath.Join(t.TempDir(), "clone.git")
	run.Run("", fixturegit.InitBare(dir, "main")...)
	fetch := func(branches ...string) {
		t.Helper()
		argv := []string{"git", "-C", dir, "fetch", "--quiet", from}
		for _, branch := range branches {
			argv = append(argv, "+refs/heads/"+branch+":refs/sim-wants/"+branch)
		}
		run.Run("", argv...)
	}
	fetch(branches...)
	return dir, fetch
}

// headReading is git's reading of the head of the pull request as the git lines hold it, and
// whether they hold one at all.
func headReading(lines []raw.GitLine, pr int, sha string) (raw.GitHead, bool) {
	for _, line := range lines {
		if line.Kind == raw.GitReadingLine && line.PR == pr && line.Head.SHA == sha {
			return line.Head, true
		}
	}
	return raw.GitHead{}, false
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
