package collect

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Collections of windows that overlap share pull requests, and git's verdict of a pair of commits
// rests on those two commits alone: the verdict one collection merged is the one another would
// merge, and a merge is the long part of a collection of a busy repository. A collection given the
// raw directory of a collection that finished takes every verdict it holds, makes none of those
// merges again, and writes the files a collection given no directory writes, byte for byte.
func TestACollectionMergesNoPairAnotherCollectionsDirectoryHolds(t *testing.T) {
	t.Parallel()
	dirs := t.TempDir()
	other, alone, taking := filepath.Join(dirs, "other"), filepath.Join(dirs, "alone"), filepath.Join(dirs, "taking")
	fixture := newFixture(t, other)
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatalf("the collection of the overlapping window: %v", err)
	}

	cfg := fixture.cfg
	cfg.Out = alone
	mark := len(fixture.gitCommands())
	merging, err := Collect(context.Background(), cfg)
	if err != nil {
		t.Fatalf("the collection given no directory: %v", err)
	}
	merged := mergedPairs(t, fixture.gitCommands()[mark:])
	if len(merged) == 0 {
		t.Fatal("the collection given no directory made no merge at all, so this test proves nothing of the merges a " +
			"collection given one leaves out")
	}

	cfg.Out = taking
	cfg.VerdictsFrom = []string{other}
	mark = len(fixture.gitCommands())
	took, err := Collect(context.Background(), cfg)
	if err != nil {
		t.Fatalf("the collection given the other directory: %v", err)
	}
	if again := mergedPairs(t, fixture.gitCommands()[mark:]); len(again) > 0 {
		t.Errorf("the collection given %s merged %v, and that directory holds git's verdict of every merge it was "+
			"asked for", other, again)
	}
	if took.Verdicts != merging.Verdicts || took.Conflicts != merging.Conflicts ||
		took.Pairs != merging.Pairs || took.PairConflicts != merging.PairConflicts {
		t.Errorf("the collection that took the verdicts counted %d verdicts (%d conflicts) and %d pairs (%d conflicts), "+
			"and the one that merged them all counted %d (%d) and %d (%d)",
			took.Verdicts, took.Conflicts, took.Pairs, took.PairConflicts,
			merging.Verdicts, merging.Conflicts, merging.Pairs, merging.PairConflicts)
	}
	sameRawDirectories(t, alone, taking)
}

// A collection appends every verdict it merges to a record of its own as it merges it, so a
// collection that runs beside it takes those verdicts hours before it finishes and writes its git
// file.
func TestACollectionTakesTheVerdictsARunningCollectionRecords(t *testing.T) {
	t.Parallel()
	dirs := t.TempDir()
	running, alone, taking := filepath.Join(dirs, "running"), filepath.Join(dirs, "alone"), filepath.Join(dirs, "taking")
	fixture := newFixture(t, running)

	// A collection of an overlapping window as it stands in the middle of its git phase: a stop
	// where it begins the second pull request ends it with the merges of the first made and
	// recorded, and with no file of its own written.
	ctx, stop := context.WithCancel(context.Background())
	cfg := fixture.cfg
	cfg.OnGit = func(argv []string) {
		fixture.recordGit(argv)
		if gitSubcommand(argv) == "merge-base" && slices.Contains(argv, fixture.head20) {
			stop()
		}
	}
	if _, err := Collect(ctx, cfg); err == nil {
		t.Fatal("the collection the stop ended returned no error")
	}
	// The blocks of its git file carry those verdicts too; this test leaves its record of
	// verdicts alone, which is what a collection beside it reads while it runs.
	if err := os.RemoveAll(filepath.Join(running, collectGitDir)); err != nil {
		t.Fatal(err)
	}
	recorded := recordedVerdicts(t, filepath.Join(running, collectVerdictsDir, "acme__repo-1.jsonl"))
	first := commitPair{one: fixture.base2, two: fixture.head10}
	if !slices.Contains(recorded, first) {
		t.Fatalf("the collection the stop ended recorded the verdicts %+v and not the merge of %s with %s it had made, "+
			"so this test proves nothing", recorded, first.one, first.two)
	}

	cfg.OnGit = fixture.recordGit
	cfg.Out = alone
	mark := len(fixture.gitCommands())
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatalf("the collection given no directory: %v", err)
	}
	if merged := mergedPairs(t, fixture.gitCommands()[mark:]); !slices.Contains(merged, [2]string{first.one, first.two}) {
		t.Fatalf("the collection given no directory merged %v and not %s with %s, so this test proves nothing of the "+
			"merge a recorded verdict leaves out", merged, first.one, first.two)
	}

	cfg.Out = taking
	cfg.VerdictsFrom = []string{running}
	mark = len(fixture.gitCommands())
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatalf("the collection given the record of the collection beside it: %v", err)
	}
	again := mergedPairs(t, fixture.gitCommands()[mark:])
	if slices.Contains(again, [2]string{first.one, first.two}) {
		t.Errorf("the collection merged %s with %s, which the record of the collection beside it holds git's verdict of",
			first.one, first.two)
	}
	if len(again) == 0 {
		t.Error("the collection made no merge at all, and the record holds the verdict of one of the three merges it " +
			"was asked for")
	}
	sameRawDirectories(t, alone, taking)
}

// A collection that stopped recorded every verdict it had merged, and a resume of its directory
// carries that record on: the merges it holds are made no more, however far the blocks of the
// git file reached. The batches a stop cuts off from the block they belong to are the ones that
// record alone holds.
func TestAResumeTakesTheVerdictsItsOwnRecordHolds(t *testing.T) {
	t.Parallel()
	dirs := t.TempDir()
	whole, stopped := filepath.Join(dirs, "whole"), filepath.Join(dirs, "stopped")
	fixture := newFixture(t, whole)
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatalf("the uninterrupted collection: %v", err)
	}

	// The same window into another directory, stopped where the git phase begins the second pull
	// request: the merges of the first are made, and its record of verdicts holds them.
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
	// The blocks of its git file carry those verdicts as well, and a resume writes them into the
	// file before it carries on; this test is of the record, which holds them whether or not the
	// block they belong to was finished.
	if err := os.RemoveAll(filepath.Join(stopped, collectGitDir)); err != nil {
		t.Fatal(err)
	}
	recorded := recordedVerdicts(t, filepath.Join(stopped, collectVerdictsDir, "acme__repo-1.jsonl"))
	first := commitPair{one: fixture.base2, two: fixture.head10}
	if !slices.Contains(recorded, first) {
		t.Fatalf("the collection the stop ended recorded the verdicts %+v and not the merge of %s with %s it had made, "+
			"so this test proves nothing", recorded, first.one, first.two)
	}

	cfg.OnGit = fixture.recordGit
	cfg.Resume = true
	mark := len(fixture.gitCommands())
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatalf("the resumed collection: %v", err)
	}
	again := mergedPairs(t, fixture.gitCommands()[mark:])
	if slices.Contains(again, [2]string{first.one, first.two}) {
		t.Errorf("the resumed collection merged %s with %s, which its own record of verdicts holds git's verdict of",
			first.one, first.two)
	}
	if len(again) == 0 {
		t.Error("the resumed collection made no merge at all, and its record holds the verdict of one of the three " +
			"merges it was asked for")
	}
	sameRawDirectories(t, whole, stopped)
}

// The record a collection beside this one writes grows as that collection merges, so this one
// reads the bytes it has not read yet before each batch of merges it makes: a verdict appended
// before a batch is taken by that batch. The last line of such a file is as often as not one its
// writer has not finished, which this collection leaves for the read that follows and merges the
// pair itself.
func TestAVerdictAppendedWhileACollectionRunsIsTakenAtItsNextBatch(t *testing.T) {
	t.Parallel()
	dirs := t.TempDir()
	beside, alone, taking := filepath.Join(dirs, "beside"), filepath.Join(dirs, "alone"), filepath.Join(dirs, "taking")
	fixture := newFixture(t, alone)
	mark := len(fixture.gitCommands())
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatalf("the collection given no directory: %v", err)
	}
	merged := mergedPairs(t, fixture.gitCommands()[mark:])
	for _, pair := range [][2]string{{fixture.base2, fixture.head20}, {fixture.head10, fixture.head20}} {
		if !slices.Contains(merged, pair) {
			t.Fatalf("the collection given no directory merged %v and not %s with %s, so this test proves nothing of "+
				"the verdicts a collection takes", merged, pair[0], pair[1])
		}
	}

	// The two heads each change the one file, so git's merge of them conflicts in that path: the
	// verdict of the collection beside this one is the verdict git gives here. Its record ends in
	// the line it is writing now, the verdict of the second head with the base commit, which this
	// collection merges itself.
	record := filepath.Join(beside, collectVerdictsDir, "acme__repo-1.jsonl")
	if err := os.MkdirAll(filepath.Dir(record), 0o755); err != nil {
		t.Fatal(err)
	}
	appended := fmt.Sprintf(`{"one":%q,"two":%q,"conflict":true,"pathCount":1}`+"\n", fixture.head10, fixture.head20) +
		fmt.Sprintf(`{"one":%q,"two":%q,"conflict":true,"path`, fixture.base2, fixture.head20)

	cfg := fixture.cfg
	cfg.Out = taking
	cfg.VerdictsFrom = []string{beside}
	wrote := false
	cfg.OnGit = func(argv []string) {
		fixture.recordGit(argv)
		if gitSubcommand(argv) != "merge-tree" || wrote {
			return
		}
		wrote = true
		appendTo(t, record, appended)
	}
	mark = len(fixture.gitCommands())
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatalf("the collection given the record of the collection beside it: %v", err)
	}
	if !wrote {
		t.Fatal("the collection made no merge at all, so nothing was appended to the record while it ran")
	}
	again := mergedPairs(t, fixture.gitCommands()[mark:])
	if slices.Contains(again, [2]string{fixture.head10, fixture.head20}) {
		t.Errorf("the collection merged %s with %s, whose verdict was appended to the record before the batch that "+
			"merged them", fixture.head10, fixture.head20)
	}
	if !slices.Contains(again, [2]string{fixture.base2, fixture.head20}) {
		t.Errorf("the collection merged %v and not %s with %s, whose line the record holds cut in the middle",
			again, fixture.base2, fixture.head20)
	}
	sameRawDirectories(t, alone, taking)
}

// A file a collection beside this one writes does not only grow: that collection cuts its record
// back to the lines it keeps as it resumes, and writes a file of its raw directory anew under its
// own name. A collection reading such a file reads it from its start again once it is shorter
// than what was read of it, or is another file, and takes the verdicts it holds then.
func TestAVerdictFileWrittenAgainIsReadFromItsStart(t *testing.T) {
	t.Parallel()
	// A verdict of two commits no merge of this window names, which the record holds first.
	other := fmt.Sprintf(`{"one":%q,"two":%q,"conflict":false,"pathCount":0}`+"\n",
		strings.Repeat("1", 40), strings.Repeat("2", 40))
	for _, row := range []struct {
		name string
		// held is what the record holds as the collection starts.
		held func() string
		// again leaves the record holding text in its place as the collection makes its first
		// merge.
		again func(t *testing.T, record, text string)
		// holds is what it holds then, given the verdict this collection takes.
		holds func(taken string) string
	}{
		{
			name: "cut back to fewer bytes than were read of it",
			held: func() string { return other + other },
			again: func(t *testing.T, record, text string) {
				t.Helper()
				if err := os.WriteFile(record, []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
			},
			holds: func(taken string) string { return taken },
		},
		{
			name: "written anew under its own name, longer than what was read of it",
			held: func() string { return other },
			again: func(t *testing.T, record, text string) {
				t.Helper()
				anew := record + ".anew"
				if err := os.WriteFile(anew, []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(anew, record); err != nil {
					t.Fatal(err)
				}
			},
			holds: func(taken string) string { return taken + other },
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			dirs := t.TempDir()
			beside, alone, taking := filepath.Join(dirs, "beside"), filepath.Join(dirs, "alone"), filepath.Join(dirs, "taking")
			fixture := newFixture(t, alone)
			if _, err := Collect(context.Background(), fixture.cfg); err != nil {
				t.Fatalf("the collection given no directory: %v", err)
			}
			// The two heads each change the one file, so git's merge of them conflicts in that
			// path: the verdict of the collection beside this one is the verdict git gives here.
			taken := fmt.Sprintf(`{"one":%q,"two":%q,"conflict":true,"pathCount":1}`+"\n", fixture.head10, fixture.head20)
			record := filepath.Join(beside, collectVerdictsDir, "acme__repo-1.jsonl")
			if err := os.MkdirAll(filepath.Dir(record), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(record, []byte(row.held()), 0o644); err != nil {
				t.Fatal(err)
			}

			cfg := fixture.cfg
			cfg.Out = taking
			cfg.VerdictsFrom = []string{beside}
			wrote := false
			cfg.OnGit = func(argv []string) {
				fixture.recordGit(argv)
				if gitSubcommand(argv) != "merge-tree" || wrote {
					return
				}
				wrote = true
				row.again(t, record, row.holds(taken))
			}
			mark := len(fixture.gitCommands())
			if _, err := Collect(context.Background(), cfg); err != nil {
				t.Fatalf("the collection given the record of the collection beside it: %v", err)
			}
			if !wrote {
				t.Fatal("the collection made no merge at all, so the record was not written again while it ran")
			}
			if again := mergedPairs(t, fixture.gitCommands()[mark:]); slices.Contains(again, [2]string{fixture.head10, fixture.head20}) {
				t.Errorf("the collection merged %s with %s, whose verdict the record held from its start once it was "+
					"written again", fixture.head10, fixture.head20)
			}
			sameRawDirectories(t, alone, taking)
		})
	}
}

// A collection takes the verdicts git gave another collection and nothing else: a merge git
// refused one of them, which its files name as an input that collection could not read, is one
// this collection makes itself, since the refusal is that run's and no reading of the two commits.
func TestARefusalInAnotherCollectionsFilesIsNoVerdictToTake(t *testing.T) {
	t.Parallel()
	dirs := t.TempDir()
	refused, alone, taking := filepath.Join(dirs, "refused"), filepath.Join(dirs, "alone"), filepath.Join(dirs, "taking")
	fixture := newFixture(t, alone)
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatalf("the collection given no directory: %v", err)
	}

	// The directory of a collection git refused both merges in: its git file names the base
	// commit of the first head as an input it could not read, and its pair verdicts the two heads.
	writeLines(t, filepath.Join(refused, "git", "acme__repo-1.jsonl"),
		fmt.Sprintf(`{"kind":"missing","pr":10,"head":%q,"base":%q,"reason":"git-error",`+
			`"detail":"git merge-tree of the head with the base commit exited 128"}`, fixture.head10, fixture.base2))
	writeLines(t, filepath.Join(refused, "git-pairs", "acme__repo-1.jsonl"),
		fmt.Sprintf(`{"kind":"missing","pr1":10,"head1":%q,"pr2":20,"head2":%q,"reason":"memory-cap",`+
			`"detail":"git merge-tree of the two heads was killed past the guard's memory cap"}`,
			fixture.head10, fixture.head20))

	cfg := fixture.cfg
	cfg.Out = taking
	cfg.VerdictsFrom = []string{refused}
	mark := len(fixture.gitCommands())
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatalf("the collection given the directory of the collection git refused: %v", err)
	}
	again := mergedPairs(t, fixture.gitCommands()[mark:])
	for _, pair := range [][2]string{{fixture.base2, fixture.head10}, {fixture.head10, fixture.head20}} {
		if !slices.Contains(again, pair) {
			t.Errorf("the collection merged %v and not %s with %s, which the other directory gives no verdict of but "+
				"a refusal", again, pair[0], pair[1])
		}
	}
	sameRawDirectories(t, alone, taking)
}

// recordedVerdicts is each pair of commits the record of merged verdicts holds, in its order.
func recordedVerdicts(t *testing.T, path string) []commitPair {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var pairs []commitPair
	for _, line := range bytes.Split(bytes.TrimSuffix(content, []byte("\n")), []byte("\n")) {
		var held verdictLine
		if err := json.Unmarshal(line, &held); err != nil {
			t.Fatalf("the verdict %s of %s: %v", line, path, err)
		}
		pairs = append(pairs, commitPair{one: held.One, two: held.Two})
	}
	return pairs
}

// appendTo appends the text to the file, as a collection appends a batch of verdicts to its
// record while another reads it.
func appendTo(t *testing.T, path, text string) {
	t.Helper()
	handle, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := handle.WriteString(text); err != nil {
		t.Fatal(err)
	}
	if err := handle.Close(); err != nil {
		t.Fatal(err)
	}
}

// writeLines writes the lines as a file of one JSON value a line, making the directories above it.
func writeLines(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	var content []byte
	for _, line := range lines {
		content = append(append(content, line...), '\n')
	}
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}
}
