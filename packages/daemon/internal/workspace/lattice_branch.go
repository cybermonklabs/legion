package workspace

import (
	"fmt"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/core/jjrevset"
)

func (s WorkingCopyStart) prepareLattice(run func(...string) (string, error), git, jj string, issue, task Workspace) (StartedAt, error) {
	r := jjRead{run: run, jj: jj, dir: issue.Dir, lattice: true}
	url := GitHubURL(issue.Repo)
	remotes, err := r.run(r.command("git", "remote", "list", "--ignore-working-copy", "--color=never", "-R", r.dir)...)
	if err != nil {
		return StartedAt{}, err
	}
	var origin []string
	for _, line := range OutputLines(remotes) {
		if strings.HasPrefix(line, "origin ") {
			origin = append(origin, strings.TrimPrefix(line, "origin "))
		}
	}
	if len(origin) != 1 || origin[0] != url {
		return StartedAt{}, fmt.Errorf("origin must fetch and push only to %s", url)
	}
	gitRemote := func(args ...string) (string, error) {
		return run(append([]string{git}, args...)...)
	}
	ref := "refs/heads/" + s.Branch
	var baseRef string
	if s.Base != "" {
		baseRef = "refs/heads/" + s.Base
	}
	old, baseTip, err := originStartTips(func(args ...string) (string, error) {
		args[1] = url
		return gitRemote(args...)
	}, ref, baseRef)
	if err != nil || (old != "" && s.Base == "") {
		return StartedAt{}, err
	}
	base := s.Base
	var at string
	if s.From != "" {
		at, err = r.latticeStartRevision(s.From)
	} else {
		if baseTip == "" {
			base, err = latticeDefaultBranch(gitRemote, url)
			if err != nil {
				return StartedAt{}, err
			}
		}
		if err := r.fetchLatticeRef(base); err != nil {
			return StartedAt{}, err
		}
		at, err = r.latticeCommit(jjrevset.Origin(base))
	}
	if err != nil {
		return StartedAt{}, err
	}
	keptHead := at
	if s.MergedHead != "" {
		keptHead, err = r.latticeStartRevision(s.MergedHead)
		if err != nil {
			return StartedAt{}, fmt.Errorf("resolve the merged head: %w", err)
		}
	}
	var prepare func() error
	if old == "" {
		prepare = func() error {
			_, err := r.run(r.command("git", "push", "--remote", "origin", "--named", s.Branch+"="+byCommitID(at), "--ignore-working-copy", "-R", r.dir)...)
			return err
		}
	} else {
		if err := r.fetchLatticeRef(s.Branch); err != nil {
			return StartedAt{}, err
		}
		previous, err := r.latticeCommit(jjrevset.Origin(s.Branch))
		if err != nil {
			return StartedAt{}, err
		}
		if previous != at {
			ancestry := byCommitID(previous) + " & ::" + byCommitID(keptHead)
			merged, err := r.run(r.command("log", "-r", ancestry, "-T", "commit_id", "--no-graph", "--ignore-working-copy", "-R", r.dir)...)
			if err != nil {
				return StartedAt{}, err
			}
			if merged == previous {
				prepare = func() error { return r.moveLatticeBookmark(s.Branch, previous, at) }
			}
		}
	}
	if task.TaskCopy {
		return StartedAt{}, prepare()
	}
	if s.Base == "" {
		base = ""
	}
	started, err := startAtBranch(run, jj, issue.Dir, s.Branch, base, keptHead, at, prepare)
	if err == nil {
		started.Base = base
	}
	return started, err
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
	return "", fmt.Errorf("origin %s reported no default branch", url)
}

func (r jjRead) fetchLatticeRef(branch string) error {
	_, err := r.run(r.command("git", "fetch", "--remote", "origin", "--branch", exactName(branch), "--ignore-working-copy", "-R", r.dir)...)
	return err
}

func (r jjRead) latticeStartRevision(revision string) (string, error) {
	if commitID.MatchString(revision) {
		if len(revision) == 40 {
			mapped, err := r.mapLatticeIDs("git", []string{revision})
			if err != nil {
				return "", err
			}
			if mapped[0] == "" {
				return "", fmt.Errorf("GitHub commit %s has no corresponding Lattice commit", revision)
			}
			revision = mapped[0]
		}
		revision = byCommitID(revision)
	}
	return r.latticeCommit(revision)
}

func (r jjRead) latticeCommit(revision string) (string, error) {
	out, err := r.run(r.command("log", "-r", "exactly("+revision+", 1)", "-T", "commit_id", "--no-graph", "--ignore-working-copy", "-R", r.dir)...)
	if err != nil {
		return "", err
	}
	if !commitID.MatchString(out) || len(out) != 64 {
		return "", fmt.Errorf("jj answered %q for %s, not one Lattice commit id", out, revision)
	}
	return out, nil
}

func (r jjRead) moveLatticeBookmark(branch, previous, target string) error {
	pinned, err := r.pinLatticeOperation()
	if err != nil {
		return err
	}
	local := "bookmarks(" + exactName(branch) + ")"
	out, err := pinned.run(pinned.command("log", "-r", local, "-T", `commit_id ++ "\n"`, "--no-graph", "--ignore-working-copy", "-R", r.dir)...)
	if err != nil {
		return err
	}
	if out != "" && out != previous && out != target {
		return fmt.Errorf("the local bookmark %s has work outside the published branch: %s", branch, out)
	}
	if out != target {
		if _, err := pinned.run(pinned.command("bookmark", "set", branch, "-r", byCommitID(target), "--allow-backwards", "--ignore-working-copy", "-R", r.dir)...); err != nil {
			return err
		}
		pinned, err = r.pinLatticeOperation()
		if err != nil {
			return err
		}
	}
	head, err := pinned.latticeCommit(jjrevset.Origin(branch))
	if err != nil {
		return err
	}
	if head != previous {
		return fmt.Errorf("origin's %s moved from %s to %s during the branch reset", branch, previous, head)
	}
	current, err := pinned.latticeCommit(local)
	if err != nil {
		return err
	}
	if current != target {
		return fmt.Errorf("the local bookmark %s moved from %s to %s during the branch reset", branch, target, current)
	}
	_, err = pinned.run(pinned.command("git", "push", "--remote", "origin", "--bookmark", branch, "--ignore-working-copy", "-R", r.dir)...)
	return err
}

func (r jjRead) pinLatticeOperation() (jjRead, error) {
	id, err := r.run(r.command("op", "log", "--limit", "1", "--no-graph", "-T", "id", "--ignore-working-copy", "-R", r.dir)...)
	if err != nil {
		return jjRead{}, err
	}
	if !operationID.MatchString(id) {
		return jjRead{}, fmt.Errorf("jj answered %q for the current operation id", id)
	}
	r.global = append([]string{"--at-operation", id}, r.global...)
	return r, nil
}
