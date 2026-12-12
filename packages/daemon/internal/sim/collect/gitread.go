package collect

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// mergeDeferredDetail is what a missing input of a merge a collection that makes none left says
// (raw.GitMergeDeferred), of a head with a base commit of its chain and of a pair of heads
// alike: the window is built and run while those merges are made beside it, and the resume that
// makes them reads every line of this reason again.
const mergeDeferredDetail = "the collection was told to make no merge, and a resume of its directory makes this one"

// readGit reads, for each repository the window's inputs name, git's reading of each head of its
// pull requests against the base commits it meets and git's verdict of each pair of pull
// requests whose stretches from their first approval to their merge or close overlap and whose
// paths meet. Every command runs in a clone the caller gave, with no transport at all: a
// repository with no clone, and a head or base commit a clone does not hold, is an input the
// window lacks rather than a fetch.
//
// It first reads what the record this collection has written makes of the work the window
// holds, through the very reading the window's own reader takes: the issue each pull request
// is of and the end of each stretch of each issue's recorded work, which name the heads a run
// reads the merge state at (readHeads). Every file that reading rests on — the daemon's log,
// each issue's Dispatch events and each pull request — stands whole in the directory by now,
// of a collection that read them and of a resume that took them alike, and the reading holds
// nothing of them past its answer.
//
// A collection that keeps every saved answer (keepsAnswers) reads none of that again (keepGit).
func (c *collection) readGit(ctx context.Context) error {
	if c.keepsAnswers() {
		return c.keepGit()
	}
	work, err := raw.ReadWork(c.out, c.manifest())
	if err != nil {
		return err
	}
	c.work = work
	for _, repo := range c.repos {
		if err := c.readRepositoryGit(ctx, repo); err != nil {
			return err
		}
	}
	return nil
}

// keepGit is readGit of a collection that keeps every saved answer (keepsAnswers): it takes each
// repository's git file and pair verdicts the directory holds as they stand, git's verdicts
// those of the collection that finished, and runs no git command, reads no clone, makes no merge
// and takes no verdict of the collections beside it. A reading git failed to give, a merge a
// collection that made none or a smaller cap left, and a commit no clone held stand as that
// collection recorded them, whatever clone this one is given. Its preflight held the work ends
// those files were read for to the ones this collection's record gives (keepWorkEnds), so it
// reads no record of the work either. Each file is read once, a line at a time, for its sha256
// and the heads, verdicts and pairs this collection counts, and none of it is held: the git file
// of a busy repository is gigabytes. A repository the finished collection wrote no such file of
// stays as raw.json lists it.
func (c *collection) keepGit() error {
	for _, r := range c.repos {
		if err := c.keepFile(rawPath(raw.RawGitDir, raw.RepoDir(r.name)+".jsonl"), c.countGitLine); err != nil {
			return err
		}
		if err := c.keepFile(rawPath(raw.RawGitPairsDir, raw.RepoDir(r.name)+".jsonl"), c.countPairLine); err != nil {
			return err
		}
	}
	return nil
}

// keepFile takes the file name the collection before this one wrote, where the directory holds
// it whole, as this collection's own, holding none of it: it reads the file once, through its
// sha256, and hands each line to each where each is set, holding no more of the file than the
// line it hands and the reader's buffer. A file the directory does not hold is no file of it.
func (c *collection) keepFile(name string, each func(line []byte) error) error {
	if !c.takes(name) {
		return nil
	}
	file, err := os.Open(filepath.Join(c.in(), filepath.FromSlash(name)))
	if err != nil {
		return fmt.Errorf("collect: read %s of the collection before this one: %w", name, err)
	}
	defer file.Close()
	digest := sha256.New()
	from := io.TeeReader(file, digest)
	if each == nil {
		_, err = io.Copy(io.Discard, from)
	} else {
		err = eachLine(from, each)
	}
	if err != nil {
		return fmt.Errorf("collect: read %s of the collection before this one: %w", name, err)
	}
	return c.took(name, digest.Sum(nil))
}

// eachLine hands each a line at a time the lines of from that hold anything, without their line
// break, in as many reads of its buffer as a line takes, and stops at the first error each
// answers, naming the line. The line each is handed is the caller's no longer than the call.
func eachLine(from io.Reader, each func(line []byte) error) error {
	lines := bufio.NewReaderSize(from, rawFileBuffer)
	var long []byte
	for at := 1; ; at++ {
		line, err := lines.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			long = append(long[:0], line...)
			line, err = readLine(lines, long)
			long = line
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if held := bytes.TrimSuffix(line, newline); len(held) > 0 {
			if err := each(held); err != nil {
				return fmt.Errorf("line %d: %w", at, err)
			}
		}
		if err != nil {
			return nil
		}
	}
}

// countGitLine counts the heads and the verdicts one line of a repository's git file holds, and
// the conflicts among the verdicts, as this collection's own (takeGitLines), reading nothing
// else of the line.
func (c *collection) countGitLine(line []byte) error {
	var counted struct {
		Kind     string           `json:"kind"`
		Heads    int              `json:"heads"`
		Verdicts []raw.GitVerdict `json:"verdicts"`
	}
	if err := json.Unmarshal(line, &counted); err != nil {
		return err
	}
	switch counted.Kind {
	case raw.GitPullLine:
		c.counts.Heads += counted.Heads
	case raw.GitReadingLine:
		c.countVerdicts(counted.Verdicts)
	}
	return nil
}

// countPairLine counts the pair of heads one line of a repository's pair verdicts holds git's
// verdict of, a conflict or not, as this collection's own (reusePairs).
func (c *collection) countPairLine(line []byte) error {
	verdict, err := raw.ParsePairLine(line)
	if err != nil {
		return err
	}
	if verdict.Kind == raw.GitPairKind {
		c.countPair(verdict.Conflict)
	}
	return nil
}

// wanted is what the window needs of git that the clones given do not answer (GitWants): each
// repository whose pull requests the window names that no clone holds, each commit no clone
// holds, and, of a clone made without file contents, each merge the git phase will make in it.
// Where the caller asks what each git phase has left to make (Config.MergesLeft), the merges
// are named of every clone given, one holding its file contents and one made without them
// alike, and counted on standard error.
//
// The commits are the base commits of the window's merges and, of each pull request, its heads
// and the commit the phase reads its tip from (readTip), which it names with the pull request
// that commit is of where the window's base commits name it nowhere: an operator fetches each
// by its sha, and the collection that follows reads what rests on it.
//
// The merges are the phase's own: the repository is read as readRepositoryGit reads it, with
// every merge named rather than made (mergeListing), so no second reading of the rule can
// differ from it. A clone that holds its file contents needs no such reading: every merge of
// it reads objects it holds.
func (c *collection) wanted(ctx context.Context) ([]Want, error) {
	var wants []Want
	for _, repo := range c.repos {
		pulls, commits := c.gitNeeds(repo)
		if len(pulls) == 0 && len(commits) == 0 {
			continue
		}
		dir, holdsClone := c.gitDir(repo.name)
		if !holdsClone {
			// The repository itself is the first thing wanted of it: an operator clones what
			// the window names, and a list of clones made by hand leaves a repository out
			// without a word.
			wants = append(wants, Want{Repo: repo.name})
		}
		held := map[string]bool{}
		clone := c.clone(dir)
		if holdsClone {
			held = clone.present(ctx, askedCommits(commits, pulls))
		}
		for _, sha := range commits {
			if !held[sha] {
				wants = append(wants, Want{Repo: repo.name, SHA: sha})
			}
		}
		for _, pull := range pulls {
			// The commit the phase reads the pull request's tip from, which is no base commit of
			// the window: its first parent is the tip the heads are read against, and git reads
			// neither the tip nor anything resting on it until the fetch brings that commit in.
			if _, base := slices.BinarySearch(commits, pull.merge); pull.merge != "" && !base && !held[pull.merge] {
				wants = append(wants, Want{Repo: repo.name, SHA: pull.merge, PR: pull.number})
			}
			for _, head := range pull.heads {
				if !held[head.SHA] {
					wants = append(wants, Want{Repo: repo.name, SHA: head.SHA, PR: pull.number})
				}
			}
		}
		if !holdsClone {
			continue
		}
		// A clone holding its file contents needs the blobs of no merge fetched, so its merges
		// are named only where the caller asks what the phase has left to make.
		if !c.cfg.MergesLeft {
			partial, err := clone.partial(ctx)
			if err != nil {
				return nil, err
			}
			if !partial {
				continue
			}
		}
		merges, err := c.mergesWanted(ctx, repo)
		if err != nil {
			return nil, err
		}
		wants = append(wants, merges...)
	}
	return wants, nil
}

// mergesWanted is each merge the git phase of the repository will make, which a clone without
// file contents must fetch the blobs of first and which a caller asking what a stopped
// collection has left to merge counts: the phase itself, run with every merge named and none
// made, writing nothing at all (collection.listing, rawFile). A merge whose verdict this
// collection's memo holds — one the blocks of a resumed directory record, one its pair
// verdicts hold, or one a collection beside it merged (Config.VerdictsFrom) — is no merge the
// phase will make and no line of this, so what it names is what a resume of that directory
// merges and no more.
func (c *collection) mergesWanted(ctx context.Context, r *repoReads) ([]Want, error) {
	if c.in() == "" {
		return nil, fmt.Errorf("collect: the clone of %s holds no file contents, so the collection's merges in it "+
			"need their blobs fetched first, and which merges those are rests on the window's own reading of the "+
			"work the record holds: give --raw the raw directory of a collection of this window to read that from",
			r.name)
	}
	listing := &mergeListing{repo: r.name}
	c.listing = listing
	defer func() { c.listing = nil }()
	if err := c.readRepositoryGit(ctx, r); err != nil {
		return nil, err
	}
	if c.cfg.MergesLeft {
		fmt.Fprintf(c.stderr(), "collect: %s: %d merges left of its git phase: %d of a head with a base commit of "+
			"its chain, %d of a pair of heads\n", r.name, len(listing.wants), listing.heads,
			len(listing.wants)-listing.heads)
	}
	return listing.wants, nil
}

// mergeListing is the merges one repository's git phase would make, in the order the phase
// makes them, each once: what GitWants names of a clone made without file contents, and what
// it names of every clone given where the caller asks what each phase has left to make.
type mergeListing struct {
	repo  string
	wants []Want
	// heads is how many of the merges are of a head with a base commit of its chain, which the
	// phase makes before it merges the pairs of heads; ofPairs says it has reached those pairs
	// (readPairs). The summary of the merges left counts the two apart.
	heads   int
	ofPairs bool
}

// add names one merge the phase would make.
func (l *mergeListing) add(pair commitPair) {
	l.wants = append(l.wants, Want{Repo: l.repo, SHA: pair.one, With: pair.two})
	if !l.ofPairs {
		l.heads++
	}
}

// askedCommits is every commit of a repository a collection asks its clone for, sorted and
// each one once: the base branch's commits the window names, every head of its pull requests
// and the commit the tip of each is read from (readTip).
func askedCommits(commits []string, pulls []prGit) []string {
	asked := slices.Clone(commits)
	for _, pull := range pulls {
		if pull.merge != "" {
			asked = append(asked, pull.merge)
		}
		for _, head := range pull.heads {
			asked = append(asked, head.SHA)
		}
	}
	slices.Sort(asked)
	return slices.Compact(asked)
}

// gitDir is the clone of the repository the caller gave: the one named by the name GitHub gives
// the repository, else one named by a name it was renamed from, which is the same repository.
func (c *collection) gitDir(name string) (string, bool) {
	if dir, held := c.cfg.GitDirs[name]; held {
		return dir, true
	}
	for _, from := range sortedKeys(c.renames) {
		if c.renames[from] != name {
			continue
		}
		if dir, held := c.cfg.GitDirs[from]; held {
			return dir, true
		}
	}
	return "", false
}

// clone is the clone in dir, read under the collection's memory guard and told to its seam.
func (c *collection) clone(dir string) *gitClone {
	return &gitClone{dir: dir, guard: c.guard, onGit: c.cfg.OnGit}
}

// gitNeeds is the repository's pull requests as the git phase reads them, in ascending order,
// and every base commit their readings rest on: each first-parent commit of the window's merges,
// whose paths the verdicts are chosen by. The tip of a pull request the window's merges hold the
// merge of is that merge's first parent, which git reads from the clone (readTip); so is the tip
// of one whose base branch those merges name no commit of at all, a branch GitHub no longer
// holds and answered no commit of, whose heads have the commit GitHub records the pull request
// merged as to be read against and nothing else. Every other pull request is read against the
// branch's last commit of the window.
func (c *collection) gitNeeds(r *repoReads) ([]prGit, []string) {
	tip := map[string]string{}
	for _, merge := range r.merges {
		tip[merge.Branch] = merge.SHA
	}
	merged := map[string]bool{}
	for _, merge := range r.merges {
		merged[merge.SHA] = true
	}
	// The reads are grouped once, in their own order: a repository's reads are of every pull
	// request of it, and a walk of them for each would read them all again.
	reads := map[int][]headRead{}
	for _, read := range r.reads {
		for _, sha := range []string{read.headSHA, read.recordedHead} {
			if raw.IsCommitSHA(sha) {
				reads[read.number] = append(reads[read.number], headRead{sha: sha, at: read.at})
			}
		}
	}
	pulls := make([]prGit, 0, len(r.numbers))
	for _, number := range r.numbers {
		pull := r.pulls[number]
		git := prGit{number: number, base: pull.BaseRef, heads: selectHeads(r.timelines[number], reads[number], c.reach, c.end)}
		if pull.MergeCommit != "" && (merged[pull.MergeCommit] || tip[pull.BaseRef] == "") {
			git.merge = pull.MergeCommit
		} else {
			git.tip = tip[pull.BaseRef]
		}
		for _, event := range r.timelines[number] {
			if event.Kind == raw.EventBaseChanged && !event.At.IsZero() {
				git.baseChanges = append(git.baseChanges, event.At.UTC())
			}
		}
		slices.SortFunc(git.baseChanges, func(a, b time.Time) int { return a.Compare(b) })
		git.from, git.to, git.stretchHead = stretchOf(pull, r.timelines[number], git.heads, c.end)
		pulls = append(pulls, git)
	}
	commits := make([]string, 0, len(r.merges))
	for _, merge := range r.merges {
		commits = append(commits, merge.SHA)
	}
	slices.Sort(commits)
	return pulls, slices.Compact(commits)
}

// stretchOf is the pull request's stretch from its first approval to its merge or close, and the
// head standing at that approval: the stretch of R2's conflict between two pull requests. A pull
// request no review of the window's inputs approved has none, and one still open runs to the end
// of the inputs' reach.
func stretchOf(pull raw.PullRequest, timeline []raw.TimelineEvent, heads []raw.GitHead, end time.Time) (time.Time, time.Time, string) {
	var approved time.Time
	for _, event := range timeline {
		if event.Kind == raw.EventReviewed && event.State == "approved" && !event.At.IsZero() {
			if approved.IsZero() || event.At.Before(approved) {
				approved = event.At.UTC()
			}
		}
	}
	if approved.IsZero() || len(heads) == 0 {
		return time.Time{}, time.Time{}, ""
	}
	to := end
	switch {
	case !pull.Merged.IsZero():
		to = pull.Merged.UTC()
	case !pull.Closed.IsZero():
		to = pull.Closed.UTC()
	}
	if !to.After(approved) {
		to = approved.Add(time.Second)
	}
	head := heads[0].SHA
	for _, candidate := range heads {
		if !candidate.At.After(approved) {
			head = candidate.SHA
		}
	}
	return approved, to, head
}

// readRepositoryGit writes the repository's git file and its pairs file: the paths of each base
// commit, each pull request's heads with git's reading of them, and the verdict of each pair of
// pull requests whose stretches and paths meet. A resume whose directory holds the repository's
// git file merges nothing of it again: the file holds every reading the pairs rest on. One that
// holds the blocks of a git phase a stop cut writes those blocks first and carries on from the
// pull request after them (takeGit).
func (c *collection) readRepositoryGit(ctx context.Context, r *repoReads) error {
	pulls, commits := c.gitNeeds(r)
	if len(pulls) == 0 && len(commits) == 0 {
		return nil
	}
	// The verdicts of this repository the collections beside this one have merged, which this
	// one takes in place of merging them again, and the record it appends its own to.
	c.shareVerdicts(r.name)
	git := &cloneReads{holds: map[string]bool{}}
	if dir, holdsClone := c.gitDir(r.name); holdsClone {
		git.clone = c.clone(dir)
	}
	reads := c.readHeads(r, pulls)
	reused, err := c.reuseGit(ctx, r, git, pulls, reads)
	if err != nil || reused {
		return err
	}
	kept, err := c.takeGit(ctx, r, git, pulls, reads)
	if err != nil {
		return err
	}
	git.ask(ctx, askedCommits(commits, pulls))
	// The collection that kept the blocks asked the clone about the tip each names, and those
	// blocks hold what it answered.
	for sha, holds := range kept.tips {
		if _, asked := git.holds[sha]; !asked {
			git.holds[sha] = holds
		}
	}
	// The lines go into the file as they are made, so that no whole file of a repository's
	// git readings stands in memory.
	out, err := c.open(rawPath(raw.RawGitDir, raw.RepoDir(r.name)+".jsonl"), rawFileBuffer)
	if err != nil {
		return err
	}
	headPaths, err := c.writeGit(ctx, r, out, git, pulls, kept, reads)
	if err := out.close(err); err != nil {
		return err
	}
	return c.readPairs(ctx, r, git.clone, pulls, headPaths)
}

// cloneReads is the clone of one repository as the git phase reads it: the clone, nil where
// the caller gave none, and whether it holds each commit the phase asked it about, so that none
// is asked for twice (readTip).
type cloneReads struct {
	clone *gitClone
	holds map[string]bool
}

// given says whether the caller gave a clone of the repository at all.
func (g *cloneReads) given() bool { return g.clone != nil }

// ask has the clone answer which of shas it holds, in one batch of its own, and keeps the
// answers; a commit it has answered for already is asked about no more, and with no clone given
// it holds none of them. The resume asks it first for the commits the blocks of the collection
// before this one name as ones no clone held, so the phase that follows asks for none of those
// again (holdsUnreachable).
func (g *cloneReads) ask(ctx context.Context, shas []string) {
	if !g.given() {
		return
	}
	var ask []string
	for _, sha := range shas {
		if _, asked := g.holds[sha]; !asked {
			ask = append(ask, sha)
		}
	}
	if len(ask) == 0 {
		return
	}
	holds := g.clone.present(ctx, ask)
	for _, sha := range ask {
		g.holds[sha] = holds[sha]
	}
}

// writeGit writes the repository's git file into out: the paths of each base commit, then each
// pull request's heads with git's reading of them and what git did not give. It answers the
// paths of each head git read, which the pairs are chosen by.
//
// A head a read of a merge state names is read against every commit of its chain that touches
// it, up to the tip of the base branch, and under a cap on each head's merges against those
// cappedBases chooses; every other head gets its reading with no verdict at all and no merge of
// its own (readHeads).
//
// The blocks kept are written first and read no more: the commits' block they hold, and each
// pull request's. Every other block goes into the file and into the repository's git record once
// it is whole, so a stop loses at most the one block it cut and a resume of the directory carries
// on from the pull request after the last block kept.
func (c *collection) writeGit(ctx context.Context, r *repoReads, out *rawFile, git *cloneReads,
	pulls []prGit, kept *gitKept, reads map[headKey][]time.Time,
) (map[string][]string, error) {
	noClone := fmt.Sprintf("no clone of %s was given, so git read nothing of it", r.name)
	paths, headPaths := kept.paths, kept.headPaths
	// The moment each base commit merged into each branch, which a cap chooses the bases of a
	// head by (cappedBases), read once a branch.
	mergedOn := map[string]map[string]time.Time{}
	record := rawPath(collectGitDir, raw.RepoDir(r.name)+".jsonl")
	var block []byte
	add := func(value any) error {
		line, err := json.Marshal(value)
		if err != nil {
			return fmt.Errorf("collect: encode a git line of %s: %w", r.name, err)
		}
		block = append(append(block, line...), '\n')
		return nil
	}
	keep := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := out.write(block); err != nil {
			return err
		}
		if err := c.keepRecord(record, block); err != nil {
			return err
		}
		block = block[:0]
		return nil
	}
	held, err := c.writeKept(record, out, kept)
	if err != nil {
		return nil, err
	}
	if held != nil {
		defer held.Close()
	}

	if !kept.commits {
		if err := c.writeCommits(ctx, r, git, add, paths, noClone); err != nil {
			return nil, err
		}
		if err := keep(); err != nil {
			return nil, err
		}
	}

	// Each pull request's block: its heads, git's reading of each, and what git did not give.
	for i := range pulls {
		pull := &pulls[i]
		if later, found := kept.later[pull.number]; found {
			// A block the record held after one this collection reads again: it goes into the
			// file at its place in this collection's order, and into the record again. held
			// still reads the original record, which writeKept replaced before this one grew.
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if c.out != "" {
				from := io.NewSectionReader(held, later.at, later.size)
				if err := appendRecord(c.out, record, io.TeeReader(from, rawFileWriter{out})); err != nil {
					return nil, err
				}
			}
			continue
		}
		if kept.pulls[pull.number] {
			continue
		}
		if err := add(raw.GitPullFields{Kind: raw.GitPullLine, PR: pull.number, Merge: pull.merge, Base: pull.base,
			BaseChanges: orEmpty(pull.baseChanges), Heads: len(pull.heads)}); err != nil {
			return nil, err
		}
		for _, head := range pull.heads {
			if err := add(raw.GitHeadFields{Kind: raw.GitHeadLine, PR: pull.number, SHA: head.SHA, At: head.At, From: head.From}); err != nil {
				return nil, err
			}
		}
		if err := c.readTip(ctx, git, pull); err != nil {
			return nil, err
		}
		merged, read := mergedOn[pull.base]
		if c.mergeCap > 0 && !read {
			merged = mergedAt(r.merges, pull.base)
			mergedOn[pull.base] = merged
		}
		for _, head := range pull.heads {
			if !git.holds[head.SHA] {
				detail := noClone
				if git.given() {
					detail = "the clone does not hold the head, and a collection asks the remote for nothing"
				}
				if err := add(raw.GitMissingFields{Kind: raw.GitMissingLine, PR: pull.number, Head: head.SHA,
					Reason: raw.GitHeadUnreachable, Detail: detail}); err != nil {
					return nil, err
				}
				continue
			}
			if pull.tip == "" || !git.holds[pull.tip] {
				detail := noClone
				if git.given() {
					detail = "the clone does not hold the tip the head's verdicts run to"
				}
				if err := add(raw.GitMissingFields{Kind: raw.GitMissingLine, PR: pull.number, Head: head.SHA, Base: pull.tip,
					Reason: raw.GitBaseUnreachable, Detail: detail}); err != nil {
					return nil, err
				}
				continue
			}
			reading, missing, err := c.readHead(ctx, git.clone, pull, head, reads[headKey{pull: pull.number, sha: head.SHA}],
				paths, merged)
			if err != nil {
				return nil, err
			}
			if reading != nil {
				headPaths[head.SHA] = reading.Paths
				if err := add(raw.GitReadingFields{Kind: raw.GitReadingLine, PR: pull.number, SHA: reading.SHA, Tip: reading.Tip,
					MergeBase: reading.MergeBase, Paths: reading.Paths,
					Verdicts: orEmpty(reading.Verdicts)}); err != nil {
					return nil, err
				}
				c.countVerdicts(reading.Verdicts)
			}
			for _, line := range missing {
				if err := add(line); err != nil {
					return nil, err
				}
			}
		}
		c.counts.Heads += len(pull.heads)
		if err := add(raw.GitDoneFields{Kind: raw.GitDoneLine, PR: pull.number, Rule: raw.GitRuleReadHeads,
			Clone: git.given()}); err != nil {
			return nil, err
		}
		if err := keep(); err != nil {
			return nil, err
		}
	}
	return headPaths, nil
}

// writeCommits adds the commits' block of the repository's git file: the paths each base commit
// of the window's merges changes against its first parent, which the verdicts of the heads are
// chosen by, and the commits the clone does not hold or git could not read. The paths of a
// commit the walks of two branches share are read once: the file holds the commit under each
// branch all the same, from that one reading.
func (c *collection) writeCommits(ctx context.Context, r *repoReads, git *cloneReads,
	add func(any) error, paths map[string][]string, noClone string,
) error {
	read := map[string]gitRun{}
	for _, merge := range r.merges {
		switch {
		case !git.holds[merge.SHA]:
			detail := noClone
			if git.given() {
				detail = "the clone does not hold the commit, and a collection asks the remote for nothing"
			}
			if err := add(raw.GitMissingFields{Kind: raw.GitMissingLine, Reason: raw.GitBaseUnreachable,
				Base: merge.SHA, Detail: detail}); err != nil {
				return err
			}
		default:
			run, done := read[merge.SHA]
			if !done {
				run = git.clone.read(ctx, nil, "diff-tree", "-r", "--no-commit-id", "--name-only", "-z", "--root", merge.SHA)
				read[merge.SHA] = run
			}
			changed, gave := gitPaths(run)
			if !gave {
				if err := add(missingLine(0, "", merge.SHA, raw.GitError, run, "git diff-tree of the base commit")); err != nil {
					return err
				}
				continue
			}
			paths[merge.SHA] = changed
			if err := add(raw.GitCommitFields{Kind: raw.GitCommitLine, SHA: merge.SHA, Paths: changed}); err != nil {
				return err
			}
		}
	}
	return add(raw.GitDoneFields{Kind: raw.GitDoneLine, Rule: raw.GitRuleReadHeads, Clone: git.given()})
}

// reuseGit takes the repository's git file where a resume's directory holds it: the readings it
// holds are the ones git gave, so the heads, the verdicts and the conflicts it counts are those
// readings', and the paths of each head are what the pair verdicts are chosen by. The pairs file
// is taken with it where the directory holds that too; a directory that holds the git file alone
// stopped between the two, and the pairs are merged (reusePairs). It says whether it took the
// git file.
//
// A file this collection does not take is taken for none of it: the repository is read again,
// which it says on its standard error, and git's verdict of each merge the file records stands,
// so that reading costs no merge the file already holds. Such a file is one whose blocks name
// another rule than this collection's, which a collector that merged every head wrote; one a
// collection with no clone of the repository wrote where this collection was given one
// (readsGitAgain); one holding a merge this collection makes (makesAgain), a reading git failed
// to give, one a collection that made no merge left or one a smaller cap than this collection's
// left; and one naming a commit as one no clone held that the clone given holds now, which an
// operator fetched by its sha since (holdsUnreachable).
func (c *collection) reuseGit(ctx context.Context, r *repoReads, git *cloneReads, pulls []prGit,
	reads map[headKey][]time.Time,
) (bool, error) {
	name := rawPath(raw.RawGitDir, raw.RepoDir(r.name)+".jsonl")
	read, digest, held, err := c.heldGit(name)
	if err != nil || !held {
		return false, err
	}
	if read.refusal != "" {
		return false, fmt.Errorf("collect: the git file of %s of the collection before this one holds no whole block "+
			"past its byte %d: %s", r.name, read.whole, read.refusal)
	}
	blocks := read.blocks
	why := readsGitAgain(blocks, pulls, reads, git.given())
	if again := c.blockMergesToMake(blocks); why == "" && again > 0 {
		why = fmt.Sprintf("%d of its inputs are merges this collection makes and no facts of the window: a reading "+
			"git failed to give (%s) is a failure of the collection that wrote it, and a merge a collection that "+
			"made none left (%s), or one a smaller cap than this collection's left (%s), is one this collection "+
			"makes", again, raw.GitError, raw.GitMergeDeferred, raw.GitMergeCapped)
	}
	if why == "" {
		if now := c.holdsUnreachable(ctx, git, gitBlockUnreachable(blocks, pullMerges(pulls))); len(now) > 0 {
			why = fmt.Sprintf("the clone holds %d of the commits it names as ones no clone held, %s among them, "+
				"which git can read now", len(now), now[0])
		}
	}
	if why != "" {
		fmt.Fprintf(c.stderr(), "collect: the git file of %s is read again whole (%s); git's verdict of each merge it "+
			"records stands, so those merges are made no more.\n", r.name, why)
		for _, block := range blocks {
			c.takeVerdictLines(block.lines)
		}
		// The pair verdicts rest on that file's readings and are read again with it; the merges
		// they hold are git's own all the same, and the pairs of a busy repository are hours of
		// them.
		return false, c.takePairVerdicts(r)
	}
	if err := c.took(name, digest); err != nil {
		return false, err
	}
	kept := newGitKept()
	for _, block := range blocks {
		c.takeGitLines(block.lines, kept)
	}
	return true, c.reusePairs(ctx, r, git, pulls, kept)
}

// takePairVerdicts puts git's verdict of each pair of heads the repository's pair verdicts hold
// into this collection's memo, where the resume's directory holds that file and the git file
// its pairs rest on is read again (takePairVerdictLines). The file itself is not taken: the
// pairs this collection asks for are chosen by the readings it is about to make.
func (c *collection) takePairVerdicts(r *repoReads) error {
	content, held, err := c.held(rawPath(raw.RawGitPairsDir, raw.RepoDir(r.name)+".jsonl"))
	if err != nil || !held {
		return err
	}
	_, verdicts := pairLines(content)
	c.takePairVerdictLines(verdicts)
	return nil
}

// takePairVerdictLines puts git's verdict of each pair of heads the lines hold into this
// collection's memo, so that no pair they hold is merged again: git's verdict of a pair of
// commits rests on those two commits alone, so a verdict another reading of the repository made
// is the one this collection would make (verdicts.go's reading). A line holding no verdict, of
// a pair git failed to give or one a bound left, puts none.
func (c *collection) takePairVerdictLines(verdicts []raw.PairVerdictLine) {
	for _, verdict := range verdicts {
		if verdict.Kind == raw.GitPairKind {
			c.verdicts[commitPair{one: verdict.Head1, two: verdict.Head2}] =
				mergeVerdict{conflict: verdict.Conflict, paths: verdict.PathCount}
		}
	}
}

// countPair counts one pair of heads whose verdict git gave, a conflict or not, among the pairs
// this collection merged.
func (c *collection) countPair(conflict bool) {
	c.counts.Pairs++
	if conflict {
		c.counts.PairConflicts++
	}
}

// countVerdicts counts git's verdicts of one head with the base commits of its chain, and the
// conflicts among them, among those this collection merged.
func (c *collection) countVerdicts(verdicts []raw.GitVerdict) {
	c.counts.Verdicts += len(verdicts)
	for _, verdict := range verdicts {
		if verdict.Conflict {
			c.counts.Conflicts++
		}
	}
}

// reusePairs takes the repository's pair verdicts where the resume's directory holds them: the
// verdicts are git's own, and this collection counts them as its own. A directory that holds
// none of them is one whose collection stopped between the git file and the pairs, and the
// pairs are merged.
//
// A file holding a pair git failed to give a verdict of is taken up to the first of them, which
// goes into the record this collection carries the repository on from, and every pair from
// there is read again, which it says on its standard error: such a verdict is a failure of the
// collection that wrote it and no fact of the window. Every verdict the file holds goes into the
// memo first, those after the cut among them, so only the pairs git failed to give are merged:
// a directory whose collection finished holds no other record of them. With no clone of the
// repository given, the file is taken as it stands: this collection can make no merge of it at
// all.
func (c *collection) reusePairs(ctx context.Context, r *repoReads, git *cloneReads, pulls []prGit,
	kept *gitKept,
) error {
	name := rawPath(raw.RawGitPairsDir, raw.RepoDir(r.name)+".jsonl")
	content, held, err := c.held(name)
	if err != nil {
		return err
	}
	if held {
		whole, verdicts := pairLines(content)
		if len(whole) < len(content) {
			return fmt.Errorf("collect: the pair verdicts of %s of the collection before this one hold no whole "+
				"verdict past their byte %d", r.name, len(whole))
		}
		again := c.pairMergesToMake(verdicts)
		if again == 0 || !git.given() {
			for _, verdict := range verdicts {
				if verdict.Kind == raw.GitPairKind {
					c.countPair(verdict.Conflict)
				}
			}
			digest := sha256.Sum256(content)
			return c.took(name, digest[:])
		}
		fmt.Fprintf(c.stderr(), "collect: %d of the pair verdicts of %s are merges this collection makes (%s or %s) "+
			"and no facts of the window, so the file is read again from the first of them; git's verdict of every "+
			"pair before it stands.\n", again, r.name, raw.GitError, raw.GitMergeDeferred)
		// The verdicts before the first merge this collection makes go into the record it
		// carries the repository on from, cut back to them where the directory holds one
		// already: a stop between the pairs file and the manifest leaves the two alike. Every
		// verdict of the file goes into the memo first: the record keeps those before the cut
		// alone, and a collection that finished took its record of merged verdicts with it.
		c.takePairVerdictLines(verdicts)
		_, cut := c.pairsBeforeAMergeToMake(whole, verdicts)
		if err := c.cutRecord(rawPath(collectGitPairsDir, raw.RepoDir(r.name)+".jsonl"), whole[:cut]); err != nil {
			return err
		}
	}
	return c.readPairs(ctx, r, git.clone, pulls, kept.headPaths)
}

// readsGitAgain says why this collection reads the blocks of a repository's git file, or of the
// record a resume carries that repository on from, again whole rather than taking them, "" where
// it takes them: blocks no collection of this configuration writes (fitsPulls), and blocks a
// collection with no clone of the repository wrote where this collection was given one, whose
// every head and base commit is an input the window lacks and which git can read now. reads is
// each head a run reads the merge state at (readHeads).
func readsGitAgain(blocks []gitBlock, pulls []prGit, reads map[headKey][]time.Time, holdsClone bool) string {
	if why := fitsPulls(blocks, pulls, reads); why != "" {
		return why
	}
	if holdsClone && !gitHadClone(blocks) {
		return "the collection that wrote them was given no clone of the repository, so git read nothing of it, and " +
			"this collection was given one"
	}
	return ""
}

// gitHadClone says whether the collection that wrote the blocks was given a clone of the
// repository: the clone each done line names since the format gained that member, and, for
// blocks of a collector that wrote none, whether git read anything of the repository at all. A
// collection with no clone writes no commit and no reading, and every head and base commit of
// it is an input the window lacks.
func gitHadClone(blocks []gitBlock) bool {
	lacking := false
	for _, block := range blocks {
		for _, line := range block.lines {
			switch line.Kind {
			case raw.GitCommitLine, raw.GitReadingLine:
				return true
			case raw.GitDoneLine:
				if line.Clone {
					return true
				}
			case raw.GitMissingLine:
				lacking = lacking || line.Missing.Reason == raw.GitHeadUnreachable ||
					line.Missing.Reason == raw.GitBaseUnreachable
			}
		}
	}
	return !lacking
}

// makesAgain says whether a missing input of this reason is a merge this collection makes
// rather than a fact of the window that stands: one git failed to give (raw.GitError), which is
// a failure of the collection that met it and no fact of the window; one a collection that made
// no merge left (raw.GitMergeDeferred), which this collection makes where it makes merges at
// all; and one past a cap of capped merges on each head (raw.GitMergeCapped), which this
// collection makes where it makes more of each head's merges than that, every one of them or a
// larger cap: a merge past a cap is past every smaller one too (cappedBases), so a resume under
// the same cap or a smaller one reads none of those again. Every other reason is a fact of the
// clone or a bound the collection states, and stands. capped is the cap the input names, 0 for
// an input of another reason, and of every pair of heads, which no cap bounds.
func (c *collection) makesAgain(reason string, capped int) bool {
	switch reason {
	case raw.GitError:
		return true
	case raw.GitMergeDeferred:
		return !c.defersMerges()
	case raw.GitMergeCapped:
		return !c.defersMerges() && (c.mergeCap == 0 || c.mergeCap > capped)
	default:
		return false
	}
}

// mergesToMake is how many inputs of the lines are merges this collection makes rather than
// facts that stand (makesAgain), each of which a resume reads the block of again.
func (c *collection) mergesToMake(lines []raw.GitLine) int {
	again := 0
	for _, line := range lines {
		if line.Kind == raw.GitMissingLine && c.makesAgain(line.Missing.Reason, line.Missing.Cap) {
			again++
		}
	}
	return again
}

// blockMergesToMake is how many inputs of the blocks are merges this collection makes.
func (c *collection) blockMergesToMake(blocks []gitBlock) int {
	again := 0
	for _, block := range blocks {
		again += c.mergesToMake(block.lines)
	}
	return again
}

// gitUnreachable is each commit the lines name as one no clone held, sorted and each once: the
// head of a head-unreachable line, the base commit of a base-unreachable one and, where such a
// line names no base commit, the commit the tip its head's verdicts would have run to is read
// from, whose first parent that tip is (readTip). That commit is the one this collection reads
// the pull request's tip from (merges), and the one the lines' own pull line names where this
// collection reads it from none: what the collection that wrote the lines named is a fact of
// its reading and not of this one's. Most of the commits a recorded window needs and the clones
// lacked are heads a force push replaced, which refs/pull/<n>/head no longer names and an
// operator fetches by their sha, so the clone given a collection after that fetch holds them
// and git can read what rests on them.
func gitUnreachable(lines []raw.GitLine, merges map[int]string) []string {
	var wanted []string
	merge := ""
	for _, line := range lines {
		if line.Kind == raw.GitPullLine {
			// The one pull line of a block, which every missing line of it is of.
			merge = cmp.Or(merges[line.PR], line.Pull.Merge)
		}
		if line.Kind != raw.GitMissingLine {
			continue
		}
		switch line.Missing.Reason {
		case raw.GitHeadUnreachable:
			wanted = append(wanted, line.Missing.Head)
		case raw.GitBaseUnreachable:
			wanted = append(wanted, cmp.Or(line.Missing.Base, merge))
		}
	}
	slices.Sort(wanted)
	// A line of a pull request that merged into no commit of the window names no commit at all,
	// and no fetch answers it.
	return slices.DeleteFunc(slices.Compact(wanted), func(sha string) bool { return sha == "" })
}

// pullMerges is the commit this collection reads the tip of each pull request from, by that
// pull request, and no member for one it reads a tip from no commit at all (prGit.merge).
func pullMerges(pulls []prGit) map[int]string {
	merges := make(map[int]string, len(pulls))
	for _, pull := range pulls {
		if pull.merge != "" {
			merges[pull.number] = pull.merge
		}
	}
	return merges
}

// gitBlockUnreachable is each commit the blocks name as one no clone held.
func gitBlockUnreachable(blocks []gitBlock, merges map[int]string) []string {
	var wanted []string
	for _, block := range blocks {
		wanted = append(wanted, gitUnreachable(block.lines, merges)...)
	}
	slices.Sort(wanted)
	return slices.Compact(wanted)
}

// holdsUnreachable is each commit of shas the clone given holds now, in order: a commit a
// collection before this one could not read that an operator has fetched into the clone since,
// which this collection reads rather than leaving to the model. The clone answers for them all
// in one batch of its own, and the phase that follows asks it for none of them again
// (cloneReads.ask).
func (c *collection) holdsUnreachable(ctx context.Context, git *cloneReads, shas []string) []string {
	git.ask(ctx, shas)
	var held []string
	for _, sha := range shas {
		if git.holds[sha] {
			held = append(held, sha)
		}
	}
	return held
}

// gitKept is what the blocks of a repository's git record carry (collectGitDir): the byte spans
// of the blocks that stand at its start, which this collection copies into the git file before
// it carries on, and of each block the record held after one this collection reads again, by
// its pull request, which it copies at its place in its own order. cut says the record holds
// bytes past its kept prefix, which writeKept cuts away before new blocks are appended.
// It also holds whether they include the commits' block, which pull requests' blocks they
// include, the paths of each base commit and head, and whether the clone holds each tip they
// name, which readTip asks the clone for no more.
type gitKept struct {
	bytes     []fileSpan
	later     map[int]fileSpan
	cut       bool
	commits   bool
	pulls     map[int]bool
	paths     map[string][]string
	headPaths map[string][]string
	tips      map[string]bool
}

// newGitKept is the empty gitKept of a repository no collection before this one read a block of.
func newGitKept() *gitKept {
	return &gitKept{
		later: map[int]fileSpan{}, pulls: map[int]bool{}, paths: map[string][]string{},
		headPaths: map[string][]string{}, tips: map[string]bool{},
	}
}

// prefix is how many bytes of the record stand at its start.
func (k *gitKept) prefix() int64 {
	if len(k.bytes) == 0 {
		return 0
	}
	last := k.bytes[len(k.bytes)-1]
	return last.at + last.size
}

// rawFileWriter puts a reader's bytes through the same write and digest as a new git block.
type rawFileWriter struct{ file *rawFile }

func (w rawFileWriter) Write(p []byte) (int, error) {
	if err := w.file.write(p); err != nil {
		return 0, err
	}
	return len(p), nil
}

// writeKept copies the record's kept prefix into the git file, then cuts the record back to it.
// When later blocks must still be read, the cut replaces the record by a new file; the returned
// handle reads the original bytes until writeGit closes it. No record bytes are kept in memory.
// A command that writes no directory (GitWants) copies and cuts nothing.
func (c *collection) writeKept(name string, out *rawFile, kept *gitKept) (*os.File, error) {
	if c.out == "" || kept.prefix() == 0 && !kept.cut {
		return nil, nil
	}
	file, err := os.Open(filepath.Join(c.out, filepath.FromSlash(name)))
	if err != nil {
		return nil, fmt.Errorf("collect: read %s of the collection before this one: %w", name, err)
	}
	prefix := io.NewSectionReader(file, 0, kept.prefix())
	if kept.cut {
		err = writeWhole(c.out, name, io.TeeReader(prefix, rawFileWriter{out}))
	} else {
		_, err = io.Copy(rawFileWriter{out}, prefix)
	}
	if err != nil || len(kept.later) == 0 {
		closed := file.Close()
		if err == nil {
			err = closed
		}
		return nil, err
	}
	return file, nil
}

// takeVerdictLines puts git's verdict of each merge the lines record into this collection's
// memo, so that no merge they record is made again. The verdicts of a record whose blocks this
// collection does not write are taken too: git's verdict of a pair of commits rests on those
// two commits alone, so a verdict another reading of the repository made is the one this
// collection would make (verdicts.go's reading).
func (c *collection) takeVerdictLines(lines []raw.GitLine) {
	for _, line := range lines {
		if line.Kind != raw.GitReadingLine {
			continue
		}
		for _, verdict := range line.Head.Verdicts {
			c.verdicts[commitPair{one: verdict.Base, two: line.Head.SHA}] =
				mergeVerdict{conflict: verdict.Conflict, paths: verdict.PathCount}
		}
	}
}

// takeGitLines is what a repository's git lines carry that this collection takes rather than
// reads again, into kept: the paths of each base commit and of each head git read; the tips the
// clone was asked about; git's verdict of each merge they record, which this collection makes no
// more; and the heads, the verdicts and the conflicts they count, which it counts as its own.
func (c *collection) takeGitLines(lines []raw.GitLine, kept *gitKept) {
	c.takeVerdictLines(lines)
	for _, line := range lines {
		switch line.Kind {
		case raw.GitCommitLine:
			kept.paths[line.Commit.SHA] = line.Commit.Paths
		case raw.GitPullLine:
			c.counts.Heads += line.Heads
		case raw.GitReadingLine:
			kept.headPaths[line.Head.SHA] = line.Head.Paths
			kept.tips[line.Head.Tip] = true
			c.countVerdicts(line.Head.Verdicts)
		case raw.GitMissingLine:
			// The tip a head's verdicts would have run to, which the clone does not hold.
			missing := line.Missing
			if _, asked := kept.tips[missing.Base]; !asked && missing.PR > 0 && missing.Head != "" &&
				missing.Base != "" && missing.Reason == raw.GitBaseUnreachable {
				kept.tips[missing.Base] = false
			}
		case raw.GitDoneLine:
			if line.PR == 0 {
				kept.commits = true
			} else {
				kept.pulls[line.PR] = true
			}
		}
	}
}

// takeGit reads the blocks of the repository's git file that a collection before this one
// finished and kept (collectGitDir). writeGit copies the blocks kept into the git file and cuts
// the record back to their prefix before it appends new blocks (writeKept), carrying on from
// the pull request after them, with what they carry taken (takeGitLines). A record whose blocks
// are not the first of the file this collection writes, which no collection of this configuration
// writes, is left out whole and the repository is read again, which it says on its standard
// error: a collector that merged every head with the base commits it meets wrote such a record,
// and this one merges the heads a read names alone (readHeads). So is one a collection with no
// clone of the repository wrote where this collection was given one (readsGitAgain). The merges
// those blocks record are made no more all the same, since their verdicts are git's own
// (takeVerdictLines).
//
// A block holding a merge this collection makes is read again by itself (makesAgain): a
// reading git failed to give is a failure of the collection that made it and no fact of the
// window, and a merge a collection that made none left, or one a smaller cap than this
// collection's left, is one this collection makes; the verdicts of the block stand in the memo,
// so only the merges it lacks are made. So is one naming a commit as one no clone held that the
// clone given holds now, which an operator fetched by its sha since that collection ran
// (holdsUnreachable); a block whose commit the clone still lacks stands as it is, that being a
// fact of the clone. The blocks the record holds after a block read again are kept all the same
// and copied at their own place. Before any new block is appended, writeKept cuts the record back
// to the kept prefix without changing the file from which those later blocks are read.
func (c *collection) takeGit(ctx context.Context, r *repoReads, git *cloneReads, pulls []prGit,
	reads map[headKey][]time.Time,
) (*gitKept, error) {
	kept := newGitKept()
	name := rawPath(collectGitDir, raw.RepoDir(r.name)+".jsonl")
	read, held, err := c.readGitRecord(name)
	if err != nil || !held {
		return kept, err
	}
	blocks := read.blocks
	if why := readsGitAgain(blocks, pulls, reads, git.given()); why != "" {
		fmt.Fprintf(c.stderr(), "collect: the git record of %s holds blocks this collection does not take (%s), "+
			"so it is left out whole and the repository is read again; git's verdict of each merge it records "+
			"stands, so those merges are made no more.\n", r.name, why)
		for _, block := range blocks {
			c.takeVerdictLines(block.lines)
		}
		blocks = nil
	}
	merges := pullMerges(pulls)
	now := c.holdsUnreachable(ctx, git, gitBlockUnreachable(blocks, merges))
	toMake, again := 0, 0
	for _, block := range blocks {
		switch left := c.mergesToMake(block.lines); {
		case left > 0:
			toMake, again = toMake+left, again+1
		case len(c.holdsUnreachable(ctx, git, gitUnreachable(block.lines, merges))) > 0:
			again++
		default:
			c.takeGitLines(block.lines, kept)
			if again == 0 {
				kept.bytes = append(kept.bytes, block.span)
			} else {
				kept.later[block.pr] = block.span
			}
			continue
		}
		c.takeVerdictLines(block.lines)
	}
	kept.cut = kept.prefix() < read.whole || read.refusal != ""
	if toMake > 0 {
		fmt.Fprintf(c.stderr(), "collect: %d inputs of the git record of %s are merges this collection makes (%s, "+
			"%s or %s) and no facts of the window, so each block holding one is read again; git's verdict of every "+
			"merge the record holds stands, so only the merges it lacks are made.\n",
			toMake, r.name, raw.GitError, raw.GitMergeDeferred, raw.GitMergeCapped)
	}
	if len(now) > 0 {
		fmt.Fprintf(c.stderr(), "collect: the clone of %s holds %d of the commits its git record names as ones no "+
			"clone held, %s among them, so each block naming one is read again; git's verdict of every merge the "+
			"record holds stands, so only the readings the clone answers now are made.\n", r.name, len(now), now[0])
	}
	return kept, nil
}

// fitsPulls says why the blocks are not the first blocks of the git file this collection writes,
// "" where they are: each block ending at a done line that names this collection's own rule
// (raw.GitRuleReadHeads), the commits' block first, then the first pull requests of this
// collection's, in its own order, a verdict at the heads this collection merges and at no
// others (readHeads), and the commit this collection reads each pull request's tip from
// (gitNeeds).
//
// The rule is what tells a block of a collector that merged every head from one of this
// collection's where the verdicts alone cannot: a block whose every head is a head a read
// names, one of them cut short at the bound that collector merged to, holds verdicts where
// this collection holds verdicts and nowhere else. The merge commit tells a block of a
// collector that read a tip from the window's merges alone: it names none for a pull request
// whose base branch those merges name no commit of, and left every head of it unread, where
// this collection reads the tip from the commit GitHub records it merged as (readTip). Reading
// such a block again costs no merge: the verdicts it holds are git's own (takeVerdictLines).
func fitsPulls(blocks []gitBlock, pulls []prGit, reads map[headKey][]time.Time) string {
	for at, block := range blocks {
		for _, line := range block.lines {
			if line.Kind == raw.GitReadingLine && len(line.Head.Verdicts) > 0 &&
				len(reads[headKey{pull: line.PR, sha: line.Head.SHA}]) == 0 {
				return fmt.Sprintf("#%d's head %s is read against %d base commits, and no read of a merge state "+
					"names that head, so this collection merges it with none of them",
					line.PR, line.Head.SHA, len(line.Head.Verdicts))
			}
		}
		// The done line a block ends at, which readGitBlocks cut it after.
		done := block.lines[len(block.lines)-1]
		switch {
		case done.Rule != raw.GitRuleReadHeads:
			return fmt.Sprintf("its block %d ends naming the rule %q and not %q, so a collector of another rule "+
				"wrote it", at+1, done.Rule, raw.GitRuleReadHeads)
		case at == 0 && done.PR != 0:
			return "the first block it holds is a pull request's and not the base commits'"
		case at > 0 && (at > len(pulls) || pulls[at-1].number != done.PR):
			return fmt.Sprintf("its block %d is #%d's, which is no block of this collection's own order", at+1, done.PR)
		case at > 0 && gitBlockMerge(block) != pulls[at-1].merge:
			return fmt.Sprintf("its block %d names %q as the commit #%d merged as, and this collection reads that "+
				"pull request's tip from %q", at+1, gitBlockMerge(block), done.PR, pulls[at-1].merge)
		}
	}
	return ""
}

// gitBlockMerge is the commit the block's pull line names the pull request as merged as, which
// the tip its heads are read against is read from (readTip): "" where it names none, and of the
// commits' block, which holds no pull line.
func gitBlockMerge(block gitBlock) string {
	for _, line := range block.lines {
		if line.Kind == raw.GitPullLine {
			return line.Pull.Merge
		}
	}
	return ""
}

// readTip reads the tip a pull request's heads are read against from the commit GitHub records
// it merged as, that commit's first parent; one read against the branch's last commit of the
// window has that tip from gitNeeds and is read from no commit at all. A tip the phase's own
// batch already asked the clone about is not asked again: that batch answered whether the clone
// holds it. A clone that lacks the commit leaves every head of the pull request an input the
// window lacks, and git-wants names that commit so the fetch before the next collection brings
// it in (wanted).
func (c *collection) readTip(ctx context.Context, git *cloneReads, pull *prGit) error {
	if pull.merge == "" || pull.tip != "" || !git.given() || !git.holds[pull.merge] {
		return nil
	}
	run := git.clone.read(ctx, nil, "rev-parse", "--verify", pull.merge+"^1")
	tip := strings.TrimSpace(string(run.stdout))
	if run.ok() && raw.IsCommitSHA(tip) {
		pull.tip = tip
		git.ask(ctx, []string{tip})
	}
	return nil
}

// headKey is one head of one pull request: two pull requests of a repository can stand on one
// commit, and a head is read for the pull request it stands at the head of.
type headKey struct {
	pull int
	sha  string
}

// readHeads is each head of the repository's pull requests that a run reads the merge state at,
// which this collection merges with the base commits of its chain, with the moment of each read
// of it; of every other head it writes the reading and no verdict. A run decides a read of a
// merge state on the head the read itself names (R2), so a verdict of a head no read reaches is
// one no rule, seed or slowdown can read, and the merges that make it are hours of work thrown
// away. The moments are what a cap on each head's merges chooses its bases by (cappedBases).
//
// A head is one a read reaches where a read of the window's log names it, by the head GitHub
// answered for or the head the record stood at, and where a read names neither, the head
// standing at the moment of the read. A window whose log holds no read of a merge state at all
// is one the reader of the raw directory builds a read for at the end of each stretch of an
// issue's recorded work in which its pull request stood on a head that could conflict with its
// base (raw.StretchEnds), so the heads standing at those ends are the heads its runs read, at
// those ends, and this collection merges those.
func (c *collection) readHeads(r *repoReads, pulls []prGit) map[headKey][]time.Time {
	reads := make(map[headKey][]time.Time)
	repo := c.windowRepository(r, pulls)
	byNumber := make(map[int]*window.PullRequest, len(repo.PullRequests))
	for i := range repo.PullRequests {
		byNumber[repo.PullRequests[i].Number] = &repo.PullRequests[i]
	}
	reaches := func(pull *window.PullRequest, sha string, at time.Time) {
		if sha != "" {
			key := headKey{pull: pull.Number, sha: sha}
			reads[key] = append(reads[key], at)
		}
	}
	for _, read := range r.reads {
		pull := byNumber[read.number]
		if pull == nil {
			continue
		}
		sha := cmp.Or(read.headSHA, read.recordedHead)
		if !raw.IsCommitSHA(sha) {
			sha = pull.HeadAt(read.at)
		}
		reaches(pull, sha, read.at)
	}
	if len(c.lines.reads) > 0 {
		return reads
	}
	for _, key := range c.issuesOf(r) {
		for _, end := range c.work.Ends[key] {
			if pull := repo.PullAt(key, end.Move.At); pull != nil {
				reaches(pull, pull.HeadAt(end.Move.At), end.Move.At)
			}
		}
	}
	return reads
}

// issuesOf is each issue the record gives a pull request of the repository, sorted.
func (c *collection) issuesOf(r *repoReads) []string {
	of := map[string]bool{}
	for pull, key := range c.work.Issues {
		if pull.Repo == strings.ToLower(r.name) {
			of[key] = true
		}
	}
	return sortedKeys(of)
}

// windowRepository is the repository as the reading both the reader of the raw directory and
// this collection take of it holds it (window/reading.go): the issue each pull request is of,
// the moment it was opened and its heads in the order the record pushed them. The reader builds
// a read of a merge state at the end of a stretch of an issue's work from the pull request that
// reading gives the issue at that moment and the head it gives that pull request, and this
// collection reads the issue of each pull request from the very same reading of the record
// (raw.RecordedWork), so the two name the very same head.
func (c *collection) windowRepository(r *repoReads, pulls []prGit) *window.Repository {
	repo := &window.Repository{PullRequests: make([]window.PullRequest, 0, len(pulls))}
	for _, pull := range pulls {
		of := window.PullRequest{Number: pull.number, Created: r.pulls[pull.number].Created,
			Issue: c.work.Issues[raw.PullKey{Repo: strings.ToLower(r.name), Number: pull.number}]}
		for _, head := range pull.heads {
			of.Heads = append(of.Heads, window.PRHead{SHA: head.SHA, At: head.At, From: head.From})
		}
		repo.PullRequests = append(repo.PullRequests, of)
	}
	return repo
}

// readHead is git's reading of one head: its merge base with the tip its verdicts run to, the
// paths it changes since that base, and, for a head a read of a merge state reaches (reads, the
// moment of each), its verdict at each first-parent commit of the base branch after the merge
// base whose paths share one of its own, oldest first, up to the tip (the paths given hold each
// base commit of the window's merges the clone holds, and no other). A head no read reaches is
// merged with nothing, and the reading of it holds its paths, which the pair verdicts are chosen
// by, and no verdict at all.
//
// A merge base, paths or chain git does not give leave the head unread; a verdict git does not
// give ends its verdicts and is a missing input of its own. A collection that makes no merge
// (Config.Merges) keeps the verdicts the records it takes hold, names each merge it leaves as
// a missing input of its own (raw.GitMergeDeferred), and runs on to the end of the chain.
//
// A collection that makes at most n of each head's merges merges the head with the bases
// cappedBases chooses by the reads' moments and merged, the moment each base commit merged into
// the branch, and keeps the verdicts the records it takes hold of the others; every other base
// that touches the head is a missing input of its own that names n (raw.GitMergeCapped), and
// the verdicts run on past it. A verdict git does not give of a base it chose ends its verdicts
// as it ends them with every merge on.
func (c *collection) readHead(ctx context.Context, clone *gitClone, pull *prGit, head raw.GitHead,
	reads []time.Time, paths map[string][]string, merged map[string]time.Time,
) (*raw.GitHead, []raw.GitMissingFields, error) {
	failed := func(run gitRun, base, what string) (*raw.GitHead, []raw.GitMissingFields, error) {
		return nil, []raw.GitMissingFields{missingLine(pull.number, head.SHA, base, raw.GitError, run, what)}, nil
	}
	run := clone.read(ctx, nil, "merge-base", head.SHA, pull.tip)
	mergeBase := strings.TrimSpace(string(run.stdout))
	if !run.ok() || !raw.IsCommitSHA(mergeBase) {
		return failed(run, pull.tip, "git merge-base of the head and its tip")
	}
	run = clone.read(ctx, nil, "diff", "--no-renames", "--name-only", "-z", mergeBase, head.SHA)
	changed, gave := gitPaths(run)
	if !gave {
		return failed(run, mergeBase, "git diff of the head since its merge base")
	}
	read := raw.GitHead{SHA: head.SHA, At: head.At, From: head.From, Tip: pull.tip, MergeBase: mergeBase, Paths: changed}
	if len(reads) == 0 {
		return &read, nil, nil
	}
	run = clone.read(ctx, nil, "rev-list", "--first-parent", "--reverse", pull.tip, "^"+head.SHA)
	chain := strings.Fields(string(run.stdout))
	if !run.ok() || slices.ContainsFunc(chain, func(sha string) bool { return !raw.IsCommitSHA(sha) }) {
		return failed(run, pull.tip, "git rev-list of the tip's first parents since the head")
	}
	// Each base is copied out of the command's output, which the memo of verdicts would otherwise
	// hold whole for as long as it holds the pair the base is of.
	var bases []string
	for _, base := range chain {
		if touched, known := paths[base]; known && sharePath(touched, changed) {
			bases = append(bases, strings.Clone(base))
		}
	}
	// keeps is each base commit this collection merges the head with under a cap (cappedBases),
	// and nil with no cap, under which it merges the head with every one.
	var keeps map[string]bool
	if c.mergeCap > 0 {
		keeps = cappedBases(chain, bases, reads, merged, c.mergeCap)
	}
	pairs := make([]commitPair, 0, len(bases))
	for _, base := range bases {
		if keeps == nil || keeps[base] {
			pairs = append(pairs, commitPair{one: base, two: head.SHA})
		}
	}
	refused, err := c.mergePairs(ctx, clone, pairs, true)
	if err != nil {
		return nil, nil, err
	}
	var missing []raw.GitMissingFields
	for _, base := range bases {
		pair := commitPair{one: base, two: head.SHA}
		verdict, given := c.verdicts[pair]
		if given {
			read.Verdicts = append(read.Verdicts, verdict.verdictOf(base))
			continue
		}
		if keeps != nil && !keeps[base] {
			// A merge past the cap: named with the cap, and the verdicts run on past it.
			missing = append(missing, raw.GitMissingFields{Kind: raw.GitMissingLine, PR: pull.number,
				Head: head.SHA, Base: base, Reason: raw.GitMergeCapped, Detail: mergeCappedDetail(c.mergeCap),
				Cap: c.mergeCap})
			continue
		}
		if !c.defersMerges() {
			// Git's reading of the chain ended at this merge, and the head's verdicts end
			// with it.
			missing = append(missing, missingLine(pull.number, head.SHA, base, raw.GitError, refused[pair],
				"git merge-tree of the head with the base commit"))
			break
		}
		// A merge this collection makes none of: every one it leaves is named, and the
		// verdicts the records it takes hold run on past them.
		missing = append(missing, raw.GitMissingFields{Kind: raw.GitMissingLine, PR: pull.number,
			Head: head.SHA, Base: base, Reason: raw.GitMergeDeferred, Detail: mergeDeferredDetail})
	}
	return &read, missing, nil
}

// mergePairs has git's verdict of each pair of commits of pairs, in order, kept (verdicts): up
// to gitMergeBatch of them from one merge-tree reading its merges from stdin, and each pair a
// batch gave no verdict for merged by a command of its own, so a kill or a refusal names the
// merge it would name were every merge a command of its own. A pair this collection has merged
// already is merged no more, and neither is one the collections beside this one have merged,
// whose verdicts it takes before each batch and whose own it records after it (verdicts.go). It
// answers the run of each pair git gave no verdict for, by that pair; where endAtFirstRefusal,
// it stops at the first of them, so that a head's verdicts end where git's reading of its chain
// ended rather than carrying on past it.
//
// A collection that names the merges it would make and makes none (GitWants) names each pair
// here and reads it as clean: the phase then runs on as it will once the blobs those merges
// read are fetched, since what a merge gives changes none of the merges that follow it. It
// takes the verdicts of the collections beside it as the phase does, so a pair one of them has
// merged while the naming ran is no merge it names. Under a cap on each head's merges the pairs
// it is given are the ones the cap keeps (readHead), so it names those alone.
//
// A collection that makes no merge (Config.Merges) makes none here either, and reads none as
// anything: the verdicts the records it takes hold stand, and each pair it leaves is a missing
// input of the reading or the pair line that asked for it. One that names the merges it would
// make under none names none of them. No pair at all asks nothing, and no file of the
// collections beside this one is read for it.
func (c *collection) mergePairs(ctx context.Context, clone *gitClone, pairs []commitPair,
	endAtFirstRefusal bool,
) (map[commitPair]gitRun, error) {
	if len(pairs) == 0 {
		return nil, nil
	}
	if c.defersMerges() {
		c.takeVerdicts()
		return nil, nil
	}
	if c.listing != nil {
		c.takeVerdicts()
		for _, pair := range pairs {
			if _, held := c.verdicts[pair]; held {
				continue
			}
			c.verdicts[pair] = mergeVerdict{}
			c.listing.add(pair)
		}
		return nil, nil
	}
	refused := map[commitPair]gitRun{}
	seen := map[commitPair]bool{}
	var left []commitPair
	for _, pair := range pairs {
		if seen[pair] {
			continue
		}
		seen[pair] = true
		left = append(left, pair)
	}
	for len(left) > 0 {
		// What the collections beside this one have merged since the batch before this one: a
		// pair one of them gave git's verdict of is merged here no more.
		c.takeVerdicts()
		left = slices.DeleteFunc(left, func(pair commitPair) bool {
			_, held := c.verdicts[pair]
			return held
		})
		if len(left) == 0 {
			break
		}
		batch := left[:min(gitMergeBatch, len(left))]
		var given []mergeVerdict
		if len(batch) > 1 {
			run := clone.merge(ctx, mergeLines(batch), "--stdin", "--write-tree", "--no-messages", "--name-only", "-z")
			given = gitVerdicts(run.stdout, batch)
			for at, verdict := range given {
				c.verdicts[batch[at]] = verdict
			}
		}
		// The pairs of the batch git gave no verdict for are merged one command each, from the
		// first of them.
		for _, pair := range batch[len(given):] {
			run := clone.merge(ctx, nil, "--write-tree", "--no-messages", "--name-only", "-z", pair.one, pair.two)
			verdict, gave := gitVerdict(run)
			if !gave {
				refused[pair] = run
				if endAtFirstRefusal {
					return refused, c.keepVerdicts(batch)
				}
				continue
			}
			c.verdicts[pair] = verdict
		}
		if err := c.keepVerdicts(batch); err != nil {
			return refused, err
		}
		left = left[len(batch):]
	}
	return refused, nil
}

// sharePath says whether the sorted lists a and b hold a path in common.
func sharePath(a, b []string) bool {
	for len(a) > 0 && len(b) > 0 {
		switch {
		case a[0] == b[0]:
			return true
		case a[0] < b[0]:
			a = a[1:]
		default:
			b = b[1:]
		}
	}
	return false
}

// readPairs writes the repository's pair verdicts: git's merge of the heads of two pull requests
// of one repository whose stretches from their first approval to their merge or close overlap
// and whose paths share one. A repository of more than pairBound such pairs has each pair past
// that bound as a missing input with the reason pair-bound, so no collection merges for ever.
// The merges are made in batches, a pair of heads merged once however many pairs of pull
// requests rest on it (mergePairs), and the lines are written in the pairs' own order.
//
// The lines of each batch go into the repository's pairs record as the batch is merged, and a
// resume takes the lines that record holds and merges the pairs after them alone (takePairs):
// the merges of a busy repository are hours of work a stop would otherwise throw away.
func (c *collection) readPairs(ctx context.Context, r *repoReads, clone *gitClone, pulls []prGit,
	headPaths map[string][]string,
) error {
	if clone == nil {
		return nil
	}
	if c.listing != nil {
		// Every merge named from here is of a pair of heads, which the listing counts apart
		// from the merges of a head with the base commits of its chain.
		c.listing.ofPairs = true
	}
	asked := askedPairs(pulls, headPaths)
	kept, err := c.takePairs(r, asked)
	if err != nil {
		return err
	}
	lines := kept.lines
	record := rawPath(collectGitPairsDir, raw.RepoDir(r.name)+".jsonl")
	for at := len(lines); at < len(asked); at += gitMergeBatch {
		batch := asked[at:min(at+gitMergeBatch, len(asked))]
		merges := make([]commitPair, 0, len(batch))
		for _, pair := range batch {
			if _, refused := kept.refusals[pair.heads]; !pair.past && !refused {
				merges = append(merges, pair.heads)
			}
		}
		refusals, err := c.mergePairs(ctx, clone, merges, false)
		if err != nil {
			return err
		}
		for pair, run := range refusals {
			kept.refusals[pair] = pairRefusal{
				reason: cmp.Or(run.killed, raw.GitError),
				detail: strings.TrimSpace(fmt.Sprintf("git merge-tree of the two heads exited %d: %s",
					run.code, stderrSummary(run.stderr))),
			}
		}
		var block []byte
		for _, pair := range batch {
			line, err := c.pairVerdict(r, pair, kept.refusals)
			if err != nil {
				return err
			}
			lines = append(lines, line)
			block = append(append(block, line...), '\n')
		}
		// The batch goes into the record once its merges are made, so a stop loses at most the
		// batch it cut, whose lines are no verdicts of git's.
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := c.keepRecord(record, block); err != nil {
			return err
		}
	}
	if len(lines) == 0 {
		return nil
	}
	return c.putLines(rawPath(raw.RawGitPairsDir, raw.RepoDir(r.name)+".jsonl"), lines, true)
}

// pairRead is one pair of pull requests whose verdict the repository's pairs file holds: the two
// pull requests' numbers, the pair of their heads it is merged as, and whether it stands past
// the bound a collection merges, for which no merge is made.
type pairRead struct {
	one, two int
	heads    commitPair
	past     bool
}

// askedPairs is each pair of pull requests the repository's pairs file holds a line of, in the
// order it holds them: those whose stretches overlap and whose heads git read paths of that share
// one, each past pairBound marked.
func askedPairs(pulls []prGit, headPaths map[string][]string) []pairRead {
	var asked []pairRead
	read := 0
	for i := range pulls {
		for j := i + 1; j < len(pulls); j++ {
			one, two := pulls[i], pulls[j]
			if !one.overlaps(two) || one.stretchHead == "" || two.stretchHead == "" {
				continue
			}
			first, second := headPaths[one.stretchHead], headPaths[two.stretchHead]
			if first == nil || second == nil || !sharePath(first, second) {
				continue
			}
			pair := pairRead{one: one.number, two: two.number,
				heads: commitPair{one: one.stretchHead, two: two.stretchHead}, past: read >= pairBound}
			if !pair.past {
				read++
			}
			asked = append(asked, pair)
		}
	}
	return asked
}

// pairVerdict is one pair of pull requests as a line of the repository's pairs file: git's
// verdict of the merge of their heads, the reason git gave none, the reason a collection that
// makes no merge left it, or the pair-bound of a repository of more pairs than a collection
// merges. It counts each verdict it writes.
func (c *collection) pairVerdict(r *repoReads, pair pairRead,
	refusals map[commitPair]pairRefusal,
) (json.RawMessage, error) {
	line := raw.PairVerdictLine{Kind: raw.GitPairKind, PR1: pair.one, Head1: pair.heads.one,
		PR2: pair.two, Head2: pair.heads.two}
	verdict, given := c.verdicts[pair.heads]
	refusal, refused := refusals[pair.heads]
	switch {
	case pair.past:
		line.Kind, line.Reason = raw.GitPairMissingKind, raw.GitPairBoundReason
		line.Detail = fmt.Sprintf("the repository has more than the %d pairs a collection merges", pairBound)
	case !given && refused:
		line.Kind = raw.GitPairMissingKind
		line.Reason, line.Detail = cmp.Or(refusal.reason, raw.GitError), refusal.detail
	case !given && c.defersMerges():
		line.Kind, line.Reason = raw.GitPairMissingKind, raw.GitMergeDeferred
		line.Detail = mergeDeferredDetail
	case !given:
		line.Kind, line.Reason = raw.GitPairMissingKind, raw.GitError
	default:
		line.Conflict, line.PathCount = verdict.conflict, verdict.paths
		c.countPair(verdict.conflict)
	}
	element, err := json.Marshal(line)
	if err != nil {
		return nil, fmt.Errorf("collect: encode a pair verdict of %s: %w", r.name, err)
	}
	return element, nil
}

// pairRefusal is why git gave no verdict of a pair of heads, as a line of the pairs file names
// it: the reason and what git said. A pair this collection has been refused the verdict of is
// asked for no more, and a resume takes the refusals its pairs record holds with its verdicts.
type pairRefusal struct{ reason, detail string }

// pairKept is what the batches of a repository's pair verdicts that a collection before this one
// merged carry: their lines, which this collection writes into the pairs file first, and the
// refusals among them.
type pairKept struct {
	lines    []json.RawMessage
	refusals map[commitPair]pairRefusal
}

// takePairs is the lines of the batches of the repository's pair verdicts that a collection
// before this one merged and kept (collectGitPairsDir), and cuts the record back to them, so the
// batches this collection keeps follow them. It takes git's verdict of each pair they hold, so
// this collection merges none of those pairs again, and counts the lines it keeps as merged. A
// record whose pairs are not the first of this collection's, which no collection of this
// configuration writes, is left out whole, and of its pairs only those the memo holds no verdict
// of are merged again.
//
// A pair git failed to give a verdict of is a failure of the collection that asked and no fact
// of the window, and so is one a collection that made no merge left: the record is kept up to
// the first of them, and every line from there is written again. Of those pairs only the ones
// the memo holds no verdict of are merged again, since the verdicts the record holds past that
// line stand in it, and a refusal of another reason — the memory cap, the time limit — stands
// with them.
func (c *collection) takePairs(r *repoReads, asked []pairRead) (*pairKept, error) {
	kept := &pairKept{refusals: map[commitPair]pairRefusal{}}
	name := rawPath(collectGitPairsDir, raw.RepoDir(r.name)+".jsonl")
	content, held, err := c.readRecord(name)
	if err != nil || !held {
		return kept, err
	}
	whole, verdicts := pairLines(content)
	// Every verdict the record holds stands in the memo, of a record this collection takes and
	// of one it leaves out whole alike: git's verdict of a pair of commits rests on those two
	// commits alone (takePairVerdictLines).
	c.takePairVerdictLines(verdicts)
	if !fitsPairs(verdicts, asked) {
		whole, verdicts = nil, nil
	}
	takes, cut := c.pairsBeforeAMergeToMake(whole, verdicts)
	whole = whole[:cut]
	if len(whole) < len(content) {
		if err := c.cutRecord(name, whole); err != nil {
			return nil, err
		}
	}
	kept.lines = linesOf(whole)
	for at, verdict := range verdicts {
		switch {
		case verdict.Kind == raw.GitPairKind:
			if at < takes {
				c.countPair(verdict.Conflict)
			}
		case !c.pairMakesAgain(verdict.Reason) && verdict.Reason != raw.GitPairBoundReason:
			kept.refusals[commitPair{one: verdict.Head1, two: verdict.Head2}] =
				pairRefusal{reason: verdict.Reason, detail: verdict.Detail}
		}
	}
	if again := c.pairMergesToMake(verdicts); again > 0 {
		fmt.Fprintf(c.stderr(), "collect: %d pairs of the pairs record of %s are merges this collection makes (%s "+
			"or %s) and no facts of the window, so its %d lines from the first of them are written again; git's "+
			"verdict of every pair it holds stands, so only the merges it lacks are made.\n",
			again, r.name, raw.GitError, raw.GitMergeDeferred, len(verdicts)-takes)
	}
	return kept, nil
}

// pairMakesAgain is makesAgain of a pair of heads whose line holds no verdict: a pair of heads is
// no head's, and no cap on each head's merges bounds its merge.
func (c *collection) pairMakesAgain(reason string) bool { return c.makesAgain(reason, 0) }

// pairMergesToMake is how many of the pair verdicts are merges this collection makes rather
// than facts that stand (makesAgain). A pair past the bound a collection merges, and one the
// guard killed the merge of, are the collection's own bounds and stand.
func (c *collection) pairMergesToMake(verdicts []raw.PairVerdictLine) int {
	again := 0
	for _, verdict := range verdicts {
		if verdict.Kind == raw.GitPairMissingKind && c.pairMakesAgain(verdict.Reason) {
			again++
		}
	}
	return again
}

// pairsBeforeAMergeToMake is how many of the whole pair verdicts stand before the first that is
// a merge this collection makes, and how many bytes those lines take: the lines a resume keeps
// as they are, which the lines it writes again follow.
func (c *collection) pairsBeforeAMergeToMake(whole []byte, verdicts []raw.PairVerdictLine) (int, int) {
	at := 0
	for took, verdict := range verdicts {
		if verdict.Kind == raw.GitPairMissingKind && c.pairMakesAgain(verdict.Reason) {
			return took, at
		}
		// Each verdict is one line of whole, which ends at the line break after it.
		at += bytes.IndexByte(whole[at:], '\n') + 1
	}
	return len(verdicts), len(whole)
}

// fitsPairs says whether the verdicts are the first lines of the pairs file this collection
// writes: one for each of the first pairs of pull requests it asks git for, in its own order.
func fitsPairs(verdicts []raw.PairVerdictLine, asked []pairRead) bool {
	if len(verdicts) > len(asked) {
		return false
	}
	for at, verdict := range verdicts {
		pair := asked[at]
		if verdict.PR1 != pair.one || verdict.PR2 != pair.two ||
			verdict.Head1 != pair.heads.one || verdict.Head2 != pair.heads.two {
			return false
		}
	}
	return true
}
