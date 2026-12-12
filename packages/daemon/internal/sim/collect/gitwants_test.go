package collect

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// The clones a collection reads are gathered by hand, and a list of them made by hand does not
// match the window: a repository whose pull requests the window names and that no clone holds
// has every head and base commit of it as an input the window lacks, and the model decides each
// read git could have answered. So git-wants names each such repository, which is the list an
// operator clones from. A repository a clone holds is no line of it, and neither is one the
// collection reads nothing of.
func TestGitWantsNamesEachRepositoryNoCloneHolds(t *testing.T) {
	t.Parallel()
	fixture := newFixtureOf(t, "", "other/repo-2")
	fixture.cfg.GitHubTokens = map[string]string{"acme": fixture.tokens["acme"], "other": fixture.tokens["other"]}
	wanted, err := GitWants(context.Background(), fixture.cfg)
	if err != nil {
		t.Fatalf("GitWants: %v", err)
	}
	if want := (Want{Repo: "other/repo-2"}); !slices.Contains(wanted, want) {
		t.Errorf("git-wants named %+v; want the repository other/repo-2, which no clone holds, among them", wanted)
	}
	if slices.Contains(wanted, Want{Repo: "acme/repo-1"}) {
		t.Error("git-wants named acme/repo-1 as a repository no clone holds, and it was given that clone")
	}

	fixture.cfg.SkipRepositories = []string{"other/repo-2"}
	skipped, err := GitWants(context.Background(), fixture.cfg)
	if err != nil {
		t.Fatalf("GitWants of the window with other/repo-2 skipped: %v", err)
	}
	if slices.ContainsFunc(skipped, func(w Want) bool { return w.Repo == "other/repo-2" }) {
		t.Errorf("git-wants named %+v, and the collection reads nothing of other/repo-2", skipped)
	}
}

// The tip a pull request's heads are read against is the first parent of the commit GitHub
// records it merged as, where the window's merges name no commit of its base branch: a branch
// GitHub no longer holds, whose walk it answered nothing of, leaves the collection that commit
// alone to read the tip from (readTip). A clone made of the pull requests' heads holds no such
// commit, and every head of that pull request is an input the window lacks until an operator
// fetches it. So git-wants names it with the pull request it is of, the fetch by sha the page
// gives brings it in, and the resume after that fetch reads those heads against the tip.
func TestGitWantsNamesTheCommitAPullRequestsTipIsReadFrom(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "raw")
	fixture := newFixtureOnADeletedBase(t, out)
	clone, fetch := cloneOfBranches(t, fixture.clone, "main", "head-10", "head-20")
	cfg := fixture.cfg
	cfg.GitDirs = map[string]string{"acme/repo-1": clone}
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatalf("the collection whose clone lacks that commit: %v", err)
	}
	gitFile := rawPath(raw.RawGitDir, "acme__repo-1.jsonl")
	if !slices.ContainsFunc(gitLines(t, filepath.Join(out, gitFile)), func(line raw.GitLine) bool {
		return line.Kind == raw.GitMissingLine && line.Missing.PR == 20 && line.Missing.Head == fixture.head20 &&
			line.Missing.Reason == raw.GitBaseUnreachable
	}) {
		t.Fatalf("the collection read the head of #20 against a tip, so this test proves nothing of the commit "+
			"that tip is read from:\n%s", readRaw(t, out, gitFile))
	}

	wanted, err := GitWants(context.Background(), cfg)
	if err != nil {
		t.Fatalf("GitWants: %v", err)
	}
	if want := (Want{Repo: "acme/repo-1", SHA: fixture.merge20, PR: 20}); !slices.Contains(wanted, want) {
		t.Errorf("git-wants named %+v; want the commit %s of #20 among them, whose first parent is the tip its "+
			"head is read against", wanted, fixture.merge20)
	}

	// The operator's fetch of that commit by its sha, and the resume that reads the head again.
	fetch("merge-20")
	cfg.Resume = true
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatalf("the resume whose clone holds that commit: %v", err)
	}
	read, held := headReading(gitLines(t, filepath.Join(out, gitFile)), 20, fixture.head20)
	switch {
	case !held:
		t.Errorf("the resume wrote no reading of the head of #20, whose tip the clone now holds:\n%s",
			readRaw(t, out, gitFile))
	case read.Tip != fixture.base2:
		t.Errorf("the resume read the head of #20 against the tip %q, want %s, the first parent of the commit "+
			"GitHub records it merged as", read.Tip, fixture.base2)
	case len(read.Verdicts) == 0:
		t.Errorf("the reading of the head of #20 holds no verdict: %+v; want git's verdict at each base commit "+
			"of its chain up to the tip", read)
	}
}

// A clone made without file contents holds every commit and tree of the refs it fetched and no
// blob, and the collector fetches nothing, so each merge whose two sides touch one file is a
// git error until the blobs that merge reads are fetched. git-wants names each merge the
// collection's git phase will make in such a clone — the merges of writeGit and readPairs
// themselves, which it runs with no merge made — so that the fetch covers all of them and no
// more. Which merges those are rests on the window's own reading of the work the record holds,
// so it refuses such a clone with no raw directory to read that from rather than naming none.
func TestGitWantsNamesEveryMergeAPartialCloneNeeds(t *testing.T) {
	t.Parallel()
	ready := newPartialClone(t)
	named := mergeWants(ready.wanted)
	made := slices.SortedFunc(maps.Keys(merged(t, ready.whole)), comparePair)
	if !slices.Equal(named, made) {
		t.Errorf("git-wants named the merges\n%v\nand the collection in the clone whole made\n%v", named, made)
	}
	if merges := ready.ran.merges(); len(merges) > 0 {
		t.Errorf("git-wants ran %d merges of its own: %v", len(merges), merges)
	}

	noRaw := ready.wants
	noRaw.Raw = ""
	switch _, err := GitWants(context.Background(), noRaw); {
	case err == nil:
		t.Error("git-wants named what the clone without file contents needs with no raw directory to read the window's own reading of the work from")
	case !strings.Contains(err.Error(), "--raw"):
		t.Errorf("git-wants refused the clone without file contents with %q; want a refusal naming --raw", err)
	}
}

// git marks a clone made without file contents by the promisor key of the remote it fetches from,
// a boolean, which git reads as true where it says true, yes or on in any case, a number other
// than 0, or nothing at all, and as false where it says false, no, off or 0, or is empty.
// git-wants reads the key as git does: a clone so marked is one without file contents, whose
// merges it does not name with no raw directory to read them from, and any other is a clone that
// holds its file contents, which needs the blobs of no merge fetched.
func TestGitWantsReadsThePromisorKeyAsGitReadsABoolean(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// line is the promisor key of the clone's remote as its configuration holds it.
		line    string
		partial bool
	}{
		{name: "yes", line: "promisor = yes", partial: true},
		{name: "on in capitals", line: "promisor = ON", partial: true},
		{name: "a number other than 0", line: "promisor = 1", partial: true},
		{name: "the key with no value", line: "promisor", partial: true},
		{name: "no", line: "promisor = no"},
		{name: "0", line: "promisor = 0"},
		{name: "an empty value", line: "promisor ="},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fixture := newFixture(t, "")
			appendTo(t, filepath.Join(fixture.clone, ".git", "config"), "[remote \"origin\"]\n\t"+row.line+"\n")
			_, err := GitWants(context.Background(), fixture.cfg)
			switch {
			case row.partial && (err == nil || !strings.Contains(err.Error(), "holds no file contents")):
				t.Errorf("git-wants of the clone whose remote says %q gave %v; want it taken for a clone without file "+
					"contents, whose merges it does not name with no raw directory to read them from", row.line, err)
			case !row.partial && err != nil:
				t.Errorf("git-wants of the clone whose remote says %q: %v; want it taken for a clone that holds its "+
					"file contents", row.line, err)
			}
		})
	}
}

// The fetch the simulator's page gives — git's merge of the two commits of each line git-wants
// names, with git's fetch on demand allowed — brings into the clone every blob those merges
// read and nothing else. The collection that follows reaches no remote and gives the verdicts
// it gives in the clone whole; before that fetch, each of those merges is a git error naming
// the object git could not read, which the window counts as an input it lacks.
//
// So a window is collected in two passes: the first writes the raw directory and fails those
// merges, git-wants reads that directory and names each of them, and a resume after the fetch
// reads every one of them again.
func TestTheFetchOfTheMergesGivesThePartialCloneTheVerdictsOfAWholeOne(t *testing.T) {
	t.Parallel()
	ready := newPartialClone(t)
	partial := filepath.Join(t.TempDir(), "partial")
	copyRawDir(t, ready.base, partial)
	cfg := ready.fixture.cfg
	cfg.Out, cfg.Resume = partial, true
	cfg.GitDirs = map[string]string{"acme/repo-1": ready.clone}
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatalf("the collection in the clone without file contents: %v", err)
	}
	refused := failedMerges(t, partial)
	if len(refused) == 0 {
		t.Fatal("every merge in the clone without file contents gave a verdict, so this test proves nothing of the fetch")
	}
	for _, detail := range refused {
		if !strings.Contains(detail, "promisor remote") {
			t.Errorf("a merge in the clone without file contents failed with %q; want it to name the object git could "+
				"not read", detail)
		}
	}
	// Read again, now of the directory that collection wrote: the merges it names are the ones
	// git failed to make, and no others, since the verdicts that directory holds stand.
	again := ready.wants
	again.Raw = partial
	wanted, err := GitWants(context.Background(), again)
	if err != nil {
		t.Fatalf("GitWants of the raw directory of the collection in the clone without file contents: %v", err)
	}
	if named, failed := mergeWants(wanted), slices.SortedFunc(maps.Keys(refused), comparePair); !slices.Equal(named, failed) {
		t.Errorf("git-wants named the merges\n%v\nand the collection in the clone without file contents failed\n%v",
			named, failed)
	}

	fetchMergeBlobs(t, ready.clone, ready.wanted)
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatalf("the collection after the fetch: %v", err)
	}
	if left := failedMerges(t, partial); len(left) > 0 {
		t.Errorf("the collection after the fetch failed %d merges: %v", len(left), left)
	}
	want, got := merged(t, ready.whole), merged(t, partial)
	for pair, verdict := range want {
		switch held, there := got[pair]; {
		case !there:
			t.Errorf("the collection in the clone fetched for holds no verdict of %s with %s, and the clone whole "+
				"gives %s", pair[0], pair[1], verdict)
		case held != verdict:
			t.Errorf("the verdict of %s with %s is %s in the clone fetched for and %s in the clone whole",
				pair[0], pair[1], held, verdict)
		}
	}
	for pair := range got {
		if _, there := want[pair]; !there {
			t.Errorf("the collection in the clone fetched for merged %s with %s, which the clone whole does not",
				pair[0], pair[1])
		}
	}
}

// The git phase of a busy repository is the long part of a collection, and a collection stopped
// in the middle of one leaves an operator asking how much of that work is left. --merges-left
// names every merge the git phase of the raw directory still has to make, in every clone given,
// one holding its file contents and one made without them alike: the merges of writeGit and of
// readPairs, run with none made, leaving out every merge whose verdict the directory's records
// hold.
// So what it names is what a resume of that directory merges, and no more, and its summary on
// standard error counts those merges by repository, the merges of a head with the base commits
// of its chain apart from those of a pair of heads.
func TestGitWantsNamesTheMergesTheGitPhaseHasLeft(t *testing.T) {
	t.Parallel()
	stopped := filepath.Join(t.TempDir(), "stopped")
	fixture := newFixture(t, stopped)

	// The collection stopped where the git phase begins the second pull request of the
	// repository: the first one's block is finished, and the record holds it with the merges
	// it records.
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
	took := mergesOf(gitLines(t, filepath.Join(stopped, collectGitDir, "acme__repo-1.jsonl")))
	if len(took) == 0 {
		t.Fatal("the blocks the record holds record no merge, so this test proves nothing of the merges left out")
	}

	var said bytes.Buffer
	wants := fixture.cfg
	wants.Out, wants.Raw, wants.MergesLeft, wants.Stderr = "", stopped, true, &said
	mark := len(fixture.gitCommands())
	wanted, err := GitWants(context.Background(), wants)
	if err != nil {
		t.Fatalf("GitWants --merges-left of the raw directory of the collection the stop ended: %v", err)
	}
	left := mergeWants(wanted)
	if merges := mergeCommands(fixture.gitCommands()[mark:]); len(merges) > 0 {
		t.Errorf("git-wants ran %d merges of its own: %v", len(merges), merges)
	}

	// The resume of that very directory: every merge it makes is one git-wants named, and it
	// makes every one of them.
	cfg.OnGit, cfg.Resume = fixture.recordGit, true
	mark = len(fixture.gitCommands())
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatalf("the resumed collection: %v", err)
	}
	made := mergedPairs(t, fixture.gitCommands()[mark:])
	slices.SortFunc(made, comparePair)
	if !slices.Equal(left, made) {
		t.Errorf("git-wants named the merges left\n%v\nand the resume made\n%v", left, made)
	}
	for _, pair := range left {
		if slices.Contains(took, pair) {
			t.Errorf("git-wants named the merge of %s with %s, whose verdict the records of the directory hold",
				pair[0], pair[1])
		}
	}

	// The summary counts the merges of the pairs of heads apart from those of a head with the
	// base commits of its chain, which the resume wrote into the two files.
	pairs := map[[2]string]bool{}
	for _, line := range pairVerdicts(t, stopped) {
		if line.Kind == raw.GitPairKind {
			pairs[[2]string{line.Head1, line.Head2}] = true
		}
	}
	ofPairs := 0
	for _, pair := range left {
		if pairs[pair] {
			ofPairs++
		}
	}
	if ofPairs == 0 || ofPairs == len(left) {
		t.Fatalf("%d of the %d merges left are of a pair of heads, so the summary's counts prove nothing apart",
			ofPairs, len(left))
	}
	summary := fmt.Sprintf("collect: acme/repo-1: %d merges left of its git phase: %d of a head with a base commit "+
		"of its chain, %d of a pair of heads\n", len(left), len(left)-ofPairs, ofPairs)
	if !strings.Contains(said.String(), summary) {
		t.Errorf("git-wants said\n%s\nwant %q among it", said.String(), summary)
	}

	// The same count of the directory that resume finished: its git phase has nothing left to
	// make, and a resume of it merges nothing.
	said.Reset()
	done, err := GitWants(context.Background(), wants)
	if err != nil {
		t.Fatalf("GitWants --merges-left of the raw directory the resume finished: %v", err)
	}
	if merges := mergeWants(done); len(merges) > 0 {
		t.Errorf("git-wants named %v of the directory whose git phase the resume finished", merges)
	}
	none := "collect: acme/repo-1: 0 merges left of its git phase: 0 of a head with a base commit of its chain, " +
		"0 of a pair of heads\n"
	if !strings.Contains(said.String(), none) {
		t.Errorf("git-wants said\n%s\nwant %q among it", said.String(), none)
	}
}

// git-wants reads the raw directory it is given and writes nothing: not into that directory,
// and not into the directory it is run in. A resume cuts the record of a git phase a stop cut
// back to the blocks it keeps, cuts the walk's file back to its whole answers and removes each
// file a stop left part written, which are writes of a collection that writes a raw directory and
// of no other: a collection of another window may be writing that very directory, and git-wants
// reads it while it runs. It reads the same record all the same, so that a merge the record holds
// is no merge it names.
func TestGitWantsWritesNothingOfItsOwn(t *testing.T) {
	// A record is written under a path of its own under the output directory, so a command
	// with no output directory that wrote one would write it in the directory it runs in.
	// This test gives it one of its own and holds it empty, and runs alone for that reason.
	here := t.TempDir()
	t.Chdir(here)
	ready := newPartialClone(t)
	// The record of a git phase that stopped in the raw directory git-wants reads: the git
	// file of the collection with no clone, whose every block a collection given a clone now
	// reads again.
	record := filepath.Join(ready.base, collectGitDir, "acme__repo-1.jsonl")
	if err := os.MkdirAll(filepath.Dir(record), 0o755); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(filepath.Join(ready.base, raw.RawGitDir, "acme__repo-1.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(record, content, 0o644); err != nil {
		t.Fatal(err)
	}
	// The file a collection writing that directory beside this command holds open, which it
	// renames once it is whole.
	part := filepath.Join(ready.base, raw.RawGitDir, "acme__repo-2.jsonl.4242"+partSuffix)
	if err := os.WriteFile(part, content, 0o644); err != nil {
		t.Fatal(err)
	}
	// The walk's file of a collection writing that directory, whose last answer it is writing now.
	walk := filepath.Join(ready.base, collectWalkFile)
	walked := []byte(`{"repo":"acme/repo-9","pull":9}` + "\n" + `{"repo":"acme/repo-9","pu`)
	if err := os.WriteFile(walk, walked, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := GitWants(context.Background(), ready.wants); err != nil {
		t.Fatalf("GitWants of the raw directory with the record of a git phase that stopped: %v", err)
	}
	if _, err := os.Stat(part); err != nil {
		t.Errorf("git-wants left no %s of the collection writing the directory beside it: %v", part, err)
	}
	left, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(left, content) {
		t.Errorf("git-wants left %d bytes of the record it read, of %d", len(left), len(content))
	}
	if kept, err := os.ReadFile(walk); err != nil || !bytes.Equal(kept, walked) {
		t.Errorf("git-wants left the walk's file holding %q (%v); want the %q it read", kept, err, walked)
	}
	entries, err := os.ReadDir(here)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) > 0 {
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		t.Errorf("git-wants wrote %v in the directory it ran in", names)
	}
}

// Reusing log.jsonl and the carried files does not waive validation of daemon
// sources. GitWants must still reject missing sources and manifest digest mismatches.
func TestGitWantsRefusesADaemonSourceThatIsMissingOrChanged(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		change func(t *testing.T, source string)
		says   string
	}{
		{name: "missing", change: func(t *testing.T, source string) {
			if err := os.Remove(source); err != nil {
				t.Fatal(err)
			}
		}, says: "no such file or directory"},
		{name: "changed", change: func(t *testing.T, source string) {
			// The source without its slot grant, as a copy cut short holds it.
			if err := os.WriteFile(source, []byte(strings.Join(gateHistory(), "\n")+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, says: "did not arrive whole"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			out := filepath.Join(t.TempDir(), "raw")
			fixture := newFixture(t, out)
			grant := `{"time":"2001-03-05T08:40:00Z","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`
			content := strings.Join(append(gateHistory(), grant), "\n") + "\n"
			inputs := t.TempDir()
			source := writeInput(t, inputs, "gates.jsonl", content)
			fixture.cfg.Logs = append(fixture.cfg.Logs, source)
			fixture.cfg.Manifests = []string{writeInput(t, inputs, "manifest.sha256",
				fmt.Sprintf("%x  gates.jsonl\n", sha256.Sum256([]byte(content))))}
			if _, err := Collect(context.Background(), fixture.cfg); err != nil {
				t.Fatalf("the collection: %v", err)
			}
			held := rawFiles(t, out)
			for _, name := range []string{raw.RawLogFile, raw.RawCarriedGatesFile, raw.RawCarriedSlotsFile} {
				if len(held[name]) == 0 {
					t.Fatalf("the collection wrote no %s; this test means nothing without it", name)
				}
			}
			wants := fixture.cfg
			wants.Out, wants.Raw = "", out
			if _, err := GitWants(context.Background(), wants); err != nil {
				t.Fatalf("GitWants of the raw directory with the sources the collection read: %v", err)
			}
			row.change(t, source)
			if _, err := GitWants(context.Background(), wants); err == nil ||
				!strings.Contains(err.Error(), source) || !strings.Contains(err.Error(), row.says) {
				t.Errorf("GitWants with the daemon source %s %s gave %v; want a refusal naming it that says %q",
					source, row.name, err, row.says)
			}
		})
	}
}

// partialClone is what the three tests of a clone without file contents rest on: the window
// collected with no clone at all, as the windows of the repositories this reads for were
// collected; that collection carried on in the clone whole, whose git file and pair verdicts
// hold every merge git made; a clone of that repository made without file contents; and what
// git-wants names of it, read from the raw directory of the collection with no clone.
type partialClone struct {
	fixture *fixture
	base    string
	whole   string
	clone   string
	wants   Config
	wanted  []Want
	ran     *gitCommands
}

// newPartialClone builds that fixture.
func newPartialClone(t *testing.T) *partialClone {
	t.Helper()
	dirs := t.TempDir()
	ready := &partialClone{base: filepath.Join(dirs, "base"), whole: filepath.Join(dirs, "whole"), ran: &gitCommands{}}
	ready.fixture = newFixture(t, ready.base)

	// The window read with no clone at all: its GitHub phases are done, and every head and base
	// commit of the repository is an input it lacks, which a collection given a clone now reads
	// again.
	noClone := ready.fixture.cfg
	noClone.GitDirs = nil
	if _, err := Collect(context.Background(), noClone); err != nil {
		t.Fatalf("the collection with no clone: %v", err)
	}
	copyRawDir(t, ready.base, ready.whole)
	whole := ready.fixture.cfg
	whole.Out, whole.Resume = ready.whole, true
	if _, err := Collect(context.Background(), whole); err != nil {
		t.Fatalf("the collection in the clone whole: %v", err)
	}
	if len(merged(t, ready.whole)) == 0 {
		t.Fatal("the collection in the clone whole made no merge, so this test proves nothing of the merges git-wants names")
	}

	ready.clone = bloblessClone(t, ready.fixture.clone)
	ready.wants = ready.fixture.cfg
	ready.wants.Out, ready.wants.Resume = "", false
	ready.wants.Raw = ready.base
	ready.wants.GitDirs = map[string]string{"acme/repo-1": ready.clone}
	ready.wants.OnGit = ready.ran.record
	wanted, err := GitWants(context.Background(), ready.wants)
	if err != nil {
		t.Fatalf("GitWants of the clone without file contents: %v", err)
	}
	ready.wanted = wanted
	return ready
}

// bloblessClone is a bare clone of the repository made without its file contents, as the page
// tells an operator to make one of a repository too large to clone whole. The remote is the
// fixture repository over the file transport, which the test process allows and no collection
// does, and which serves a filter only where its own configuration allows one.
func bloblessClone(t *testing.T, from string) string {
	t.Helper()
	run := fixturegit.Isolated(t, t.TempDir())
	run.Run(from, "git", "config", "uploadpack.allowfilter", "true")
	clone := filepath.Join(t.TempDir(), "acme__repo-1.git")
	run.Run("", "git", "clone", "--bare", "--filter=blob:none", "file://"+from, clone)
	held, err := run.Try(clone, "git", "config", "--get-regexp", `^remote\..*\.promisor$`)
	if err != nil || strings.TrimSpace(held) == "" {
		t.Fatalf("the clone %s holds the file contents (%v): this test proves nothing of a clone without them", clone, err)
	}
	return clone
}

// fetchMergeBlobs runs the fetch the simulator's page gives, for each merge git-wants names:
// git's merge of the two commits in the clone with its fetch on demand allowed, so that git
// fetches each blob that merge reads and nothing else. The merge writes its own trees and blobs
// into an object directory of its own; the packs the fetch brought in go into the clone's own
// objects, and the rest is thrown away.
func fetchMergeBlobs(t *testing.T, clone string, wanted []Want) {
	t.Helper()
	run := fixturegit.Isolated(t, t.TempDir())
	for _, want := range wanted {
		if want.With == "" {
			continue
		}
		objects := filepath.Join(t.TempDir(), "merge-objects")
		if err := os.MkdirAll(objects, 0o755); err != nil {
			t.Fatal(err)
		}
		fetching := run.With("GIT_OBJECT_DIRECTORY="+objects, "GIT_ALTERNATE_OBJECT_DIRECTORIES="+filepath.Join(clone, "objects"))
		// git merge-tree exits 1 for a conflict, which is a verdict and no failure of the fetch.
		if _, err := fetching.Try(clone, "git", "merge-tree", "--write-tree", "--no-messages", "--name-only",
			"-z", want.SHA, want.With); err != nil && !strings.Contains(err.Error(), "exit status 1") {
			t.Fatalf("the fetch of the merge of %s with %s: %v", want.SHA, want.With, err)
		}
		packs, err := filepath.Glob(filepath.Join(objects, "pack", "*"))
		if err != nil {
			t.Fatal(err)
		}
		for _, pack := range packs {
			if err := os.Rename(pack, filepath.Join(clone, "objects", "pack", filepath.Base(pack))); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.RemoveAll(objects); err != nil {
			t.Fatal(err)
		}
	}
}

// mergeWants is the two commits of each merge git-wants named, sorted.
func mergeWants(wanted []Want) [][2]string {
	var merges [][2]string
	for _, want := range wanted {
		if want.With != "" {
			merges = append(merges, [2]string{want.SHA, want.With})
		}
	}
	slices.SortFunc(merges, comparePair)
	return merges
}

// merged is every merge the collection in the raw directory dir recorded, by the two commits it
// merged: git's verdict of each head with a base commit of its chain, which the repository's git
// file holds, and of each pair of heads, which its pair verdicts hold.
func merged(t *testing.T, dir string) map[[2]string]string {
	t.Helper()
	out := map[[2]string]string{}
	verdict := func(conflict bool, paths int) string {
		if !conflict {
			return "clean"
		}
		return "a conflict in " + strconv.Itoa(paths) + " paths"
	}
	for _, line := range gitLines(t, filepath.Join(dir, raw.RawGitDir, "acme__repo-1.jsonl")) {
		if line.Kind != raw.GitReadingLine {
			continue
		}
		for _, read := range line.Head.Verdicts {
			out[[2]string{read.Base, line.Head.SHA}] = verdict(read.Conflict, read.PathCount)
		}
	}
	for _, line := range pairVerdicts(t, dir) {
		if line.Kind == raw.GitPairKind {
			out[[2]string{line.Head1, line.Head2}] = verdict(line.Conflict, line.PathCount)
		}
	}
	return out
}

// failedMerges is what git said of each merge of the raw directory it failed to make, by the
// two commits it was of, of a head with a base commit and of a pair of heads alike. A reading
// git gave no merge base, paths or chain of is no merge and none of these.
func failedMerges(t *testing.T, dir string) map[[2]string]string {
	t.Helper()
	failed := map[[2]string]string{}
	for _, line := range gitLines(t, filepath.Join(dir, raw.RawGitDir, "acme__repo-1.jsonl")) {
		if line.Kind == raw.GitMissingLine && line.Missing.Reason == raw.GitError &&
			strings.HasPrefix(line.Missing.Detail, "git merge-tree") {
			failed[[2]string{line.Missing.Base, line.Missing.Head}] = line.Missing.Detail
		}
	}
	for _, line := range pairVerdicts(t, dir) {
		if line.Kind == raw.GitPairMissingKind && line.Reason == raw.GitError {
			failed[[2]string{line.Head1, line.Head2}] = line.Detail
		}
	}
	return failed
}

// pairVerdicts is the pair verdicts of acme/repo-1 the raw directory holds, and none where the
// collection wrote no such file.
func pairVerdicts(t *testing.T, dir string) []raw.PairVerdictLine {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(dir, raw.RawGitPairsDir, "acme__repo-1.jsonl"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var lines []raw.PairVerdictLine
	for _, line := range strings.Split(strings.TrimSpace(string(content)), "\n") {
		read, err := raw.ParsePairLine([]byte(line))
		if err != nil {
			t.Fatalf("the pair line %s: %v", line, err)
		}
		lines = append(lines, read)
	}
	return lines
}

// comparePair orders two merges by their commits.
func comparePair(a, b [2]string) int {
	if first := strings.Compare(a[0], b[0]); first != 0 {
		return first
	}
	return strings.Compare(a[1], b[1])
}

// copyRawDir copies a raw directory, so that a collection carries on a copy of one another
// collection wrote and leaves that one as it was.
func copyRawDir(t *testing.T, from, to string) {
	t.Helper()
	if err := os.CopyFS(to, os.DirFS(from)); err != nil {
		t.Fatalf("copy %s to %s: %v", from, to, err)
	}
}
