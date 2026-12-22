package codesurvival

import (
	"bytes"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// The method's controls that apply to the replay, each on a repository built with the real git and
// read with the job's patch command, and each with a negative control that shows its assertion can
// fail.

// controlRepo is a base commit, the cohort commit the controls measure (chain index 1), then a
// rename (2), a rewrite in place (3), a delete (4) and the drop of one of two identical lines (5).
func controlRepo(t *testing.T) (*gitRepo, replayed) {
	t.Helper()
	repo := newGitRepo(t)
	repo.write("unrelated.txt", lines("background line", 30))
	repo.commit("base", at(0, 10, 0))
	repo.write("moved/alpha.txt", lines("alpha content unique line", 20))
	repo.write("rewritten.txt", lines("original rewritten body line", 20))
	repo.write("deleted.txt", lines("doomed body line", 20))
	repo.write("dup.txt", "dup head line\nDUPLICATED LINE OF INTEREST\ndup middle line\n"+
		"DUPLICATED LINE OF INTEREST\ndup tail line\n")
	repo.commit("cohort commit", at(1, 10, 0))
	repo.rename("moved/alpha.txt", "moved/beta.txt")
	repo.commit("rename only", at(2, 10, 0))
	repo.write("rewritten.txt", lines("entirely different replacement text", 20))
	repo.commit("rewrite in place", at(3, 10, 0))
	repo.remove("deleted.txt")
	repo.commit("delete the file", at(4, 10, 0))
	repo.write("dup.txt", "dup head line\nDUPLICATED LINE OF INTEREST\ndup middle line\ndup tail line\n")
	repo.commit("drop one of the two copies", at(5, 10, 0))
	r := readChain(t, repo, LogArgs)
	if len(r.chain) != 6 {
		t.Fatalf("the chain holds %d commits, want the 6 the repository made", len(r.chain))
	}
	return repo, r
}

func TestControl1ARenamedFileSurvives(t *testing.T) {
	t.Parallel()
	repo, r := controlRepo(t)
	cohort := r.chain[1].SHA
	want := []Result{{Index: 1, Added: 65, Standing: 24,
		Removals: []Removal{{By: 3, Lines: 20}, {By: 4, Lines: 20}, {By: 5, Lines: 1}}}}
	if got := r.measure(t, 1); !reflect.DeepEqual(got, want) {
		t.Errorf("the cohort reads %+v, want %+v: the rename removes nothing", got, want)
	}
	replay := r.replayOf(1)
	if got := heldIDs(replay, "moved/beta.txt", cohort); !slices.Equal(got,
		[]int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20}) {
		t.Errorf("moved/beta.txt holds the cohort's lines %v, want all 20 of moved/alpha.txt", got)
	}
	if got := heldLines(replay, "moved/alpha.txt"); got != 0 {
		t.Errorf("moved/alpha.txt, renamed away, still holds %d lines", got)
	}

	// The negative control: the same history read without git's rename detection reads the rename
	// as a delete, and the renamed file's 20 lines as removed by it.
	noRenames := slices.Clone(LogArgs)
	noRenames[slices.Index(noRenames, "-M")] = "--no-renames"
	got := readChain(t, repo, noRenames).measure(t, 1)
	if len(got) != 1 || got[0].Standing != 4 || !slices.Contains(got[0].Removals, Removal{By: 2, Lines: 20}) {
		t.Errorf("read with --no-renames the cohort reads %+v, want 4 standing and 20 removed by the rename", got)
	}
}

func TestControl2ARewrittenFileDies(t *testing.T) {
	t.Parallel()
	_, r := controlRepo(t)
	cohort := r.chain[1].SHA
	replay := r.replayOf(1)
	if got := heldLines(replay, "rewritten.txt"); got != 0 {
		t.Errorf("rewritten.txt still holds %d tracked lines", got)
	}
	if got := removedBy(replay, cohort, 3); got != 20 {
		t.Errorf("the rewrite removed %d of the cohort's lines, want 20", got)
	}

	// The negative control: the replay that skipped the rewrite's patch reads the 20 lines alive.
	skipped := r.skipping(3).replayOf(1)
	if got, removed := len(heldIDs(skipped, "rewritten.txt", cohort)), removedBy(skipped, cohort, 3); got != 20 || removed != 0 {
		t.Errorf("with the rewrite's patch skipped rewritten.txt holds %d of the cohort's lines and the rewrite removed %d: "+
			"want 20 and 0", got, removed)
	}
}

func TestControl3ADeletedFileDies(t *testing.T) {
	t.Parallel()
	_, r := controlRepo(t)
	cohort := r.chain[1].SHA
	replay := r.replayOf(1)
	if got := heldLines(replay, "deleted.txt"); got != 0 {
		t.Errorf("deleted.txt still holds %d tracked lines", got)
	}
	if got := removedBy(replay, cohort, 4); got != 20 {
		t.Errorf("the delete removed %d of the cohort's lines, want 20", got)
	}

	// The negative control: the replay that skipped the delete's patch reads the 20 lines alive.
	skipped := r.skipping(4).replayOf(1)
	if got, removed := len(heldIDs(skipped, "deleted.txt", cohort)), removedBy(skipped, cohort, 4); got != 20 || removed != 0 {
		t.Errorf("with the delete's patch skipped deleted.txt holds %d of the cohort's lines and the delete removed %d: "+
			"want 20 and 0", got, removed)
	}
}

func TestControl4ALineIsItsPlaceNotItsText(t *testing.T) {
	t.Parallel()
	repo, r := controlRepo(t)
	cohort := r.chain[1].SHA
	replay := r.replayOf(1)
	alive := heldIDs(replay, "dup.txt", cohort)
	copies := 0
	for _, id := range alive {
		if id == 2 || id == 4 {
			copies++
		}
	}
	if len(alive) != 4 || copies != 1 {
		t.Errorf("dup.txt holds the cohort's lines %v: want 4 alive, one of the two copies at 2 and 4", alive)
	}
	if got := removedBy(replay, cohort, 5); got != 1 {
		t.Errorf("the drop removed %d of the cohort's lines, want the one copy", got)
	}

	// The negative control: a reading by text, which keeps a line of the cohort alive while the
	// tip's dup.txt holds its text, reads both copies alive.
	tip := map[string]bool{}
	for _, text := range strings.Split(string(repo.blobAt(r.chain[5].SHA, "dup.txt")), "\n") {
		tip[text] = true
	}
	byText := 0
	for _, text := range strings.Split(strings.TrimSuffix(string(repo.blobAt(cohort, "dup.txt")), "\n"), "\n") {
		if tip[text] {
			byText++
		}
	}
	if byText != 5 {
		t.Errorf("the text reading keeps %d of the cohort's 5 lines of dup.txt alive, want all 5, both copies", byText)
	}
}

func TestControl8NoCommitIsCreditedBeyondItsLines(t *testing.T) {
	t.Parallel()
	head := lines("# ledger module, header line", 4)
	tail := lines("# ledger module, footer line", 4)
	var block string
	for n := range 10 {
		block += fmt.Sprintf("    ledger_total_%02d = reconcile_quarterly_balance_of_account_%02d(region_code_%02d, closing_period_%02d)\n", n, n, n, n)
	}
	repo := newGitRepo(t)
	repo.write("unrelated.txt", lines("background line", 30))
	repo.commit("base", at(0, 9, 0))
	repo.write("ledger.py", head+block+tail)
	repo.commit("cohort commit", at(1, 9, 0))
	repo.write("ledger.py", head+block+tail+"# the same block again\n"+block)
	tip := repo.commit("copy the block inside the same file", at(2, 9, 0))
	r := readChain(t, repo, LogArgs)
	want := []Result{{Index: 1, Added: 18, Standing: 18}, {Index: 2, Added: 11, Standing: 11}}
	if got := r.measure(t, 1, 2); !reflect.DeepEqual(got, want) {
		t.Errorf("the cohort and its copy read %+v, want %+v: each credited with its own lines", got, want)
	}

	// The negative control: a reading by text, which counts every tip line whose text a cohort line
	// holds, credits the cohort with the copied block too.
	added := map[string]bool{}
	for _, text := range strings.Split(head+block+tail, "\n") {
		if text != "" {
			added[text] = true
		}
	}
	byText := 0
	for _, text := range strings.Split(string(repo.blobAt(tip, "ledger.py")), "\n") {
		if added[text] {
			byText++
		}
	}
	if byText != 28 {
		t.Errorf("the text reading credits the cohort %d lines, want 28, more than the 18 it added", byText)
	}
}

// control9Repo holds what a tree holds: files made (one in a subdirectory), lines inserted in the
// middle of a file, lines deleted and changed in place, a file renamed with an edit, a file deleted,
// a file appended to, a symbolic link and its new target, a binary file, an empty file, a last line
// with no newline, paths with a space, a quote and a non-ASCII letter, a merge commit, a submodule
// and an empty commit. It answers the chain index of the commit the negative control skips.
func control9Repo(t *testing.T) (*gitRepo, int) {
	t.Helper()
	repo := newGitRepo(t)
	split := func(prefix string, count int) []string {
		return strings.SplitAfter(lines(prefix, count), "\n")[:count]
	}
	a, b, d := split("alpha line", 10), split("bravo line", 10), split("delta line", 6)
	c := split("charlie line of the file renamed and edited in one commit", 8)
	write := func(path string, text []string) { repo.write(path, strings.Join(text, "")) }
	write("a.txt", a)
	write("src/lib/b.txt", b)
	write("c.txt", c)
	write("d.txt", d)
	repo.symlink("link", "a.txt")
	repo.writeBytes("image.bin", []byte{0x89, 'P', 'N', 'G', 0, 1, 2, 3, 0, '\n', 4})
	repo.write("empty.txt", "")
	repo.write("tail.txt", "the first line\nthe last line, with no newline")
	repo.write("spaced name.txt", lines("a line of a path with a space", 4))
	repo.write(`quoted "name".txt`, lines("a line of a path with a quote", 3))
	repo.write("naïve.txt", lines("a line of a path with a non-ASCII letter", 5))
	repo.commit("create the files", at(0, 9, 0))

	a = slices.Insert(a, 5, split("alpha line inserted", 3)...)
	write("a.txt", a)
	repo.commit("insert three lines into the middle of a.txt", at(1, 9, 0))
	skip := 1

	b = slices.Delete(b, 3, 5)
	a[1], a[9] = "alpha line 1, changed in place\n", "alpha line 6, changed in place\n"
	write("src/lib/b.txt", b)
	write("a.txt", a)
	repo.write("spaced name.txt", lines("a line of a path with a space", 2)+"an edited line\n")
	repo.write(`quoted "name".txt`, "a new first line\n"+lines("a line of a path with a quote", 3))
	repo.write("naïve.txt", lines("a line of a path with a non-ASCII letter", 3))
	repo.commit("delete from b.txt, change a.txt in place, edit the odd paths", at(2, 9, 0))

	c[2] = "charlie line 2, edited\n"
	c = append(c, "charlie line 8, added\n")
	repo.remove("c.txt")
	write("docs/charlie.txt", c)
	repo.rename("spaced name.txt", "spaced dir/renamed name.txt")
	repo.commit("rename c.txt to docs/charlie.txt with an edit, and move the spaced file", at(3, 9, 0))

	repo.remove("d.txt")
	repo.remove("link")
	repo.symlink("link", "src/lib/b.txt")
	repo.writeBytes("image.bin", []byte{0x89, 'P', 'N', 'G', 0, 9, 9, '\n', 0, 5})
	repo.commit("delete d.txt, point the link elsewhere, change the image", at(4, 9, 0))

	b = append(b, split("bravo line appended", 4)...)
	write("src/lib/b.txt", b)
	repo.write("tail.txt", "the first line\nthe last line, with no newline\nand one more\n")
	repo.commit("append to b.txt and tail.txt", at(5, 9, 0))

	repo.branch("side")
	repo.write("side.txt", lines("a line of the side branch", 7))
	a = append(a, "alpha line appended on the side branch\n")
	write("a.txt", a)
	repo.commit("side branch work", at(6, 9, 0))
	repo.checkout("main")
	repo.write("main.txt", lines("a line of main meanwhile", 2))
	repo.commit("main meanwhile", at(6, 12, 0))
	repo.merge("side", "merge the side branch", at(7, 9, 0))

	repo.submodule("vendored", repo.head())
	repo.commit("add a submodule entry", at(8, 9, 0))
	repo.commit("an empty commit", at(9, 9, 0))
	return repo, skip
}

// lineCount is how many lines git's diff counts in a blob: its newlines, and one more for a last
// line with none.
func lineCount(content []byte) int {
	count := bytes.Count(content, []byte{'\n'})
	if len(content) > 0 && content[len(content)-1] != '\n' {
		count++
	}
	return count
}

// treeMismatches compares the lines replay holds with each file of the tree at tip: a text file's
// line count, a symbolic link as a one-line file, no line of a binary file or a submodule, and no
// path the tree does not hold. It answers the mismatches and how many entries it compared.
func treeMismatches(repo *gitRepo, tip string, replay *replay) ([]string, int) {
	var mismatches []string
	compared := 0
	held := map[string]bool{}
	for _, entry := range repo.tree(tip) {
		want := 0
		switch {
		case entry.Type == "commit":
		case entry.Mode == "120000":
			want = 1
		default:
			if content := repo.blob(entry.Object); bytes.IndexByte(content, 0) < 0 {
				want = lineCount(content)
			}
		}
		held[entry.Path] = true
		compared++
		if got := heldLines(replay, entry.Path); got != want {
			mismatches = append(mismatches, fmt.Sprintf("%s (%s %s): %d lines replayed, %d in the tree",
				entry.Path, entry.Mode, entry.Type, got, want))
		}
	}
	for path := range replay.paths {
		if !held[path] {
			mismatches = append(mismatches, fmt.Sprintf("%s: %d lines replayed, not in the tree", path,
				heldLines(replay, path)))
		}
	}
	slices.Sort(mismatches)
	return mismatches, compared
}

func TestControl9TheReplayReproducesTheTree(t *testing.T) {
	t.Parallel()
	repo, skip := control9Repo(t)
	tip := repo.head()
	read := map[string]func(t *testing.T) replayed{
		"the job's git log": func(t *testing.T) replayed { return readChain(t, repo, LogArgs) },
		"git log with git's default path quoting": func(t *testing.T) replayed {
			return readChain(t, repo, slices.Delete(slices.Clone(LogArgs), 0, 2))
		},
		"GitHub's diff media type": func(t *testing.T) replayed {
			var out replayed
			for _, commit := range repo.firstParents(tip, LogArgs) {
				files, err := ParseDiff(repo.githubDiff(commit.SHA))
				if err != nil {
					t.Fatalf("parse GitHub's shape of %s: %v", commit.SHA, err)
				}
				out.chain = append(out.chain, Commit{SHA: commit.SHA, CommittedAt: commit.CommittedAt})
				out.patches = append(out.patches, files)
			}
			return out
		},
	}
	for source, readOf := range read {
		r := readOf(t)
		every := make([]int, len(r.chain))
		for index := range every {
			every[index] = index
		}
		mismatches, compared := treeMismatches(repo, tip, r.replayOf(every...))
		if compared < 13 {
			t.Fatalf("%s: compared %d entries of the tree, want its 13", source, compared)
		}
		if len(mismatches) > 0 {
			t.Errorf("%s: the replay does not reproduce the tree:\n%s", source, strings.Join(mismatches, "\n"))
		}

		// The negative control: the same replay with one middle commit's patch skipped does not
		// reproduce the tree.
		if mismatches, _ := treeMismatches(repo, tip, r.skipping(skip).replayOf(every...)); len(mismatches) == 0 {
			t.Errorf("%s: the replay that skipped one patch reproduces the tree: the comparison cannot fail", source)
		}
	}
}

func TestAMergeIsCreditedWithItsFirstParentDiffAlone(t *testing.T) {
	t.Parallel()
	repo := newGitRepo(t)
	repo.write("base.txt", lines("base line", 5))
	repo.commit("base", at(0, 9, 0))
	repo.branch("feature")
	feature := strings.SplitAfter(lines("feature line", 12), "\n")[:12]
	repo.write("feature.txt", strings.Join(feature, ""))
	repo.commit("feature work", at(1, 9, 0))
	feature[2] = "feature line 2, reworked on the branch\n"
	repo.write("feature.txt", strings.Join(feature, ""))
	repo.commit("rework a line on the branch", at(2, 9, 0))
	repo.checkout("main")
	repo.write("base.txt", lines("base line", 6))
	repo.commit("main moves on", at(3, 9, 0))
	merge := repo.merge("feature", "merge the feature", at(5, 9, 0))
	r := readChain(t, repo, LogArgs)
	if len(r.chain) != 3 || r.chain[2].SHA != merge {
		t.Fatalf("the first-parent chain is %+v, want base, main's commit and the merge commit %s", r.chain, merge)
	}
	want := []Result{{Index: 2, Added: 12, Standing: 12}}
	if got := r.measure(t, 2); !reflect.DeepEqual(got, want) {
		t.Errorf("the merge reads %+v, want %+v: the 12 lines its first-parent diff adds", got, want)
	}

	// The negative control: the branch's own commits' patches add 13 lines between them, the line
	// the second one rewrote counted twice.
	branch := 0
	for _, commit := range repo.firstParents(merge+"^2", LogArgs)[1:] {
		files, err := ParseDiff(commit.Patch)
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range files {
			for _, hunk := range file.Hunks {
				branch += hunk.Added
			}
		}
	}
	if branch != 13 {
		t.Errorf("the branch's own commits add %d lines, want 13", branch)
	}
}
