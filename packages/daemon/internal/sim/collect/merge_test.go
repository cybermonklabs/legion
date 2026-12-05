package collect

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// A collection merges the heads it reads with the base commits of their branch in batches, one
// `git merge-tree` reading as many merges from its standard input: a repository of many heads
// and many base commits is one process a merge otherwise, each holding the memory a merge takes.
// The verdict of each merge is the one a merge of its own gives, which this test reads from git
// itself.
func TestABatchOfMergesGivesTheVerdictsOneMergeAProcessGives(t *testing.T) {
	t.Parallel()
	dir, base1, base2, base3, head10, head20, _ := buildRepository(t)
	ran := &gitCommands{}
	clone := &gitClone{dir: dir, guard: &gitGuard{limit: DefaultMemoryCap}, onGit: ran.record}
	pairs := []commitPair{{one: base2, two: head10}, {one: base3, two: head10}, {one: base1, two: head20}}

	c := &collection{verdicts: map[commitPair]mergeVerdict{}}
	refused, err := c.mergePairs(context.Background(), clone, pairs, false)
	if err != nil {
		t.Fatalf("the merges: %v", err)
	}
	if len(refused) > 0 {
		t.Fatalf("git gave no verdict for %+v", refused)
	}
	if merges := ran.merges(); len(merges) != 1 || !slices.Contains(merges[0], "--stdin") {
		t.Errorf("the collection ran %d merge-tree commands for %d merges, want the one that reads them from its "+
			"standard input: %v", len(merges), len(pairs), merges)
	}
	for _, pair := range pairs {
		run := clone.merge(context.Background(), nil, "--write-tree", "--no-messages", "--name-only", "-z",
			pair.one, pair.two)
		alone, gave := gitVerdict(run, pair.one)
		if !gave {
			t.Fatalf("a merge of %s with %s of its own gave no verdict: %s", pair.one, pair.two, run.stderr)
		}
		batched, held := c.verdicts[pair]
		if !held {
			t.Errorf("the batch gave no verdict of %s with %s", pair.one, pair.two)
			continue
		}
		if batched.conflict != alone.Conflict || batched.paths != alone.PathCount {
			t.Errorf("the batch's verdict of %s with %s is a conflict %v in %d paths, and a merge of its own gives "+
				"a conflict %v in %d paths", pair.one, pair.two, batched.conflict, batched.paths, alone.Conflict,
				alone.PathCount)
		}
	}
}

// A batch git cuts short — a merge it cannot make ends the records it writes — leaves the merges
// after it unread, and each of them is merged by a command of its own: so a verdict a batch does
// not reach is still read, and the merge git refuses is named as the one a command of its own
// would name. A head's verdicts end at the first base git gives none for, and a pair of pull
// requests stands alone, so each of them reads the fallback its own way.
func TestABatchGitCutsShortIsMergedOneCommandEach(t *testing.T) {
	t.Parallel()
	dir, _, base2, base3, head10, _, _ := buildRepository(t)
	lacking := strings.Repeat("f", 40)
	pairs := []commitPair{{one: base2, two: head10}, {one: lacking, two: head10}, {one: base3, two: head10}}

	for _, row := range []struct {
		name  string
		ends  bool
		after bool
	}{
		{name: "a pair of pull requests, each standing alone", ends: false, after: true},
		{name: "a head's chain of base commits, which ends where git stops", ends: true, after: false},
	} {
		// The rows share one clone, and a merge removes the directory it writes its trees and
		// blobs into as it ends, so they run in turn, as a collection's merges do.
		t.Run(row.name, func(t *testing.T) {
			ran := &gitCommands{}
			clone := &gitClone{dir: dir, guard: &gitGuard{limit: DefaultMemoryCap}, onGit: ran.record}
			c := &collection{verdicts: map[commitPair]mergeVerdict{}}
			refused, err := c.mergePairs(context.Background(), clone, pairs, row.ends)
			if err != nil {
				t.Fatalf("the merges: %v", err)
			}
			if _, named := refused[pairs[1]]; !named {
				t.Errorf("git gave no verdict of the commit it does not hold, and the collection named %+v", refused)
			}
			if _, held := c.verdicts[pairs[0]]; !held {
				t.Error("the collection kept no verdict of the merge before the one git could not make")
			}
			if _, held := c.verdicts[pairs[2]]; held != row.after {
				t.Errorf("the collection holds a verdict of the merge after the one git could not make: %v, want %v",
					held, row.after)
			}
			merges := ran.merges()
			if len(merges) < 2 || !slices.Contains(merges[0], "--stdin") {
				t.Fatalf("the collection ran %v, want the batch first and then the merges of its own it fell back to",
					merges)
			}
			for _, merge := range merges[1:] {
				if slices.Contains(merge, "--stdin") {
					t.Errorf("the collection ran a second batch after the first was cut short: %v", merge)
				}
			}
		})
	}
}

// A pair of commits is merged once, however many readings ask for it: two pull requests whose
// stretches rest on one head meet the same base commits, and each merge holds the trees and
// blobs it writes until the command ends.
func TestAPairAskedTwiceIsMergedOnce(t *testing.T) {
	t.Parallel()
	dir, _, base2, _, head10, _, _ := buildRepository(t)
	ran := &gitCommands{}
	clone := &gitClone{dir: dir, guard: &gitGuard{limit: DefaultMemoryCap}, onGit: ran.record}
	pair := commitPair{one: base2, two: head10}

	c := &collection{verdicts: map[commitPair]mergeVerdict{}}
	if _, err := c.mergePairs(context.Background(), clone, []commitPair{pair, pair}, false); err != nil {
		t.Fatalf("the merges: %v", err)
	}
	if _, err := c.mergePairs(context.Background(), clone, []commitPair{pair}, false); err != nil {
		t.Fatalf("the merges again: %v", err)
	}
	if _, held := c.verdicts[pair]; !held {
		t.Fatal("the collection kept no verdict of the pair")
	}
	if merges := ran.merges(); len(merges) != 1 {
		t.Errorf("the collection ran %d merge-tree commands for the one pair it was asked for three times: %v",
			len(merges), merges)
	}
}

// The collections of several windows read one clone at a time, and each merge of each of them
// writes its merged trees and blobs into a directory of its own under one parent in that clone.
// A merge that ends removes its own directory and nothing else: the directory a merge of another
// collection is writing into stands, and that merge gives its verdict. The parent goes with the
// last merge of the clone, which leaves it as the collections found it.
func TestAMergeRemovesItsOwnObjectsAndNoOthers(t *testing.T) {
	t.Parallel()
	dir, base1, base2, _, head10, head20, _ := buildRepository(t)
	ctx := context.Background()
	clone := &gitClone{dir: dir, guard: &gitGuard{limit: DefaultMemoryCap}}
	if err := clone.where(ctx); err != nil {
		t.Fatalf("the clone's directories: %v", err)
	}
	parent := filepath.Join(clone.gitDir, gitMergeObjects)

	// The directory a merge of another collection of this clone is writing its objects into.
	beside := filepath.Join(parent, "beside")
	if err := os.MkdirAll(beside, 0o755); err != nil {
		t.Fatal(err)
	}
	objects := filepath.Join(beside, "pack")
	if err := os.WriteFile(objects, []byte("the objects of the merge beside this one"), 0o644); err != nil {
		t.Fatal(err)
	}

	run := clone.merge(ctx, nil, "--write-tree", "--no-messages", "--name-only", "-z", base2, head10)
	if _, gave := gitVerdict(run, base2); !gave {
		t.Fatalf("the merge of %s with %s exited %d and gave no verdict: %s", base2, head10, run.code, run.stderr)
	}
	if _, err := os.Stat(objects); err != nil {
		t.Fatalf("the merge removed the objects of the merge beside it: %v", err)
	}

	// That other merge gives its verdict with its objects where it left them: a second clone of
	// the same directory, as the collection beside this one reads it.
	other := &gitClone{dir: dir, guard: &gitGuard{limit: DefaultMemoryCap}}
	run = other.merge(ctx, nil, "--write-tree", "--no-messages", "--name-only", "-z", base1, head20)
	if _, gave := gitVerdict(run, base1); !gave {
		t.Fatalf("the merge of the collection beside this one exited %d and gave no verdict: %s", run.code, run.stderr)
	}
	if _, err := os.Stat(objects); err != nil {
		t.Fatalf("the merge of the collection beside this one removed the objects standing under %s: %v", parent, err)
	}

	// Once that merge has ended and its own directory has gone with it, the merge that follows
	// is the last of the clone, and the parent goes with it.
	if err := os.RemoveAll(beside); err != nil {
		t.Fatal(err)
	}
	run = clone.merge(ctx, nil, "--write-tree", "--no-messages", "--name-only", "-z", base2, head20)
	if _, gave := gitVerdict(run, base2); !gave {
		t.Fatalf("the last merge exited %d and gave no verdict: %s", run.code, run.stderr)
	}
	if _, err := os.Stat(parent); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the clone holds %s after its last merge (%v), and the collection leaves the clone as it found it",
			parent, err)
	}
}

// gitCommands is every git command line a clone ran, which its seam records.
type gitCommands struct {
	mu   sync.Mutex
	argv [][]string
}

// record keeps one command line (gitClone.onGit).
func (g *gitCommands) record(argv []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.argv = append(g.argv, slices.Clone(argv))
}

// merges is every merge-tree command line it ran, in order.
func (g *gitCommands) merges() [][]string {
	g.mu.Lock()
	defer g.mu.Unlock()
	var merges [][]string
	for _, argv := range g.argv {
		if gitSubcommand(argv) == "merge-tree" {
			merges = append(merges, argv)
		}
	}
	return merges
}
