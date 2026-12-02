package collect

import (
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
		asked := slices.Clone(commits)
		for _, pull := range pulls {
			for _, head := range pull.heads {
				asked = append(asked, head.SHA)
			}
		}
		held := map[string]bool{}
		if dir, holds := c.gitDir(repo.name); holds {
			held = c.clone(dir).present(ctx, slices.Compact(slices.Sorted(slices.Values(asked))))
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
	pulls := make([]prGit, 0, len(r.numbers))
	for _, number := range r.numbers {
		pull := r.pulls[number]
		var reads []headRead
		for _, read := range r.reads {
			if read.number != number {
				continue
			}
			for _, sha := range []string{read.headSHA, read.recordedHead} {
				if commitSHA.MatchString(sha) {
					reads = append(reads, headRead{sha: sha, at: read.at})
				}
			}
		}
		git := prGit{number: number, base: pull.BaseRef, heads: selectHeads(r.timelines[number], reads, c.reach, c.end)}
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
// pull requests whose stretches and paths meet.
func (c *collection) readRepositoryGit(ctx context.Context, r *repoReads) error {
	pulls, commits := c.gitNeeds(r)
	if len(pulls) == 0 && len(commits) == 0 {
		return nil
	}
	dir, holdsClone := c.gitDir(r.name)
	var clone *gitClone
	held := map[string]bool{}
	if holdsClone {
		clone = c.clone(dir)
		asked := slices.Clone(commits)
		for _, pull := range pulls {
			for _, head := range pull.heads {
				asked = append(asked, head.SHA)
			}
		}
		slices.Sort(asked)
		held = clone.present(ctx, slices.Compact(asked))
	}
	noClone := fmt.Sprintf("no clone of %s was given, so git read nothing of it", r.name)

	// The commits' block: the paths each base commit changes against its first parent, which the
	// verdicts of the heads are chosen by.
	paths := map[string][]string{}
	lines := []json.RawMessage{}
	add := func(value any) error {
		line, err := json.Marshal(value)
		if err != nil {
			return fmt.Errorf("collect: encode a git line of %s: %w", r.name, err)
		}
		lines = append(lines, line)
		return nil
	}
	for _, merge := range r.merges {
		switch {
		case !held[merge.SHA]:
			detail := noClone
			if holdsClone {
				detail = "the clone does not hold the commit, and a collection asks the remote for nothing"
			}
			if err := add(gitMissingLine{Kind: raw.GitMissingLine, Reason: raw.GitBaseUnreachable, Base: merge.SHA, Detail: detail}); err != nil {
				return err
			}
		default:
			run := clone.read(ctx, nil, "diff-tree", "-r", "--no-commit-id", "--name-only", "-z", "--root", merge.SHA)
			changed, gave := gitPaths(run)
			if !gave {
				if err := add(missingLine(0, "", merge.SHA, raw.GitError, run, "git diff-tree of the base commit")); err != nil {
					return err
				}
				continue
			}
			paths[merge.SHA] = changed
			if err := add(gitCommitLine{Kind: raw.GitCommitLine, SHA: merge.SHA, Paths: changed}); err != nil {
				return err
			}
		}
	}
	if err := add(gitDoneLine{Kind: raw.GitDoneLine}); err != nil {
		return err
	}

	// Each pull request's block: its heads, git's reading of each, and what git did not give.
	headPaths := map[string][]string{}
	for i := range pulls {
		pull := &pulls[i]
		if err := add(gitPullLine{Kind: raw.GitPullLine, PR: pull.number, Merge: pull.merge, Base: pull.base,
			BaseChanges: orEmpty(pull.baseChanges), Heads: len(pull.heads)}); err != nil {
			return err
		}
		for _, head := range pull.heads {
			if err := add(gitHeadLine{Kind: raw.GitHeadLine, PR: pull.number, SHA: head.SHA, At: head.At, From: head.From}); err != nil {
				return err
			}
		}
		if err := c.readTip(ctx, clone, holdsClone, held, pull); err != nil {
			return err
		}
		for _, head := range pull.heads {
			if !held[head.SHA] {
				detail := noClone
				if holdsClone {
					detail = "the clone does not hold the head, and a collection asks the remote for nothing"
				}
				if err := add(gitMissingLine{Kind: raw.GitMissingLine, PR: pull.number, Head: head.SHA,
					Reason: raw.GitHeadUnreachable, Detail: detail}); err != nil {
					return err
				}
				continue
			}
			if pull.tip == "" || !held[pull.tip] {
				detail := noClone
				if holdsClone {
					detail = "the clone does not hold the tip the head's verdicts run to"
				}
				if err := add(gitMissingLine{Kind: raw.GitMissingLine, PR: pull.number, Head: head.SHA, Base: pull.tip,
					Reason: raw.GitBaseUnreachable, Detail: detail}); err != nil {
					return err
				}
				continue
			}
			reading, missing := c.readHead(ctx, clone, pull, head, paths)
			if reading != nil {
				headPaths[head.SHA] = reading.Paths
				if err := add(gitReadingLine{Kind: raw.GitReadingLine, PR: pull.number, SHA: reading.SHA, Tip: reading.Tip,
					MergeBase: reading.MergeBase, Paths: reading.Paths,
					Verdicts: orEmpty(reading.Verdicts)}); err != nil {
					return err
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
					return err
				}
			}
		}
		c.counts.Heads += len(pull.heads)
		if err := add(gitDoneLine{Kind: raw.GitDoneLine, PR: pull.number}); err != nil {
			return err
		}
	}
	if err := c.putLines(rawPath(raw.RawGitDir, repoDir(r.name)+".jsonl"), lines, true); err != nil {
		return err
	}
	return c.readPairs(ctx, r, clone, pulls, headPaths)
}

// readTip reads the tip a merged pull request's heads are read against, its merge's first
// parent; one that did not merge is read against the branch's last commit of the window, which
// gitNeeds gave it.
func (c *collection) readTip(ctx context.Context, clone *gitClone, holdsClone bool, held map[string]bool, pull *prGit) error {
	if pull.merge == "" || pull.tip != "" || !holdsClone || !held[pull.merge] {
		return nil
	}
	run := clone.read(ctx, nil, "rev-parse", "--verify", pull.merge+"^1")
	tip := strings.TrimSpace(string(run.stdout))
	if run.ok() && commitSHA.MatchString(tip) {
		pull.tip = tip
		held[tip] = clone.present(ctx, []string{tip})[tip]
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
) (*raw.GitHead, []gitMissingLine) {
	failed := func(run gitRun, base, what string) (*raw.GitHead, []gitMissingLine) {
		return nil, []gitMissingLine{missingLine(pull.number, head.SHA, base, raw.GitError, run, what)}
	}
	run := clone.read(ctx, nil, "merge-base", head.SHA, pull.tip)
	mergeBase := strings.TrimSpace(string(run.stdout))
	if !run.ok() || !commitSHA.MatchString(mergeBase) {
		return failed(run, pull.tip, "git merge-base of the head and its tip")
	}
	run = clone.read(ctx, nil, "diff", "--no-renames", "--name-only", "-z", mergeBase, head.SHA)
	changed, gave := gitPaths(run)
	if !gave {
		return failed(run, mergeBase, "git diff of the head since its merge base")
	}
	run = clone.read(ctx, nil, "rev-list", "--first-parent", "--reverse", pull.tip, "^"+head.SHA)
	chain := strings.Fields(string(run.stdout))
	if !run.ok() || slices.ContainsFunc(chain, func(sha string) bool { return !commitSHA.MatchString(sha) }) {
		return failed(run, pull.tip, "git rev-list of the tip's first parents since the head")
	}
	read := raw.GitHead{SHA: head.SHA, At: head.At, From: head.From, Tip: pull.tip, MergeBase: mergeBase, Paths: changed}
	var missing []gitMissingLine
	for _, base := range chain {
		touched, known := paths[base]
		if !known || !sharePath(touched, changed) {
			continue
		}
		run := clone.merge(ctx, base, head.SHA)
		verdict, gave := gitVerdict(run, base)
		if !gave {
			missing = append(missing, missingLine(pull.number, head.SHA, base, raw.GitError, run,
				"git merge-tree of the head with the base commit"))
			break
		}
		read.Verdicts = append(read.Verdicts, verdict)
	}
	return &read, missing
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
func (c *collection) readPairs(ctx context.Context, r *repoReads, clone *gitClone, pulls []prGit,
	headPaths map[string][]string,
) error {
	if clone == nil {
		return nil
	}
	lines := []json.RawMessage{}
	add := func(line raw.PairVerdictLine) error {
		element, err := json.Marshal(line)
		if err != nil {
			return fmt.Errorf("collect: encode a pair verdict of %s: %w", r.name, err)
		}
		lines = append(lines, element)
		return nil
	}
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
			if read >= pairBound {
				if err := add(raw.PairVerdictLine{Kind: raw.GitPairMissingKind, PR1: one.number, Head1: one.stretchHead,
					PR2: two.number, Head2: two.stretchHead, Reason: raw.GitPairBoundReason,
					Detail: fmt.Sprintf("the repository has more than the %d pairs a collection merges", pairBound)}); err != nil {
					return err
				}
				continue
			}
			read++
			run := clone.merge(ctx, one.stretchHead, two.stretchHead)
			verdict, gave := gitVerdict(run, one.stretchHead)
			if !gave {
				if err := add(raw.PairVerdictLine{Kind: raw.GitPairMissingKind, PR1: one.number, Head1: one.stretchHead,
					PR2: two.number, Head2: two.stretchHead, Reason: cmpOr(run.killed, raw.GitError),
					Detail: strings.TrimSpace(fmt.Sprintf("git merge-tree of the two heads exited %d: %s",
						run.code, stderrSummary(run.stderr)))}); err != nil {
					return err
				}
				continue
			}
			c.counts.Pairs++
			if verdict.Conflict {
				c.counts.PairConflicts++
			}
			if err := add(raw.PairVerdictLine{Kind: raw.GitPairKind, PR1: one.number, Head1: one.stretchHead,
				PR2: two.number, Head2: two.stretchHead, Conflict: verdict.Conflict, PathCount: verdict.PathCount}); err != nil {
				return err
			}
		}
	}
	if len(lines) == 0 {
		return nil
	}
	return c.putLines(rawPath(raw.RawGitPairsDir, repoDir(r.name)+".jsonl"), lines, true)
}
