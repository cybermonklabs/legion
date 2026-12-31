package workspace

import (
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/commitid"
)

func (s WorkingCopyStart) prepareLattice(run func(...string) (string, error), git, jj string, issue, task Workspace) (StartedAt, error) {
	r := jjRead{run: run, jj: jj, dir: issue.Dir, lattice: true}
	if !s.AuthorizedRepository.IsZero() && s.AuthorizedRepository != issue.Repo {
		return StartedAt{}, fmt.Errorf("the Lattice workspace does not name the authorized repository %s", s.AuthorizedRepository)
	}
	url := GitHubURL(issue.Repo)
	gitRemote := func(args ...string) (string, error) { return run(append([]string{git}, args...)...) }
	ref := "refs/heads/" + s.Branch
	var baseRef string
	if s.Base != "" {
		baseRef = "refs/heads/" + s.Base
	}
	old, baseTip, err := originStartTips(func(args ...string) (string, error) {
		args[1] = url
		return gitRemote(args...)
	}, ref, baseRef)
	if err != nil || old != "" && s.Base == "" {
		return StartedAt{}, err
	}
	base := s.Base
	var target string
	if s.From != "" {
		target, err = r.latticeStartRevision(s.From)
	} else {
		if baseTip == "" {
			base, err = latticeDefaultBranch(gitRemote, url)
			if err != nil {
				return StartedAt{}, err
			}
		}
		if _, err := run(jj, "lattice", "fetch", "--ignore-working-copy", "-R", issue.Dir); err != nil {
			return StartedAt{}, err
		}
		target, err = r.latticeCommit(latticeRow(base))
	}
	if err != nil {
		return StartedAt{}, err
	}
	kept := target
	if s.MergedHead != "" {
		kept, err = r.latticeStartRevision(s.MergedHead)
		if err != nil {
			return StartedAt{}, fmt.Errorf("resolve the merged head: %w", err)
		}
	}
	lease := "absent"
	var previous string
	if old != "" {
		if _, err := run(jj, "lattice", "fetch", "--ignore-working-copy", "-R", issue.Dir); err != nil {
			return StartedAt{}, err
		}
		previous, err = r.latticeStartRevision(old)
		if err != nil {
			return StartedAt{}, err
		}
		merged, err := r.latticeRun("log", "-r", byCommitID(previous)+" & ::"+byCommitID(kept), "-T", "commit_id", "--no-graph")
		if err != nil {
			return StartedAt{}, err
		}
		if previous != target && merged == previous {
			lease = old
		} else {
			target = previous
		}
	}
	if task.TaskCopy {
		_, err := r.latticePublishBranch(s.Branch, lease, target)
		return StartedAt{}, err
	}
	before, err := run(jj, "log", "-r", "@", "--no-graph", "-T", startedAtTemplate, "--color=never", "-R", issue.Dir)
	if err != nil {
		return StartedAt{}, err
	}
	from, parents, ok := strings.Cut(before, "|")
	if !ok || len(from) != 64 || !commitid.Valid(from) {
		return StartedAt{}, fmt.Errorf("jj did not report the working copy commit and its parents")
	}
	if work, err := r.latticeRun("log", "-r", leftBehindRevset(kept), "--no-graph", "-T", `commit_id ++ "\n"`); err != nil {
		return StartedAt{}, err
	} else if parents != target && work != "" {
		return StartedAt{}, leftBehind(issue.Dir, OutputLines(work))
	}
	local, err := r.latticeRun("log", "-r", "bookmarks("+exactName(s.Branch)+")", "--no-graph", "-T", `commit_id ++ "\n"`)
	if err != nil {
		return StartedAt{}, err
	}
	if local = strings.TrimSpace(local); local != "" && local != previous && local != target {
		return StartedAt{}, fmt.Errorf("the local bookmark %s has work outside the published branch: %s", s.Branch, local)
	}
	if target != previous {
		head, err := r.latticePublishBranch(s.Branch, lease, target)
		if err != nil {
			return StartedAt{}, err
		}
		target, err = r.latticeStartRevision(head)
		if err != nil {
			return StartedAt{}, err
		}
	}
	if local != target {
		if _, err := r.latticeRun("bookmark", "set", s.Branch, "-r", byCommitID(target), "--allow-backwards"); err != nil {
			return StartedAt{}, err
		}
	}
	started := StartedAt{From: from, At: target}
	if s.Base != "" {
		started.Base = base
		ahead, err := r.latticeRun("log", "-r", latticeRow(base)+" ~ ::"+byCommitID(target), "--limit", "1", "--no-graph", "-T", "commit_id")
		if err != nil {
			return StartedAt{}, err
		}
		started.BehindBase = ahead != ""
	}
	if parents == target {
		return started, nil
	}
	again, err := run(jj, "log", "-r", sinceFirstRead(kept, parents), "--no-graph", "-T", `commit_id ++ "\n"`, "--color=never", "-R", issue.Dir)
	if err != nil {
		return StartedAt{}, err
	}
	if work := OutputLines(again); len(work) > 0 {
		return StartedAt{}, leftBehind(issue.Dir, work)
	}
	if _, err := run(jj, "new", byCommitID(target), "--color=never", "-R", issue.Dir); err != nil {
		return StartedAt{}, err
	}
	started.Moved = true
	return started, nil
}

func latticeDefaultBranch(gitRemote func(...string) (string, error), url string) (string, error) {
	printed, err := gitRemote("ls-remote", "--symref", url, "HEAD")
	if err != nil {
		return "", err
	}
	for _, line := range OutputLines(printed) {
		value, ref, _ := strings.Cut(line, "\t")
		if name, ok := strings.CutPrefix(value, "ref: refs/heads/"); ok && ref == "HEAD" && name != "" {
			return name, nil
		}
	}
	return "", fmt.Errorf("GitHub reported no default branch for %s", url)
}

func (r jjRead) latticeRun(args ...string) (string, error) {
	return r.run(r.command(append(args, "--ignore-working-copy", "-R", r.dir)...)...)
}

func (r jjRead) latticePublishBranch(branch, lease, target string) (string, error) {
	out, err := r.latticeRun("lattice", "publish", "--branch", branch, "--expect-git-head", lease, "-r", byCommitID(target))
	if err != nil {
		return "", err
	}
	head := strings.TrimSpace(out)
	if len(head) != 40 || !commitid.Valid(head) {
		return "", fmt.Errorf("jj lattice publish returned no full GitHub head for %s", branch)
	}
	return head, nil
}

func (r jjRead) latticeStartRevision(revision string) (string, error) {
	if len(revision) == 40 && commitid.Valid(revision) {
		ids, err := r.nativeMergedHeads([]string{revision})
		if err != nil {
			return "", err
		}
		if len(ids) == 0 {
			return "", fmt.Errorf("GitHub commit %s has no corresponding Lattice commit", revision)
		}
		revision = byCommitID(ids[len(ids)-1])
	} else if len(revision) == 64 && commitid.Valid(revision) {
		revision = byCommitID(revision)
	}
	return r.latticeCommit(revision)
}

func (r jjRead) latticeCommit(revision string) (string, error) {
	out, err := r.latticeRun("log", "-r", "exactly("+revision+", 1)", "-T", "commit_id", "--no-graph")
	if err != nil {
		return "", err
	}
	if !commitid.Valid(out) || len(out) != 64 {
		return "", fmt.Errorf("jj answered %q for %s, not one Lattice commit id", out, revision)
	}
	return out, nil
}
