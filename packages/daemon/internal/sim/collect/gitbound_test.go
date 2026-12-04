package collect

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// A run reads a head of a pull request only while it stands at the head of that pull request:
// from the push that made it to the push that replaces it. It asks git's verdict of that head
// against the base branch as it stood at a moment in that stretch, so a verdict of it against a
// base commit GitHub merged after the push that replaced it is one no run can read, and the
// hours of merges that make it are hours thrown away.
//
// So the collector merges each head but a pull request's last only with the base commits up to
// the last place of its chain GitHub had merged by the moment of the push that replaces it, and
// merges no base after that place: the reading of such a head is a prefix of the full one, and
// the last head, which no push replaces, runs to the tip.
func TestAReplacedHeadIsMergedOnlyWithTheBasesARunCanReadItAgainst(t *testing.T) {
	t.Parallel()
	clone, bases, heads := boundRepository(t)
	for _, row := range []struct {
		name string
		// merged is the moment GitHub merged each base commit after the merge base, "" for one
		// the record gives no moment for, and heads the pull request's heads in the file's own
		// order, each with the moment it stood from and the base commits its reading is to hold.
		merged []string
		heads  []boundHead
		// pushed is each push of a head the timeline holds beside the heads' own.
		pushed []boundHead
	}{
		{
			name:   "a replaced head is merged up to the base at the push that replaced it",
			merged: []string{"11:00", "13:00", "14:00"},
			heads: []boundHead{
				{head: 0, at: "10:00", want: []int{1}},
				{head: 1, at: "12:00", want: []int{1, 2, 3}},
			},
		},
		{
			name:   "the base merged at the moment of that push is kept, and so is an earlier base with no moment",
			merged: []string{"", "12:00", "14:00"},
			heads: []boundHead{
				{head: 0, at: "10:00", want: []int{1, 2}},
				{head: 1, at: "12:00", want: []int{1, 2, 3}},
			},
		},
		{
			name:   "the first of two heads pushed in one moment runs to the tip, since no push after it stands later",
			merged: []string{"11:00", "13:00", "14:00"},
			heads: []boundHead{
				{head: 0, at: "10:00", want: []int{1}},
				{head: 1, at: "12:00", want: []int{1, 2, 3}},
				{head: 2, at: "12:00", want: []int{1, 2, 3}},
			},
		},
		{
			name:   "a head pushed again is merged up to the push that replaces it after that",
			merged: []string{"11:00", "13:30", "15:00"},
			heads: []boundHead{
				{head: 0, at: "10:00", want: []int{1, 2}},
				{head: 1, at: "12:00", want: []int{1, 2}},
				{head: 2, at: "14:00", want: []int{1, 2, 3}},
			},
			pushed: []boundHead{{head: 0, at: "13:00"}},
		},
	} {
		// The rows share one clone, and a merge removes the directory it writes its trees and
		// blobs into as it ends, so they run in turn, as a collection's merges do.
		t.Run(row.name, func(t *testing.T) {
			merges := make([]raw.RawMerge, 0, len(row.merged))
			for i, when := range row.merged {
				merges = append(merges, raw.RawMerge{SHA: bases[i+1], At: boundAt(t, when), Branch: "main"})
			}
			var timeline []raw.TimelineEvent
			var file []raw.GitHead
			for _, head := range row.heads {
				timeline = append(timeline, raw.TimelineEvent{
					Kind: raw.EventCommitted, At: boundAt(t, head.at), Commit: heads[head.head]})
				file = append(file, raw.GitHead{SHA: heads[head.head], At: boundAt(t, head.at), From: raw.GitHeadCommit})
			}
			for _, push := range row.pushed {
				timeline = append(timeline, raw.TimelineEvent{
					Kind: raw.EventForcePushed, At: boundAt(t, push.at), Commit: heads[push.head]})
			}
			r := &repoReads{name: "acme/repo-1", merges: merges,
				timelines: map[int][]raw.TimelineEvent{10: timeline}}
			pulls := []prGit{{number: 10, base: "main", tip: bases[len(bases)-1], heads: file}}

			c := &collection{out: t.TempDir(), files: map[string]string{},
				guard: &gitGuard{limit: DefaultMemoryCap}, verdicts: map[commitPair]mergeVerdict{}}
			lines := writeBoundGit(t, c, r, pulls, clone)

			var want []string
			for _, head := range row.heads {
				read, held := lines[heads[head.head]]
				if !held {
					t.Fatalf("the git file holds no reading of the head %s", boundName(heads[head.head], bases, heads))
				}
				var got []string
				for _, verdict := range read.Verdicts {
					got = append(got, boundName(verdict.Base, bases, heads))
				}
				var wanted []string
				for _, base := range head.want {
					wanted = append(wanted, boundName(bases[base], bases, heads))
					want = append(want, boundName(bases[base], bases, heads)+"+"+boundName(heads[head.head], bases, heads))
				}
				if !slices.Equal(got, wanted) {
					t.Errorf("the reading of the head %s holds the verdicts %v; want %v",
						boundName(heads[head.head], bases, heads), got, wanted)
				}
			}
			// Every merge the collection made, which is what its memo of verdicts holds: a batch
			// names its merges on the standard input of one merge-tree and not on a command line,
			// so the memo, and not the commands run, is where the merges made are counted.
			var merged []string
			for pair := range c.verdicts {
				merged = append(merged, boundName(pair.one, bases, heads)+"+"+boundName(pair.two, bases, heads))
			}
			slices.Sort(merged)
			slices.Sort(want)
			if !slices.Equal(merged, slices.Compact(want)) {
				t.Errorf("the collection merged %v; want %v, and no merge of a base no run can read the head against",
					merged, slices.Compact(want))
			}
		})
	}
}

// A collection before this one that merged each head with every base commit of its chain kept
// blocks that are no prefix of the file this collection writes: its readings of the heads a
// push replaced hold verdicts of base commits merged after that push, which this collection
// merges no more. A resume leaves such a record out whole and reads the repository again,
// saying so on its standard error, and keeps git's verdicts of the merges those blocks record,
// so that the reading again costs no merge. A record of this collection's own blocks is taken
// as it stands.
func TestAResumeLeavesOutAGitRecordThatWasReadPastTheBound(t *testing.T) {
	t.Parallel()
	base2, base3 := strings.Repeat("b", 40), strings.Repeat("c", 40)
	head1, head2 := strings.Repeat("1", 40), strings.Repeat("2", 40)
	for _, row := range []struct {
		name     string
		verdicts []string
		taken    bool
	}{
		{name: "a record of the blocks this collection writes is taken", verdicts: []string{base2}, taken: true},
		{name: "a record whose reading runs past the push that replaced the head is left out",
			verdicts: []string{base2, base3}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var said strings.Builder
			c := &collection{out: t.TempDir(), cfg: Config{Resume: true, Stderr: &said},
				files: map[string]string{}, verdicts: map[commitPair]mergeVerdict{}}
			record := rawPath(CollectGitDir, "acme__repo-1.jsonl")
			var block []byte
			for _, line := range boundRecord(t, row.verdicts, head1, head2, base2, base3) {
				block = append(append(block, line...), '\n')
			}
			if err := c.keepRecord(record, block); err != nil {
				t.Fatal(err)
			}
			r := &repoReads{name: "acme/repo-1", timelines: map[int][]raw.TimelineEvent{},
				merges: []raw.RawMerge{
					{SHA: base2, At: boundAt(t, "11:00"), Branch: "main"},
					{SHA: base3, At: boundAt(t, "13:00"), Branch: "main"},
				}}
			pulls := []prGit{{number: 10, base: "main", heads: []raw.GitHead{
				{SHA: head1, At: boundAt(t, "10:00"), From: raw.GitHeadCommit},
				{SHA: head2, At: boundAt(t, "12:00"), From: raw.GitHeadCommit},
			}}}

			kept, err := c.takeGit(r, pulls)
			if err != nil {
				t.Fatalf("the record of the collection before this one: %v", err)
			}
			if took := kept.pulls[10]; took != row.taken {
				t.Errorf("the resume took the block of #10: %v, want %v (it wrote %q)", took, row.taken, said.String())
			}
			if len(kept.bytes) == 0 && row.taken {
				t.Error("the resume wrote none of the record's bytes into the git file")
			}
			if said.Len() > 0 != !row.taken {
				t.Errorf("the resume said %q on its standard error", said.String())
			}
			if !row.taken && !strings.Contains(said.String(), "acme/repo-1") {
				t.Errorf("the resume did not name the repository it reads again: %q", said.String())
			}
			// Whether the blocks are taken or not, the verdicts they hold are git's own, so no
			// merge they record is made again.
			for _, base := range row.verdicts {
				if _, held := c.verdicts[commitPair{one: base, two: head1}]; !held {
					t.Errorf("the collection holds no verdict of the merge of %s with the head the record read it against",
						base)
				}
			}
		})
	}
}

// boundRecord is the blocks of a repository's git file that a collection before this one kept:
// the commits' block of two base commits, and a pull request of two heads whose first head was
// read against the base commits named, which is every base commit of its chain where the
// collection that wrote it read past the push that replaced that head.
func boundRecord(t *testing.T, verdicts []string, head1, head2, base2, base3 string) []json.RawMessage {
	t.Helper()
	read := raw.GitReadingFields{Kind: raw.GitReadingLine, PR: 10, SHA: head1, Tip: base3, MergeBase: base2,
		Paths: []string{"a.go"}, Verdicts: []raw.GitVerdict{}}
	for _, base := range verdicts {
		read.Verdicts = append(read.Verdicts, raw.GitVerdict{Base: base, Conflict: true, PathCount: 1})
	}
	lines := []any{
		raw.GitCommitFields{Kind: raw.GitCommitLine, SHA: base2, Paths: []string{"a.go"}},
		raw.GitCommitFields{Kind: raw.GitCommitLine, SHA: base3, Paths: []string{"a.go"}},
		raw.GitDoneFields{Kind: raw.GitDoneLine},
		raw.GitPullFields{Kind: raw.GitPullLine, PR: 10, Base: "main", BaseChanges: []time.Time{}, Heads: 2},
		raw.GitHeadFields{Kind: raw.GitHeadLine, PR: 10, SHA: head1, At: boundAt(t, "10:00"), From: raw.GitHeadCommit},
		raw.GitHeadFields{Kind: raw.GitHeadLine, PR: 10, SHA: head2, At: boundAt(t, "12:00"), From: raw.GitHeadCommit},
		read,
		raw.GitReadingFields{Kind: raw.GitReadingLine, PR: 10, SHA: head2, Tip: base3, MergeBase: base2,
			Paths: []string{"a.go"}, Verdicts: []raw.GitVerdict{{Base: base2, Conflict: true, PathCount: 1}}},
		raw.GitDoneFields{Kind: raw.GitDoneLine, PR: 10},
	}
	out := make([]json.RawMessage, 0, len(lines))
	for _, line := range lines {
		encoded, err := json.Marshal(line)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, encoded)
	}
	return out
}

// boundHead is one head of the pull request these rows read: which head of the fixture's
// repository it is, the moment the record gives the push that made it, and the base commits of
// the fixture's chain its reading is to hold the verdicts of.
type boundHead struct {
	head int
	at   string
	want []int
}

// boundAt is a moment of the fixtures' day, and the zero moment for "", which is what the
// window holds of a base commit the record gives no merge time of.
func boundAt(t *testing.T, clock string) time.Time {
	t.Helper()
	if clock == "" {
		return time.Time{}
	}
	return at(t, "2001-03-05T"+clock+":00Z")
}

// boundName is a commit as these failures name it: `b2` for a base commit of the fixture's
// chain, `h1` for a head of it.
func boundName(sha string, bases, heads []string) string {
	if at := slices.Index(bases, sha); at >= 0 {
		return fmt.Sprintf("b%d", at+1)
	}
	if at := slices.Index(heads, sha); at >= 0 {
		return fmt.Sprintf("h%d", at+1)
	}
	return sha
}

// writeBoundGit writes the repository's git file as a collection's git phase writes it, with the
// clone given, and answers the reading of each head it holds, by the head's commit.
func writeBoundGit(t *testing.T, c *collection, r *repoReads, pulls []prGit, clone string) map[string]raw.GitHead {
	t.Helper()
	ctx := context.Background()
	git := &cloneReads{clone: c.clone(clone), asked: map[string]bool{}}
	commits := make([]string, 0, len(r.merges))
	for _, merge := range r.merges {
		commits = append(commits, merge.SHA)
	}
	asked := askedCommits(commits, pulls)
	git.holds = git.clone.present(ctx, asked)
	for _, sha := range asked {
		git.asked[sha] = true
	}
	name := rawPath(raw.RawGitDir, raw.RepoDir(r.name)+".jsonl")
	out, err := c.open(name)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.writeGit(ctx, r, out, git, pulls, newGitKept())
	if err := out.close(err); err != nil {
		t.Fatalf("the repository's git file: %v", err)
	}
	readings := map[string]raw.GitHead{}
	for _, line := range gitLines(t, filepath.Join(c.out, filepath.FromSlash(name))) {
		switch line.Kind {
		case raw.GitReadingLine:
			readings[line.Head.SHA] = line.Head
		case raw.GitMissingLine:
			t.Errorf("git gave no reading of the head %s against %s: %s %s",
				line.Missing.Head, line.Missing.Base, line.Missing.Reason, line.Missing.Detail)
		}
	}
	return readings
}

// boundRepository builds the repository these rows read: a base branch of four first-parent
// commits, each of the three after the first changing the file the heads change, and three heads
// off the first, each changing that file too. So every base commit after the merge base touches
// every head, and a head's reading holds a verdict of every one of them up to its bound and none
// after it.
func boundRepository(t *testing.T) (clone string, bases, heads []string) {
	t.Helper()
	run := fixturegit.Isolated(t, t.TempDir()).With(
		"GIT_AUTHOR_DATE=2001-03-05T09:00:00Z", "GIT_COMMITTER_DATE=2001-03-05T09:00:00Z")
	clone = filepath.Join(t.TempDir(), "repo-1")
	run.Run("", fixturegit.InitWorkTree(clone, "main")...)
	commit := func(message, text string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(clone, "shared.txt"), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		run.Run(clone, "git", "add", "--all")
		run.Run(clone, "git", "commit", "--quiet", "--message", message)
		return strings.TrimSpace(run.Out(clone, "git", "rev-parse", "HEAD"))
	}
	for i := range 4 {
		bases = append(bases, commit(fmt.Sprintf("base %d", i+1), fmt.Sprintf("base %d\n", i+1)))
	}
	for i := range 3 {
		run.Run(clone, "git", "checkout", "--quiet", "-b", fmt.Sprintf("head-%d", i+1), bases[0])
		heads = append(heads, commit(fmt.Sprintf("head %d", i+1), fmt.Sprintf("head %d\n", i+1)))
	}
	run.Run(clone, "git", "checkout", "--quiet", "main")
	return clone, bases, heads
}
