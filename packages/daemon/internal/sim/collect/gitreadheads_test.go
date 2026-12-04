package collect

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// A run asks git whether a head conflicts with the base branch only to decide a read of a merge
// state, and it decides each read on the head the read itself names (R2). So the collector
// merges with the base commits the heads a read names and no others, and merges each of those
// with every commit of its chain that touches it, up to the tip of the base branch. Every other
// head gets its reading all the same — the tip, the merge base and the paths the pair verdicts
// are chosen by — with an empty list of verdicts and no merge of its own.
func TestOnlyAHeadAReadNamesIsMergedWithTheBaseCommits(t *testing.T) {
	t.Parallel()
	clone, bases, heads := readHeadRepository(t)
	whole := []int{1, 2, 3}
	for _, row := range []struct {
		name  string
		reads []mergeStateRead
		// want is the base commits of the chain each head's reading is to hold the verdicts of,
		// by the head's place among the pull request's heads.
		want [][]int
	}{
		{
			name:  "the head a read names is merged with every base of its chain, up to the tip",
			reads: []mergeStateRead{{number: 10, headSHA: heads[1], at: headMoment(t, "12:30")}},
			want:  [][]int{nil, whole, nil},
		},
		{
			name:  "a read that names the head the record stood at names that head",
			reads: []mergeStateRead{{number: 10, recordedHead: heads[2], at: headMoment(t, "14:30")}},
			want:  [][]int{nil, nil, whole},
		},
		{
			name:  "a read that names no head at all names the head standing at its moment",
			reads: []mergeStateRead{{number: 10, at: headMoment(t, "13:30")}},
			want:  [][]int{nil, whole, nil},
		},
		{
			name: "two reads of two heads name both, and the head between them is merged with nothing",
			reads: []mergeStateRead{
				{number: 10, headSHA: heads[0], at: headMoment(t, "10:30")},
				{number: 10, headSHA: heads[2], at: headMoment(t, "14:30")},
			},
			want: [][]int{whole, nil, whole},
		},
		{
			name:  "a read of another pull request names no head of this one",
			reads: []mergeStateRead{{number: 11, headSHA: heads[1], at: headMoment(t, "12:30")}},
			want:  [][]int{nil, nil, nil},
		},
	} {
		// The rows share one clone, and a merge removes the directory it writes its trees and
		// blobs into as it ends, so they run in turn, as a collection's merges do.
		t.Run(row.name, func(t *testing.T) {
			var argv [][]string
			c := &collection{out: t.TempDir(), files: map[string]string{},
				cfg:      Config{OnGit: func(line []string) { argv = append(argv, line) }},
				guard:    &gitGuard{limit: DefaultMemoryCap},
				verdicts: map[commitPair]mergeVerdict{},
				lines:    lineFacts{reads: row.reads}}
			r, pulls := readHeadReads(t, bases, heads, row.reads)
			lines := writeRepoGit(t, c, r, pulls, clone, newGitKept())

			var want []string
			for place, head := range heads {
				read, held := lines[head]
				if !held {
					t.Fatalf("the git file holds no reading of the head %s", shaName(head, bases, heads))
				}
				if read.Tip != bases[len(bases)-1] || read.MergeBase != bases[0] || !slices.Equal(read.Paths, []string{"shared.txt"}) {
					t.Errorf("the reading of the head %s is tip %s, merge base %s, paths %v; want the tip %s, the merge "+
						"base %s and the paths it changes, which the pair verdicts are chosen by",
						shaName(head, bases, heads), shaName(read.Tip, bases, heads), shaName(read.MergeBase, bases, heads),
						read.Paths, shaName(bases[len(bases)-1], bases, heads), shaName(bases[0], bases, heads))
				}
				var got []string
				for _, verdict := range read.Verdicts {
					got = append(got, shaName(verdict.Base, bases, heads))
				}
				var wanted []string
				for _, base := range row.want[place] {
					wanted = append(wanted, shaName(bases[base], bases, heads))
					want = append(want, shaName(bases[base], bases, heads)+"+"+shaName(head, bases, heads))
				}
				if !slices.Equal(got, wanted) {
					t.Errorf("the reading of the head %s holds the verdicts %v; want %v",
						shaName(head, bases, heads), got, wanted)
				}
			}
			// Every merge the collection made, which is what its memo of verdicts holds: a batch
			// names its merges on the standard input of one merge-tree and not on a command line,
			// so the memo, and not the commands run, is where the merges made are counted.
			var merged []string
			for pair := range c.verdicts {
				merged = append(merged, shaName(pair.one, bases, heads)+"+"+shaName(pair.two, bases, heads))
			}
			slices.Sort(merged)
			slices.Sort(want)
			if !slices.Equal(merged, slices.Compact(want)) {
				t.Errorf("the collection merged %v; want %v, and no merge of a head no read names", merged, slices.Compact(want))
			}
			if merges := len(mergeCommands(argv)); len(want) == 0 && merges > 0 {
				t.Errorf("the collection ran %d merge-tree commands for a repository no read of its heads names; want none", merges)
			}
		})
	}
}

// A window whose log holds no read of a merge state at all, which every window of a deployment
// before the release that wrote those lines is, is one the reader of the raw directory builds a
// read for at the end of each stretch of an issue's recorded work in which its pull request
// stood on a head that could conflict with its base. The heads standing at those ends are the
// heads such a window's runs read, so the collector merges those with the base commits of their
// chains and no others, naming them from the same facts and through the same reading of a pull
// request's heads as the reader does.
func TestAWindowThatLoggedNoReadMergesTheHeadsStandingAtTheStretchEnds(t *testing.T) {
	t.Parallel()
	clone, bases, heads := readHeadRepository(t)
	whole := []int{1, 2, 3}
	// The stretches the reader of the raw directory reads from these lines, and builds a read
	// of a merge state at the end of each of: a conflict sends the issue back from testing at
	// one o'clock, which ends the first, and its merge at six ends the second.
	stretches := raw.StretchEndsOfLines(noReadManifest(t), noReadLines(t))
	var ended []string
	for _, end := range stretches["ACME-1"] {
		ended = append(ended, end.Move.At.UTC().Format("15:04"))
	}
	if want := []string{"13:00", "18:00"}; !slices.Equal(ended, want) {
		t.Fatalf("the stretches of ACME-1's recorded work end at %v, want %v, which these rows are of", ended, want)
	}
	for _, row := range []struct {
		name string
		// headRef is the branch the pull request's head stands on, and moved says whether the
		// issue's Dispatch events move the pull request to it: either tells whose it is.
		headRef string
		moved   bool
		want    [][]int
	}{
		{
			name: "the heads standing at the two stretch ends are merged, and the head between them is not",
			// The pull request is the issue's by the branch its head stands on, as the reader
			// reads a pull request nothing else names for an issue.
			headRef: "legion/ACME-1",
			want:    [][]int{whole, nil, whole},
		},
		{
			name:    "a pull request moved to the issue is the issue's own",
			headRef: "person-1/work",
			moved:   true,
			want:    [][]int{whole, nil, whole},
		},
		{
			name:    "a pull request of no issue of the window's project has no stretch, and no head of it is merged",
			headRef: "person-1/work",
			want:    [][]int{nil, nil, nil},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			var argv [][]string
			facts := &issueFacts{repo: "acme/repo-1"}
			if row.moved {
				facts.attributions = []raw.DispatchAttribution{{Repo: "acme/repo-1", Number: 10, To: "ACME-1"}}
			}
			c := &collection{out: t.TempDir(), files: map[string]string{},
				cfg:       Config{Project: "ACME", OnGit: func(line []string) { argv = append(argv, line) }},
				guard:     &gitGuard{limit: DefaultMemoryCap},
				verdicts:  map[commitPair]mergeVerdict{},
				issues:    map[string]*issueFacts{"ACME-1": facts},
				stretches: stretches}
			r, pulls := readHeadReads(t, bases, heads, nil)
			// The heads stand at ten, two and four, so the head standing at the end of the
			// first stretch is the first and the head standing at the end of the second is the
			// last.
			for place, clock := range []string{"10:00", "14:00", "16:00"} {
				pulls[0].heads[place].At = headMoment(t, clock)
				r.timelines[10][place].At = headMoment(t, clock)
			}
			r.pulls = map[int]raw.PullRequest{10: {Number: 10, HeadRef: row.headRef, Created: headMoment(t, "10:00")}}
			lines := writeRepoGit(t, c, r, pulls, clone, newGitKept())

			var want []string
			for place, head := range heads {
				read, held := lines[head]
				if !held {
					t.Fatalf("the git file holds no reading of the head %s", shaName(head, bases, heads))
				}
				if !slices.Equal(read.Paths, []string{"shared.txt"}) {
					t.Errorf("the reading of the head %s holds the paths %v; want the paths it changes, which the "+
						"pair verdicts are chosen by", shaName(head, bases, heads), read.Paths)
				}
				var got []string
				for _, verdict := range read.Verdicts {
					got = append(got, shaName(verdict.Base, bases, heads))
				}
				var wanted []string
				for _, base := range row.want[place] {
					wanted = append(wanted, shaName(bases[base], bases, heads))
					want = append(want, shaName(bases[base], bases, heads)+"+"+shaName(head, bases, heads))
				}
				if !slices.Equal(got, wanted) {
					t.Errorf("the reading of the head %s holds the verdicts %v; want %v",
						shaName(head, bases, heads), got, wanted)
				}
			}
			var merged []string
			for pair := range c.verdicts {
				merged = append(merged, shaName(pair.one, bases, heads)+"+"+shaName(pair.two, bases, heads))
			}
			slices.Sort(merged)
			slices.Sort(want)
			if !slices.Equal(merged, slices.Compact(want)) {
				t.Errorf("the collection merged %v; want %v, and no merge of a head no stretch of the issue's work ended on",
					merged, slices.Compact(want))
			}
			if merges := len(mergeCommands(argv)); len(want) == 0 && merges > 0 {
				t.Errorf("the collection ran %d merge-tree commands for a repository whose heads no run reads; want none",
					merges)
			}
		})
	}
}

// noReadManifest is the window the rows of a log that holds no read of a merge state collect:
// a day of one part, which the boot line of noReadLines stands at.
func noReadManifest(t *testing.T) raw.RawManifest {
	t.Helper()
	return raw.RawManifest{
		Format:  raw.RawFormat,
		Project: "ACME",
		From:    headMoment(t, "09:00"),
		To:      headMoment(t, "20:00"),
		Parts: []raw.RawPart{{Start: headMoment(t, "09:00"), Release: "legion-v20.42.5",
			Commit: strings.Repeat("a", 40), Rule: "legion-v20.42.5"}},
	}
}

// noReadLines is the daemon's lines of that window: the boot its part stands at, the slot the
// issue holds over its work, and the issue's phase moves, with no read of a merge state at all,
// as every window of a deployment before the release that wrote those reads holds none.
func noReadLines(t *testing.T) []raw.LogLine {
	t.Helper()
	moved := func(clock, from, to, trigger string) string {
		return fmt.Sprintf(`{"time":%q,"level":"INFO","msg":"workflow: phase changed","issue":"ACME-1",`+
			`"tree":"ACME-1","from":%q,"to":%q,"trigger":%q,"status":"in_progress"}`,
			headMoment(t, clock).Format(time.RFC3339), from, to, trigger)
	}
	texts := []string{
		`{"time":"2001-03-05T09:30:00Z","level":"INFO","msg":"legion daemon started","project":"ACME","admissionCap":4}`,
		`{"time":"2001-03-05T10:00:00Z","level":"INFO","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`,
		moved("11:00", "implementing", "testing", "implementation_ready"),
		moved("13:00", "testing", "implementing", "conflict"),
		moved("15:00", "implementing", "testing", "implementation_ready"),
		moved("17:00", "testing", "merging", "tester_passed"),
		moved("18:00", "merging", "done", "pull_request_merged"),
	}
	lines := make([]raw.LogLine, 0, len(texts))
	for _, text := range texts {
		line, err := raw.ParseLogLine([]byte(text))
		if err != nil {
			t.Fatalf("the line %s: %v", text, err)
		}
		if line == nil {
			t.Fatalf("the reader keeps no line of %s, so these rows read nothing of it", text)
		}
		lines = append(lines, line)
	}
	return lines
}

// A collection before this one that merged every head with the base commits of its chain kept
// blocks that are no blocks of the file this collection writes: its readings of the heads no
// read names hold verdicts, which this collection merges no more. A resume leaves such a record
// out whole and reads the repository again, saying so on its standard error, and keeps git's
// verdict of each merge those blocks record, so that the reading again costs no merge. A record
// of this collection's own blocks is taken as it stands.
func TestAResumeLeavesOutAGitRecordThatMergedAHeadNoReadNames(t *testing.T) {
	t.Parallel()
	base2, base3 := strings.Repeat("b", 40), strings.Repeat("c", 40)
	head1, head2 := strings.Repeat("1", 40), strings.Repeat("2", 40)
	for _, row := range []struct {
		name string
		// read and unread are the base commits each of the two heads' readings holds the
		// verdicts of; a read of the window's log names the first head and none the second.
		read, unread []string
		taken        bool
	}{
		{name: "a record whose verdicts stand at the head a read names is taken",
			read: []string{base2, base3}, taken: true},
		{name: "a record that merged the head no read names is left out", read: []string{base2, base3},
			unread: []string{base2}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var said strings.Builder
			reads := []mergeStateRead{{repo: "acme/repo-1", number: 10, headSHA: head1, at: headMoment(t, "10:30")}}
			c := &collection{out: t.TempDir(), cfg: Config{Resume: true, Stderr: &said},
				files: map[string]string{}, verdicts: map[commitPair]mergeVerdict{},
				lines: lineFacts{reads: reads}}
			record := rawPath(CollectGitDir, "acme__repo-1.jsonl")
			var block []byte
			for _, line := range gitRecord(t, row.read, row.unread, head1, head2, base2, base3) {
				block = append(append(block, line...), '\n')
			}
			if err := c.keepRecord(record, block); err != nil {
				t.Fatal(err)
			}
			r := &repoReads{name: "acme/repo-1", timelines: map[int][]raw.TimelineEvent{}, reads: reads,
				merges: []raw.RawMerge{
					{SHA: base2, At: headMoment(t, "11:00"), Branch: "main"},
					{SHA: base3, At: headMoment(t, "13:00"), Branch: "main"},
				}}
			pulls := []prGit{{number: 10, base: "main", heads: []raw.GitHead{
				{SHA: head1, At: headMoment(t, "10:00"), From: raw.GitHeadCommit},
				{SHA: head2, At: headMoment(t, "12:00"), From: raw.GitHeadCommit},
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
			for _, base := range row.read {
				if _, held := c.verdicts[commitPair{one: base, two: head1}]; !held {
					t.Errorf("the collection holds no verdict of the merge of %s with the head the record read it against",
						base)
				}
			}
			for _, base := range row.unread {
				if _, held := c.verdicts[commitPair{one: base, two: head2}]; !held {
					t.Errorf("the collection holds no verdict of the merge of %s with the head the record read it against",
						base)
				}
			}
		})
	}
}

// The collector that merged a head with the bases up to the push that replaced it wrote blocks
// whose verdicts this collection cannot tell from its own: a block whose every head is a head a
// read names, one of them cut short at that bound, holds verdicts at the heads this collection
// merges and nowhere else. So every block this collection writes names the rule it was written
// under, and a resume reads again every block that names none, saying so on its standard error:
// the reading again runs no merge the verdicts of that block already hold.
func TestAResumeReadsAgainAGitRecordThatNamesNoRule(t *testing.T) {
	t.Parallel()
	clone, bases, heads := readHeadRepository(t)
	for _, row := range []struct {
		name  string
		rule  string
		taken bool
		// want is the base commits the head's reading holds the verdicts of once the resume has
		// written the repository's git file, and merged those it had to merge for them.
		want, merged []int
	}{
		{
			name: "a record that names no rule is read again, though its verdicts stand at a head a read names",
			want: []int{1, 2, 3}, merged: []int{2, 3},
		},
		{
			name: "a record that names this collection's own rule is taken as it stands",
			rule: "read-heads", taken: true, want: []int{1},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			var said strings.Builder
			reads := []mergeStateRead{{repo: "acme/repo-1", number: 10, headSHA: heads[1], at: headMoment(t, "12:30")}}
			c := &collection{out: t.TempDir(), cfg: Config{Resume: true, Stderr: &said},
				guard: &gitGuard{limit: DefaultMemoryCap},
				files: map[string]string{}, verdicts: map[commitPair]mergeVerdict{},
				lines: lineFacts{reads: reads}}
			record := rawPath(CollectGitDir, "acme__repo-1.jsonl")
			var block []byte
			for _, line := range cutRecord(t, bases, heads[1], row.rule) {
				block = append(append(block, line...), '\n')
			}
			if err := c.keepRecord(record, block); err != nil {
				t.Fatal(err)
			}
			merges := make([]raw.RawMerge, 0, len(bases)-1)
			for i, when := range []string{"11:00", "13:00", "15:00"} {
				merges = append(merges, raw.RawMerge{SHA: bases[i+1], At: headMoment(t, when), Branch: "main"})
			}
			r := &repoReads{name: "acme/repo-1", merges: merges, reads: reads,
				timelines: map[int][]raw.TimelineEvent{10: {
					{Kind: raw.EventCommitted, At: headMoment(t, "12:00"), Commit: heads[1]}}}}
			pulls := []prGit{{number: 10, base: "main", tip: bases[len(bases)-1],
				heads: []raw.GitHead{{SHA: heads[1], At: headMoment(t, "12:00"), From: raw.GitHeadCommit}}}}

			kept, err := c.takeGit(r, pulls)
			if err != nil {
				t.Fatalf("the record of the collection before this one: %v", err)
			}
			if took := kept.pulls[10]; took != row.taken {
				t.Errorf("the resume took the block of #10: %v, want %v (it wrote %q)", took, row.taken, said.String())
			}
			if said.Len() > 0 != !row.taken {
				t.Errorf("the resume said %q on its standard error, and the record is taken: %v", said.String(), row.taken)
			}
			held := slices.Collect(maps.Keys(c.verdicts))
			name := rawPath(raw.RawGitDir, raw.RepoDir(r.name)+".jsonl")
			lines := writeRepoGit(t, c, r, pulls, clone, kept)

			var got []string
			for _, verdict := range lines[heads[1]].Verdicts {
				got = append(got, shaName(verdict.Base, bases, heads))
			}
			var want []string
			for _, base := range row.want {
				want = append(want, shaName(bases[base], bases, heads))
			}
			if !slices.Equal(got, want) {
				t.Errorf("the reading of the head %s holds the verdicts %v; want %v",
					shaName(heads[1], bases, heads), got, want)
			}
			// The verdicts the record held are git's own, so the reading again merges only what
			// the memo did not already hold.
			var merged []string
			for pair := range c.verdicts {
				if !slices.Contains(held, pair) {
					merged = append(merged, shaName(pair.one, bases, heads)+"+"+shaName(pair.two, bases, heads))
				}
			}
			var wantMerged []string
			for _, base := range row.merged {
				wantMerged = append(wantMerged, shaName(bases[base], bases, heads)+"+"+shaName(heads[1], bases, heads))
			}
			slices.Sort(merged)
			if !slices.Equal(merged, wantMerged) {
				t.Errorf("the resume merged %v; want %v, and no merge the record's own verdicts hold", merged, wantMerged)
			}
			// Every block this collection writes names the rule it was written under, so the
			// resume after this one can tell them from another collector's.
			for _, line := range rawLines(t, c.out, filepath.FromSlash(name)) {
				if strings.Contains(line, `"kind":"done"`) && !strings.Contains(line, `"rule":"read-heads"`) {
					t.Errorf("the git file holds the block end %s, which names no rule", line)
				}
			}
		})
	}
}

// cutRecord is the blocks of a repository's git file that the collector of the replacement
// bound left: the commits' block of the chain's three commits after the merge base, and a pull
// request of one head, a head a read of a merge state names, whose verdicts stop at the first
// of them. Each block ends at a done line naming rule, and at one naming none where rule is "",
// as the blocks of a collector that named no rule end.
func cutRecord(t *testing.T, bases []string, head, rule string) []json.RawMessage {
	t.Helper()
	done := func(pr int) json.RawMessage {
		if rule == "" {
			return json.RawMessage(fmt.Sprintf(`{"kind":"done","pr":%d}`, pr))
		}
		return json.RawMessage(fmt.Sprintf(`{"kind":"done","pr":%d,"rule":%q}`, pr, rule))
	}
	lines := []any{
		raw.GitCommitFields{Kind: raw.GitCommitLine, SHA: bases[1], Paths: []string{"shared.txt"}},
		raw.GitCommitFields{Kind: raw.GitCommitLine, SHA: bases[2], Paths: []string{"shared.txt"}},
		raw.GitCommitFields{Kind: raw.GitCommitLine, SHA: bases[3], Paths: []string{"shared.txt"}},
	}
	out := make([]json.RawMessage, 0, len(lines)+6)
	for _, line := range lines {
		encoded, err := json.Marshal(line)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, encoded)
	}
	out = append(out, done(0))
	for _, line := range []any{
		raw.GitPullFields{Kind: raw.GitPullLine, PR: 10, Base: "main", BaseChanges: []time.Time{}, Heads: 1},
		raw.GitHeadFields{Kind: raw.GitHeadLine, PR: 10, SHA: head, At: headMoment(t, "12:00"), From: raw.GitHeadCommit},
		raw.GitReadingFields{Kind: raw.GitReadingLine, PR: 10, SHA: head, Tip: bases[3], MergeBase: bases[0],
			Paths: []string{"shared.txt"}, Verdicts: []raw.GitVerdict{{Base: bases[1], Conflict: true, PathCount: 1}}},
	} {
		encoded, err := json.Marshal(line)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, encoded)
	}
	return append(out, done(10))
}

// gitRecord is the blocks of a repository's git file that a collection of this collector's own
// rule kept: the commits' block of two base commits, and a pull request of two heads, each
// read against the base commits named, each block ending at a done line naming that rule.
func gitRecord(t *testing.T, read, unread []string, head1, head2, base2, base3 string) []json.RawMessage {
	t.Helper()
	reading := func(pr int, sha, tip, mergeBase string, bases []string) raw.GitReadingFields {
		line := raw.GitReadingFields{Kind: raw.GitReadingLine, PR: pr, SHA: sha, Tip: tip, MergeBase: mergeBase,
			Paths: []string{"a.go"}, Verdicts: []raw.GitVerdict{}}
		for _, base := range bases {
			line.Verdicts = append(line.Verdicts, raw.GitVerdict{Base: base, Conflict: true, PathCount: 1})
		}
		return line
	}
	lines := []any{
		raw.GitCommitFields{Kind: raw.GitCommitLine, SHA: base2, Paths: []string{"a.go"}},
		raw.GitCommitFields{Kind: raw.GitCommitLine, SHA: base3, Paths: []string{"a.go"}},
		raw.GitDoneFields{Kind: raw.GitDoneLine, Rule: raw.GitRuleReadHeads},
		raw.GitPullFields{Kind: raw.GitPullLine, PR: 10, Base: "main", BaseChanges: []time.Time{}, Heads: 2},
		raw.GitHeadFields{Kind: raw.GitHeadLine, PR: 10, SHA: head1, At: headMoment(t, "10:00"), From: raw.GitHeadCommit},
		raw.GitHeadFields{Kind: raw.GitHeadLine, PR: 10, SHA: head2, At: headMoment(t, "12:00"), From: raw.GitHeadCommit},
		reading(10, head1, base3, base2, read),
		reading(10, head2, base3, base2, unread),
		raw.GitDoneFields{Kind: raw.GitDoneLine, PR: 10, Rule: raw.GitRuleReadHeads},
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

// readHeadReads is the repository and its one pull request of three heads these rows read, with
// the reads of a merge state the window's log holds of it.
func readHeadReads(t *testing.T, bases, heads []string, reads []mergeStateRead) (*repoReads, []prGit) {
	t.Helper()
	merges := make([]raw.RawMerge, 0, len(bases)-1)
	for i, when := range []string{"11:00", "13:00", "15:00"} {
		merges = append(merges, raw.RawMerge{SHA: bases[i+1], At: headMoment(t, when), Branch: "main"})
	}
	var timeline []raw.TimelineEvent
	var file []raw.GitHead
	for place, clock := range []string{"10:00", "12:00", "14:00"} {
		timeline = append(timeline, raw.TimelineEvent{
			Kind: raw.EventCommitted, At: headMoment(t, clock), Commit: heads[place]})
		file = append(file, raw.GitHead{SHA: heads[place], At: headMoment(t, clock), From: raw.GitHeadCommit})
	}
	r := &repoReads{name: "acme/repo-1", merges: merges, reads: reads,
		timelines: map[int][]raw.TimelineEvent{10: timeline}}
	return r, []prGit{{number: 10, base: "main", tip: bases[len(bases)-1], heads: file}}
}

// headMoment is a moment of the fixtures' day, and the zero moment for "", which is what the
// window holds of a base commit the record gives no merge time of.
func headMoment(t *testing.T, clock string) time.Time {
	t.Helper()
	if clock == "" {
		return time.Time{}
	}
	return at(t, "2001-03-05T"+clock+":00Z")
}

// shaName is a commit as these failures name it: `b2` for a base commit of the fixture's chain,
// `h1` for a head of it.
func shaName(sha string, bases, heads []string) string {
	if at := slices.Index(bases, sha); at >= 0 {
		return fmt.Sprintf("b%d", at+1)
	}
	if at := slices.Index(heads, sha); at >= 0 {
		return fmt.Sprintf("h%d", at+1)
	}
	return sha
}

// writeRepoGit writes the repository's git file as a collection's git phase writes it, with the
// clone given and the blocks a resume kept, and answers the reading of each head it holds, by
// the head's commit.
func writeRepoGit(t *testing.T, c *collection, r *repoReads, pulls []prGit, clone string, kept *gitKept,
) map[string]raw.GitHead {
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
	_, err = c.writeGit(ctx, r, out, git, pulls, kept)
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

// readHeadRepository builds the repository these rows read: a base branch of four first-parent
// commits, each of the three after the first changing the file the heads change, and three heads
// off the first, each changing that file too. So every base commit after the merge base touches
// every head, and the reading of a head the collector merges holds a verdict of every one of
// them.
func readHeadRepository(t *testing.T) (clone string, bases, heads []string) {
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
