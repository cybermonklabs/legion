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
// git file merges nothing of it again: the file holds every reading the pairs rest on.
func (c *collection) readRepositoryGit(ctx context.Context, r *repoReads) error {
	pulls, commits := c.gitNeeds(r)
	if len(pulls) == 0 && len(commits) == 0 {
		return nil
	}
	reused, err := c.reuseGit(ctx, r, pulls)
	if err != nil || reused {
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
	}
	// The lines go into the file as they are made, so that no whole file of a repository's
	// git readings stands in memory.
	out, err := c.open(rawPath(raw.RawGitDir, raw.RepoDir(r.name)+".jsonl"))
	if err != nil {
		return err
	}
	headPaths, err := c.writeGit(ctx, r, out, git, pulls)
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
func (c *collection) writeGit(ctx context.Context, r *repoReads, out *rawFile, git *cloneReads,
	pulls []prGit,
) (map[string][]string, error) {
	noClone := fmt.Sprintf("no clone of %s was given, so git read nothing of it", r.name)

	// The commits' block: the paths each base commit changes against its first parent, which the
	// verdicts of the heads are chosen by.
	paths := map[string][]string{}
	headPaths := map[string][]string{}
	add := func(value any) error {
		line, err := json.Marshal(value)
		if err != nil {
			return fmt.Errorf("collect: encode a git line of %s: %w", r.name, err)
		}
		if err := out.write(line); err != nil {
			return err
		}
		return out.write(newline)
	}
	// The paths of a commit the walks of two branches share are read once: the file holds the
	// commit under each branch all the same, from that one reading.
	read := map[string]gitRun{}
	for _, merge := range r.merges {
		switch {
		case !git.holds[merge.SHA]:
			detail := noClone
			if git.given() {
				detail = "the clone does not hold the commit, and a collection asks the remote for nothing"
			}
			if err := add(raw.GitMissingFields{Kind: raw.GitMissingLine, Reason: raw.GitBaseUnreachable, Base: merge.SHA, Detail: detail}); err != nil {
				return nil, err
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
					return nil, err
				}
				continue
			}
			paths[merge.SHA] = changed
			if err := add(raw.GitCommitFields{Kind: raw.GitCommitLine, SHA: merge.SHA, Paths: changed}); err != nil {
				return nil, err
			}
		}
	}
	if err := add(raw.GitDoneFields{Kind: raw.GitDoneLine}); err != nil {
		return nil, err
	}

	// Each pull request's block: its heads, git's reading of each, and what git did not give.
	for i := range pulls {
		pull := &pulls[i]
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
			reading, missing := c.readHead(ctx, git.clone, pull, head, paths)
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
		if err := add(raw.GitDoneFields{Kind: raw.GitDoneLine, PR: pull.number}); err != nil {
			return nil, err
		}
	}
	return headPaths, nil
}

// reuseGit takes the repository's git file where a resume's directory holds it: the readings it
// holds are the ones git gave, so the heads, the verdicts and the conflicts it counts are those
// readings', and the paths of each head are what the pair verdicts are chosen by. The pairs file
// is taken with it where the directory holds that too; a directory that holds the git file alone
// stopped between the two, and the pairs are merged. It says whether it took the git file.
func (c *collection) reuseGit(ctx context.Context, r *repoReads, pulls []prGit) (bool, error) {
	lines, reused, err := c.reuseLines(rawPath(raw.RawGitDir, raw.RepoDir(r.name)+".jsonl"))
	if err != nil || !reused {
		return false, err
	}
	headPaths := map[string][]string{}
	for at, line := range lines {
		read, err := raw.ParseGitLine(line)
		if err != nil {
			return false, fmt.Errorf("collect: the git line %d of %s of the collection before this one: %w",
				at+1, r.name, err)
		}
		switch read.Kind {
		case raw.GitPullLine:
			c.counts.Heads += read.Heads
		case raw.GitReadingLine:
			headPaths[read.Head.SHA] = read.Head.Paths
			c.counts.Verdicts += len(read.Head.Verdicts)
			for _, verdict := range read.Head.Verdicts {
				if verdict.Conflict {
					c.counts.Conflicts++
				}
			}
		}
	}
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
	return true, c.readPairs(ctx, r, c.clone(dir), pulls, headPaths)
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

// readHead is git's reading of one head: its merge base with the tip its verdicts run to, the
// paths it changes since that base, and its verdict at each first-parent commit of the base
// branch after the merge base up to the tip whose paths share one of its own, oldest first (the
// paths given hold each base commit of the window's merges the clone holds, and no other). A
// merge base, paths or chain git does not give leave the head unread; a verdict git does not
// give ends its verdicts and is a missing input of its own.
func (c *collection) readHead(ctx context.Context, clone *gitClone, pull *prGit, head raw.GitHead,
	paths map[string][]string,
) (*raw.GitHead, []raw.GitMissingFields) {
	failed := func(run gitRun, base, what string) (*raw.GitHead, []raw.GitMissingFields) {
		return nil, []raw.GitMissingFields{missingLine(pull.number, head.SHA, base, raw.GitError, run, what)}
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
	run = clone.read(ctx, nil, "rev-list", "--first-parent", "--reverse", pull.tip, "^"+head.SHA)
	chain := strings.Fields(string(run.stdout))
	if !run.ok() || slices.ContainsFunc(chain, func(sha string) bool { return !raw.IsCommitSHA(sha) }) {
		return failed(run, pull.tip, "git rev-list of the tip's first parents since the head")
	}
	read := raw.GitHead{SHA: head.SHA, At: head.At, From: head.From, Tip: pull.tip, MergeBase: mergeBase, Paths: changed}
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
	refused := c.mergePairs(ctx, clone, pairs, true)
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
	return &read, missing
}

// mergePairs has git's verdict of each pair of commits of pairs, in order, kept (verdicts): up
// to gitMergeBatch of them from one merge-tree reading its merges from stdin, and each pair a
// batch gave no verdict for merged by a command of its own, so a kill or a refusal names the
// merge it would name were every merge a command of its own. A pair this collection has merged
// already is merged no more. It answers the run of each pair git gave no verdict for, by that
// pair; where endAtFirstRefusal, it stops at the first of them, so that a head's verdicts end
// where git's reading of its chain ended rather than carrying on past it.
func (c *collection) mergePairs(ctx context.Context, clone *gitClone, pairs []commitPair,
	endAtFirstRefusal bool,
) map[commitPair]gitRun {
	refused := map[commitPair]gitRun{}
	seen := map[commitPair]bool{}
	var left []commitPair
	for _, pair := range pairs {
		if _, held := c.verdicts[pair]; held || seen[pair] {
			continue
		}
		seen[pair] = true
		left = append(left, pair)
	}
	for len(left) > 0 {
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
					return refused
				}
				continue
			}
			c.verdicts[pair] = mergeVerdict{conflict: verdict.Conflict, paths: verdict.PathCount}
		}
		left = left[len(batch):]
	}
	return refused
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
func (c *collection) readPairs(ctx context.Context, r *repoReads, clone *gitClone, pulls []prGit,
	headPaths map[string][]string,
) error {
	if clone == nil {
		return nil
	}
	// Each pair of pull requests whose verdict the file holds, in its order: those past the
	// bound, which no merge is made for, and the pair of heads each of the others is merged as.
	type pairRead struct {
		one, two prGit
		heads    commitPair
		past     bool
	}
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
	merged := make([]commitPair, 0, len(asked))
	for _, pair := range asked {
		if !pair.past {
			merged = append(merged, pair.heads)
		}
	}
	refused := c.mergePairs(ctx, clone, merged, false)

	lines := []json.RawMessage{}
	add := func(line raw.PairVerdictLine) error {
		element, err := json.Marshal(line)
		if err != nil {
			return fmt.Errorf("collect: encode a pair verdict of %s: %w", r.name, err)
		}
		lines = append(lines, element)
		return nil
	}
	for _, pair := range asked {
		one, two := pair.one, pair.two
		if pair.past {
			if err := add(raw.PairVerdictLine{Kind: raw.GitPairMissingKind, PR1: one.number, Head1: one.stretchHead,
				PR2: two.number, Head2: two.stretchHead, Reason: raw.GitPairBoundReason,
				Detail: fmt.Sprintf("the repository has more than the %d pairs a collection merges", pairBound)}); err != nil {
				return err
			}
			continue
		}
		verdict, given := c.verdicts[pair.heads]
		if !given {
			run := refused[pair.heads]
			if err := add(raw.PairVerdictLine{Kind: raw.GitPairMissingKind, PR1: one.number, Head1: one.stretchHead,
				PR2: two.number, Head2: two.stretchHead, Reason: cmp.Or(run.killed, raw.GitError),
				Detail: strings.TrimSpace(fmt.Sprintf("git merge-tree of the two heads exited %d: %s",
					run.code, stderrSummary(run.stderr)))}); err != nil {
				return err
			}
			continue
		}
		c.counts.Pairs++
		if verdict.conflict {
			c.counts.PairConflicts++
		}
		if err := add(raw.PairVerdictLine{Kind: raw.GitPairKind, PR1: one.number, Head1: one.stretchHead,
			PR2: two.number, Head2: two.stretchHead, Conflict: verdict.conflict, PathCount: verdict.paths}); err != nil {
			return err
		}
	}
	if len(lines) == 0 {
		return nil
	}
	return c.putLines(rawPath(raw.RawGitPairsDir, raw.RepoDir(r.name)+".jsonl"), lines, true)
}
