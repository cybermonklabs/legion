package collect

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// readGit reads, for each repository the window's inputs name, git's reading of each head of its
// pull requests against the base commits it meets and git's verdict of each pair of pull
// requests whose stretches from their first approval to their merge or close overlap and whose
// paths meet. Every command runs in a clone the caller gave, with no transport at all: a
// repository with no clone, and a head or base commit a clone does not hold, is an input the
// window lacks rather than a fetch.
func (c *collection) readGit(ctx context.Context) error {
	for _, repo := range c.repos {
		if err := c.readRepositoryGit(ctx, repo); err != nil {
			return err
		}
	}
	return nil
}

// wanted is each commit the window needs that no clone given holds (GitWants).
func (c *collection) wanted(ctx context.Context) ([]Want, error) {
	var wants []Want
	for _, repo := range c.repos {
		pulls, commits := c.gitNeeds(repo)
		held := map[string]bool{}
		if dir, holds := c.gitDir(repo.name); holds {
			held = c.clone(dir).present(ctx, askedCommits(commits, pulls))
		}
		for _, sha := range commits {
			if !held[sha] {
				wants = append(wants, Want{Repo: repo.name, SHA: sha})
			}
		}
		for _, pull := range pulls {
			for _, head := range pull.heads {
				if !held[head.SHA] {
					wants = append(wants, Want{Repo: repo.name, SHA: head.SHA, PR: pull.number})
				}
			}
		}
	}
	return wants, nil
}

// askedCommits is every commit of a repository a collection asks its clone for, sorted and
// each one once: the base branch's commits the window names and every head of its pull
// requests.
func askedCommits(commits []string, pulls []prGit) []string {
	asked := slices.Clone(commits)
	for _, pull := range pulls {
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
// whose paths the verdicts are chosen by, and the tip of each merged pull request, its merge's
// first parent, which git reads from the clone.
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
		if pull.MergeCommit != "" && merged[pull.MergeCommit] {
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
	commits := make([]string, 0, len(r.merges)+len(pulls))
	for _, merge := range r.merges {
		commits = append(commits, merge.SHA)
	}
	for _, pull := range pulls {
		if pull.merge != "" {
			commits = append(commits, pull.merge)
		}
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
	reused, err := c.reuseGit(ctx, r, pulls)
	if err != nil || reused {
		return err
	}
	kept, err := c.takeGit(r, pulls)
	if err != nil {
		return err
	}
	dir, holdsClone := c.gitDir(r.name)
	git := &cloneReads{holds: map[string]bool{}, asked: map[string]bool{}}
	if holdsClone {
		git.clone = c.clone(dir)
		asked := askedCommits(commits, pulls)
		git.holds = git.clone.present(ctx, asked)
		for _, sha := range asked {
			git.asked[sha] = true
		}
		// The collection that kept the blocks asked the clone about the tip each names, and
		// those blocks hold what it answered.
		for sha, holds := range kept.tips {
			if !git.asked[sha] {
				git.asked[sha], git.holds[sha] = true, holds
			}
		}
	}
	// The lines go into the file as they are made, so that no whole file of a repository's
	// git readings stands in memory.
	out, err := c.open(rawPath(raw.RawGitDir, raw.RepoDir(r.name)+".jsonl"))
	if err != nil {
		return err
	}
	headPaths, err := c.writeGit(ctx, r, out, git, pulls, kept)
	if err := out.close(err); err != nil {
		return err
	}
	return c.readPairs(ctx, r, git.clone, pulls, headPaths)
}

// cloneReads is the clone of one repository as the git phase reads it: the clone, nil where
// the caller gave none, which commits of those the phase asked after it holds, and every
// commit it was asked about, so that none is asked for twice (readTip).
type cloneReads struct {
	clone *gitClone
	holds map[string]bool
	asked map[string]bool
}

// given says whether the caller gave a clone of the repository at all.
func (g *cloneReads) given() bool { return g.clone != nil }

// writeGit writes the repository's git file into out: the paths of each base commit, then each
// pull request's heads with git's reading of them and what git did not give. It answers the
// paths of each head git read, which the pairs are chosen by.
//
// A head a read of a merge state names is read against every commit of its chain that touches
// it, up to the tip of the base branch; every other head gets its reading with no verdict at
// all and no merge of its own (readHeads).
//
// The blocks kept are written first and read no more: the commits' block they hold, and each
// pull request's. Every other block goes into the file and into the repository's git record once
// it is whole, so a stop loses at most the one block it cut and a resume of the directory carries
// on from the pull request after the last block kept.
func (c *collection) writeGit(ctx context.Context, r *repoReads, out *rawFile, git *cloneReads,
	pulls []prGit, kept *gitKept,
) (map[string][]string, error) {
	noClone := fmt.Sprintf("no clone of %s was given, so git read nothing of it", r.name)
	paths, headPaths := kept.paths, kept.headPaths
	reads := c.readHeads(r, pulls)
	record := rawPath(CollectGitDir, raw.RepoDir(r.name)+".jsonl")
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
	if err := out.write(kept.bytes); err != nil {
		return nil, err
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
			reading, missing, err := c.readHead(ctx, git.clone, pull, head, reads[headKey{pull: pull.number, sha: head.SHA}], paths)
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
				c.counts.Verdicts += len(reading.Verdicts)
				for _, verdict := range reading.Verdicts {
					if verdict.Conflict {
						c.counts.Conflicts++
					}
				}
			}
			for _, line := range missing {
				if err := add(line); err != nil {
					return nil, err
				}
			}
		}
		c.counts.Heads += len(pull.heads)
		if err := add(raw.GitDoneFields{Kind: raw.GitDoneLine, PR: pull.number, Rule: raw.GitRuleReadHeads}); err != nil {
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
	return add(raw.GitDoneFields{Kind: raw.GitDoneLine, Rule: raw.GitRuleReadHeads})
}

// reuseGit takes the repository's git file where a resume's directory holds it: the readings it
// holds are the ones git gave, so the heads, the verdicts and the conflicts it counts are those
// readings', and the paths of each head are what the pair verdicts are chosen by. The pairs file
// is taken with it where the directory holds that too; a directory that holds the git file alone
// stopped between the two, and the pairs are merged. It says whether it took the git file.
//
// A file whose blocks name another rule than this collection's, which a collector that merged
// every head wrote, is taken for none of it: the repository is read again, which it says on its
// standard error, and git's verdict of each merge the file records stands, so that reading
// costs no merge the file already holds.
func (c *collection) reuseGit(ctx context.Context, r *repoReads, pulls []prGit) (bool, error) {
	name := rawPath(raw.RawGitDir, raw.RepoDir(r.name)+".jsonl")
	content, held, err := c.held(name)
	if err != nil || !held {
		return false, err
	}
	lines := linesOf(content)
	read := make([]raw.GitLine, 0, len(lines))
	for at, line := range lines {
		one, err := raw.ParseGitLine(line)
		if err != nil {
			return false, fmt.Errorf("collect: the git line %d of %s of the collection before this one: %w",
				at+1, r.name, err)
		}
		read = append(read, one)
	}
	if why := fitsPulls(read, pulls, c.readHeads(r, pulls)); why != "" {
		fmt.Fprintf(c.stderr(), "collect: the git file of %s is no file this collection writes (%s), so it is read "+
			"again whole; git's verdict of each merge it records stands, so those merges are made no more.\n",
			r.name, why)
		c.takeVerdictLines(read)
		return false, nil
	}
	if err := c.took(name, content); err != nil {
		return false, err
	}
	kept := newGitKept()
	c.takeGitLines(read, kept)
	pairs, held, err := c.reuseLines(rawPath(raw.RawGitPairsDir, raw.RepoDir(r.name)+".jsonl"))
	if err != nil {
		return false, err
	}
	if held {
		for at, line := range pairs {
			pair, err := raw.ParsePairLine(line)
			if err != nil {
				return false, fmt.Errorf("collect: the pair verdict %d of %s of the collection before this one: %w",
					at+1, r.name, err)
			}
			if pair.Kind != raw.GitPairKind {
				continue
			}
			c.counts.Pairs++
			if pair.Conflict {
				c.counts.PairConflicts++
			}
		}
		return true, nil
	}
	dir, holdsClone := c.gitDir(r.name)
	if !holdsClone {
		return true, nil
	}
	return true, c.readPairs(ctx, r, c.clone(dir), pulls, kept.headPaths)
}

// gitKept is what the blocks of a repository's git file that a collection before this one
// finished carry (CollectGitDir): the bytes themselves, which this collection writes into the
// git file before it carries on; whether they hold the commits' block, and which pull requests'
// blocks; the paths of each base commit and of each head git read, which the verdicts and the
// pairs are chosen by; and whether the clone holds each tip they name, which readTip asks the
// clone for no more.
type gitKept struct {
	bytes     []byte
	commits   bool
	pulls     map[int]bool
	paths     map[string][]string
	headPaths map[string][]string
	tips      map[string]bool
}

// newGitKept is the empty gitKept of a repository no collection before this one read a block of.
func newGitKept() *gitKept {
	return &gitKept{
		pulls: map[int]bool{}, paths: map[string][]string{},
		headPaths: map[string][]string{}, tips: map[string]bool{},
	}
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
			c.counts.Verdicts += len(line.Head.Verdicts)
			for _, verdict := range line.Head.Verdicts {
				if verdict.Conflict {
					c.counts.Conflicts++
				}
			}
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

// takeGit is the blocks of the repository's git file that a collection before this one finished
// and kept (CollectGitDir), and cuts the record back to them, so the blocks this collection keeps
// follow them. This collection writes those bytes into the git file and carries on from the pull
// request after them, with what they carry taken (takeGitLines). A record whose blocks are not
// the first of the file this collection writes, which no collection of this configuration
// writes, is left out whole and the repository is read again, which it says on its standard
// error: a collector that merged every head with the base commits it meets wrote such a record,
// and this one merges the heads a read names alone (readHeads). The merges those blocks record
// are made no more all the same, since their verdicts are git's own (takeVerdictLines).
func (c *collection) takeGit(r *repoReads, pulls []prGit) (*gitKept, error) {
	kept := newGitKept()
	name := rawPath(CollectGitDir, raw.RepoDir(r.name)+".jsonl")
	content, held, err := c.readRecord(name)
	if err != nil || !held {
		return kept, err
	}
	blocks, lines := gitBlocks(content)
	if why := fitsPulls(lines, pulls, c.readHeads(r, pulls)); why != "" {
		fmt.Fprintf(c.stderr(), "collect: the git record of %s holds blocks this collection does not write (%s), "+
			"so it is left out whole and the repository is read again; git's verdict of each merge it records "+
			"stands, so those merges are made no more.\n", r.name, why)
		c.takeVerdictLines(lines)
		blocks, lines = nil, nil
	}
	if len(blocks) < len(content) {
		if err := c.cutRecord(name, blocks); err != nil {
			return nil, err
		}
	}
	c.takeGitLines(lines, kept)
	kept.bytes = blocks
	return kept, nil
}

// fitsPulls says why the blocks the lines hold are not the first blocks of the git file this
// collection writes, "" where they are: each block ending at a done line that names this
// collection's own rule (raw.GitRuleReadHeads), the commits' block first, then the first pull
// requests of this collection's, in its own order, and a verdict at the heads this collection
// merges and at no others (readHeads).
//
// The rule is what tells a block of a collector that merged every head from one of this
// collection's where the verdicts alone cannot: a block whose every head is a head a read
// names, one of them cut short at the bound that collector merged to, holds verdicts where
// this collection holds verdicts and nowhere else. Reading such a block again costs no merge:
// the verdicts it holds are git's own (takeVerdictLines).
func fitsPulls(lines []raw.GitLine, pulls []prGit, reads map[headKey]bool) string {
	at := -1
	for _, line := range lines {
		if line.Kind == raw.GitReadingLine && len(line.Head.Verdicts) > 0 &&
			!reads[headKey{pull: line.PR, sha: line.Head.SHA}] {
			return fmt.Sprintf("#%d's head %s is read against %d base commits, and no read of a merge state "+
				"names that head, so this collection merges it with none of them",
				line.PR, line.Head.SHA, len(line.Head.Verdicts))
		}
		if line.Kind != raw.GitDoneLine {
			continue
		}
		switch {
		case line.Rule != raw.GitRuleReadHeads:
			return fmt.Sprintf("its block %d ends naming the rule %q and not %q, so a collector of another rule "+
				"wrote it", at+2, line.Rule, raw.GitRuleReadHeads)
		case at < 0 && line.PR != 0:
			return "the first block it holds is a pull request's and not the base commits'"
		case at >= 0 && (at >= len(pulls) || pulls[at].number != line.PR):
			return fmt.Sprintf("its block %d is #%d's, which is no block of this collection's own order", at+1, line.PR)
		}
		at++
	}
	return ""
}

// readTip reads the tip a merged pull request's heads are read against, its merge's first
// parent; one that did not merge is read against the branch's last commit of the window, which
// gitNeeds gave it. A tip the phase's own batch already asked the clone about is not asked
// again: that batch answered whether the clone holds it.
func (c *collection) readTip(ctx context.Context, git *cloneReads, pull *prGit) error {
	if pull.merge == "" || pull.tip != "" || !git.given() || !git.holds[pull.merge] {
		return nil
	}
	run := git.clone.read(ctx, nil, "rev-parse", "--verify", pull.merge+"^1")
	tip := strings.TrimSpace(string(run.stdout))
	if run.ok() && raw.IsCommitSHA(tip) {
		pull.tip = tip
		if !git.asked[tip] {
			git.asked[tip] = true
			git.holds[tip] = git.clone.present(ctx, []string{tip})[tip]
		}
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
// which this collection merges with the base commits of its chain; of every other head it
// writes the reading and no verdict. A run decides a read of a merge state on the head the read
// itself names (R2), so a verdict of a head no read reaches is one no rule, seed or slowdown
// can read, and the merges that make it are hours of work thrown away.
//
// A head is one a read reaches where a read of the window's log names it, by the head GitHub
// answered for or the head the record stood at, and where a read names neither, the head
// standing at the moment of the read. A window whose log holds no read of a merge state at all
// is one the reader of the raw directory builds a read for at the end of each stretch of an
// issue's recorded work in which its pull request stood on a head that could conflict with its
// base (raw.StretchEnds), so the heads standing at those ends are the heads its runs read, and
// this collection merges those.
func (c *collection) readHeads(r *repoReads, pulls []prGit) map[headKey]bool {
	reads := make(map[headKey]bool)
	repo := c.windowRepository(r, pulls)
	byNumber := make(map[int]*window.PullRequest, len(repo.PullRequests))
	for i := range repo.PullRequests {
		byNumber[repo.PullRequests[i].Number] = &repo.PullRequests[i]
	}
	reaches := func(pull *window.PullRequest, sha string) {
		if pull != nil && sha != "" {
			reads[headKey{pull: pull.Number, sha: sha}] = true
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
		reaches(pull, sha)
	}
	if len(c.lines.reads) > 0 {
		return reads
	}
	for _, key := range sortedKeys(c.issues) {
		if c.canonicalRepo(c.issues[key].repo) != r.name {
			continue
		}
		for _, end := range c.stretches[key] {
			if pull := repo.PullAt(key, end.Move.At); pull != nil {
				reaches(pull, pull.HeadAt(end.Move.At))
			}
		}
	}
	return reads
}

// windowRepository is the repository as the reading both the reader of the raw directory and
// this collection take of it holds it (window/reading.go): the issue each pull request is of,
// the moment it was opened and its heads in the order the record pushed them. The reader builds
// a read of a merge state at the end of a stretch of an issue's work from the pull request that
// reading gives the issue at that moment and the head it gives that pull request, so a
// collection that reads the same facts the same way names the very same head.
func (c *collection) windowRepository(r *repoReads, pulls []prGit) *window.Repository {
	issues := c.issuesOfPulls(r)
	repo := &window.Repository{PullRequests: make([]window.PullRequest, 0, len(pulls))}
	for _, pull := range pulls {
		of := window.PullRequest{Number: pull.number, Issue: issues[pull.number], Created: r.pulls[pull.number].Created}
		for _, head := range pull.heads {
			of.Heads = append(of.Heads, window.PRHead{SHA: head.SHA, At: head.At, From: head.From})
		}
		repo.PullRequests = append(repo.PullRequests, of)
	}
	return repo
}

// issuesOfPulls is the issue each pull request of the repository is of, by its number, read as
// the reader of the raw directory attributes them: for each issue of the window's project, in
// the order of its key, the pull request each read of a merge state of it names, then each
// move of a pull request to it, which takes the pull request away where it moves to an issue
// outside the project; and, for a pull request none of those names, the issue of the project
// whose branch the head of the pull request stands on.
//
// The reader names beside these the pull request each issue's Dispatch events link, which this
// collection does not hold here.
func (c *collection) issuesOfPulls(r *repoReads) map[int]string {
	issues := map[int]string{}
	reads := map[string][]mergeStateRead{}
	for _, read := range r.reads {
		reads[read.issue] = append(reads[read.issue], read)
	}
	for _, key := range sortedKeys(c.issues) {
		if !c.ofProject(key) {
			continue
		}
		for _, read := range reads[key] {
			if read.number > 0 {
				issues[read.number] = key
			}
		}
		for _, moved := range c.issues[key].attributions {
			if c.canonicalRepo(moved.Repo) != r.name || moved.Number <= 0 {
				continue
			}
			if c.ofProject(moved.To) {
				issues[moved.Number] = moved.To
			} else {
				delete(issues, moved.Number)
			}
		}
	}
	for number, pull := range r.pulls {
		key, named := strings.CutPrefix(pull.HeadRef, "legion/")
		if _, held := issues[number]; !held && named && c.ofProject(key) {
			issues[number] = key
		}
	}
	return issues
}

// ofProject says whether the key is that of an issue of the window's own project that the
// collection read: a pull request of another project's issue is that project's, and the window
// records it as such.
func (c *collection) ofProject(key string) bool {
	project, _, _ := strings.Cut(key, "-")
	_, held := c.issues[key]
	return held && project == c.cfg.Project
}

// readHead is git's reading of one head: its merge base with the tip its verdicts run to, the
// paths it changes since that base, and, for a head a read of a merge state reaches, its
// verdict at each first-parent commit of the base branch after the merge base whose paths share
// one of its own, oldest first, up to the tip (the paths given hold each base commit of the
// window's merges the clone holds, and no other). A head no read reaches is merged with
// nothing, and the reading of it holds its paths, which the pair verdicts are chosen by, and no
// verdict at all.
//
// A merge base, paths or chain git does not give leave the head unread; a verdict git does not
// give ends its verdicts and is a missing input of its own.
func (c *collection) readHead(ctx context.Context, clone *gitClone, pull *prGit, head raw.GitHead,
	reaches bool, paths map[string][]string,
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
	if !reaches {
		return &read, nil, nil
	}
	run = clone.read(ctx, nil, "rev-list", "--first-parent", "--reverse", pull.tip, "^"+head.SHA)
	chain := strings.Fields(string(run.stdout))
	if !run.ok() || slices.ContainsFunc(chain, func(sha string) bool { return !raw.IsCommitSHA(sha) }) {
		return failed(run, pull.tip, "git rev-list of the tip's first parents since the head")
	}
	var bases []string
	for _, base := range chain {
		if touched, known := paths[base]; known && sharePath(touched, changed) {
			bases = append(bases, base)
		}
	}
	pairs := make([]commitPair, 0, len(bases))
	for _, base := range bases {
		pairs = append(pairs, commitPair{one: base, two: head.SHA})
	}
	refused, err := c.mergePairs(ctx, clone, pairs, true)
	if err != nil {
		return nil, nil, err
	}
	var missing []raw.GitMissingFields
	for _, base := range bases {
		pair := commitPair{one: base, two: head.SHA}
		verdict, given := c.verdicts[pair]
		if !given {
			missing = append(missing, missingLine(pull.number, head.SHA, base, raw.GitError, refused[pair],
				"git merge-tree of the head with the base commit"))
			break
		}
		read.Verdicts = append(read.Verdicts, verdict.verdictOf(base))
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
func (c *collection) mergePairs(ctx context.Context, clone *gitClone, pairs []commitPair,
	endAtFirstRefusal bool,
) (map[commitPair]gitRun, error) {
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
			verdict, gave := gitVerdict(run, pair.one)
			if !gave {
				refused[pair] = run
				if endAtFirstRefusal {
					return refused, c.keepVerdicts(batch)
				}
				continue
			}
			c.verdicts[pair] = mergeVerdict{conflict: verdict.Conflict, paths: verdict.PathCount}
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
	asked := askedPairs(pulls, headPaths)
	kept, err := c.takePairs(r, asked)
	if err != nil {
		return err
	}
	lines := kept.lines
	record := rawPath(CollectGitPairsDir, raw.RepoDir(r.name)+".jsonl")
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
// pull requests, the pair of heads it is merged as, and whether it stands past the bound a
// collection merges, for which no merge is made.
type pairRead struct {
	one, two prGit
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
			pair := pairRead{one: one, two: two, heads: commitPair{one: one.stretchHead, two: two.stretchHead},
				past: read >= pairBound}
			if !pair.past {
				read++
			}
			asked = append(asked, pair)
		}
	}
	return asked
}

// pairVerdict is one pair of pull requests as a line of the repository's pairs file: git's
// verdict of the merge of their heads, the reason git gave none, or the pair-bound of a
// repository of more pairs than a collection merges. It counts each verdict it writes.
func (c *collection) pairVerdict(r *repoReads, pair pairRead,
	refusals map[commitPair]pairRefusal,
) (json.RawMessage, error) {
	one, two := pair.one, pair.two
	line := raw.PairVerdictLine{Kind: raw.GitPairKind, PR1: one.number, Head1: one.stretchHead,
		PR2: two.number, Head2: two.stretchHead}
	verdict, given := c.verdicts[pair.heads]
	switch {
	case pair.past:
		line.Kind, line.Reason = raw.GitPairMissingKind, raw.GitPairBoundReason
		line.Detail = fmt.Sprintf("the repository has more than the %d pairs a collection merges", pairBound)
	case !given:
		refusal := refusals[pair.heads]
		line.Kind = raw.GitPairMissingKind
		line.Reason, line.Detail = cmp.Or(refusal.reason, raw.GitError), refusal.detail
	default:
		line.Conflict, line.PathCount = verdict.conflict, verdict.paths
		c.counts.Pairs++
		if verdict.conflict {
			c.counts.PairConflicts++
		}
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
// before this one merged and kept (CollectGitPairsDir), and cuts the record back to them, so the
// batches this collection keeps follow them. It takes git's verdict of each pair they hold, so
// this collection merges none of those pairs again, and counts them as merged. A record whose
// pairs are not the first of this collection's, which no collection of this configuration
// writes, is left out whole and every pair is merged.
func (c *collection) takePairs(r *repoReads, asked []pairRead) (*pairKept, error) {
	kept := &pairKept{refusals: map[commitPair]pairRefusal{}}
	name := rawPath(CollectGitPairsDir, raw.RepoDir(r.name)+".jsonl")
	content, held, err := c.readRecord(name)
	if err != nil || !held {
		return kept, err
	}
	whole, verdicts := pairLines(content)
	if !fitsPairs(verdicts, asked) {
		whole, verdicts = nil, nil
	}
	if len(whole) < len(content) {
		if err := c.cutRecord(name, whole); err != nil {
			return nil, err
		}
	}
	kept.lines = linesOf(whole)
	for _, verdict := range verdicts {
		pair := commitPair{one: verdict.Head1, two: verdict.Head2}
		switch {
		case verdict.Kind == raw.GitPairKind:
			c.verdicts[pair] = mergeVerdict{conflict: verdict.Conflict, paths: verdict.PathCount}
			c.counts.Pairs++
			if verdict.Conflict {
				c.counts.PairConflicts++
			}
		case verdict.Reason != raw.GitPairBoundReason:
			kept.refusals[pair] = pairRefusal{reason: verdict.Reason, detail: verdict.Detail}
		}
	}
	return kept, nil
}

// fitsPairs says whether the verdicts are the first lines of the pairs file this collection
// writes: one for each of the first pairs of pull requests it asks git for, in its own order.
func fitsPairs(verdicts []raw.PairVerdictLine, asked []pairRead) bool {
	if len(verdicts) > len(asked) {
		return false
	}
	for at, verdict := range verdicts {
		pair := asked[at]
		if verdict.PR1 != pair.one.number || verdict.PR2 != pair.two.number ||
			verdict.Head1 != pair.one.stretchHead || verdict.Head2 != pair.two.stretchHead {
			return false
		}
	}
	return true
}
