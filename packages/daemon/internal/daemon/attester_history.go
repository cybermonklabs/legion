package daemon

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (w *workflowRuntime) readOwnerImplementationBase(ctx context.Context, recorded ghrepo.Repository, branch, fallback string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, branchRowTimeout)
	defer cancel()
	github, repo, err := w.servedClient(ctx, recorded)
	if err != nil {
		return "", err
	}
	head, err := ghbranch.Head(ctx, github, repo, branch)
	if !ghbranch.NoBranch(err) {
		return head, err
	}
	if fallback == "" {
		return "", nil
	}
	return ghbranch.Head(ctx, github, repo, fallback)
}

func (w *workflowRuntime) compareAttesterHistory(ctx context.Context, recorded ghrepo.Repository, history record.AttesterHistory) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, branchRowTimeout)
	defer cancel()
	github, repo, err := w.servedClient(ctx, recorded)
	if err != nil {
		return false, err
	}
	return compareHistory(ctx, w.gitPath, github, repo, history)
}

func compareHistory(ctx context.Context, gitPath string, github githubrest.Client, repo ghrepo.Repository, history record.AttesterHistory) (bool, error) {
	base := history.Base
	var baseHead string
	var err error
	if base != "" {
		baseHead, err = ghbranch.Head(ctx, github, repo, base)
	}
	if base == "" || ghbranch.NoBranch(err) {
		// A pull request can keep the name of a base GitHub no longer holds.
		// Resolve the current default in this repository, not the issue's repo.
		base, err = ghbranch.DefaultBranch(ctx, github, repo)
		if err != nil {
			return false, err
		}
		history.DefaultBranch = base
		baseHead, err = ghbranch.Head(ctx, github, repo, base)
	}
	if err != nil {
		return false, err
	}
	for _, head := range history.Heads {
		matched, err := anyImplementationCommit(ctx, gitPath, github, baseHead, head, history.Session, history.Roles, history.OwnerRuns)
		if matched || err != nil {
			return matched, err
		}
	}
	if len(history.Inputs) == 0 || base == history.DefaultBranch {
		return false, nil
	}
	// The task's base may already contain a needed implementation commit.
	// Check only the input heads that the selected change actually contains.
	defaultHead, err := ghbranch.Head(ctx, github, repo, history.DefaultBranch)
	if history.DefaultBranch == "" || ghbranch.NoBranch(err) {
		branch, readErr := ghbranch.DefaultBranch(ctx, github, repo)
		if readErr != nil {
			return false, readErr
		}
		defaultHead, err = ghbranch.Head(ctx, github, repo, branch)
	}
	if err != nil || defaultHead == baseHead {
		return false, err
	}
	for _, input := range history.Inputs {
		for _, head := range history.Heads {
			contained, err := attesterHeadContains(ctx, github, input, head)
			if err != nil {
				return false, err
			}
			if contained {
				matched, err := anyImplementationCommit(ctx, gitPath, github, defaultHead, input, history.Session, history.Roles, history.OwnerRuns)
				if matched || err != nil {
					return matched, err
				}
				break
			}
		}
	}
	return false, nil
}

func attesterHeadContains(ctx context.Context, github githubrest.Client, ancestor, head string) (bool, error) {
	if ancestor == head {
		return true, nil
	}
	compared, err := github.Compare(ctx, ancestor, head)
	if err != nil {
		return false, err
	}
	switch compared.Status {
	case "ahead", "identical":
		return true, nil
	case "diverged", "behind":
		return false, nil
	default:
		return false, fmt.Errorf("compare %s with %s: unknown status %q", ancestor, head, compared.Status)
	}
}

func anyImplementationCommit(ctx context.Context, gitPath string, github githubrest.Client, base, head, session string,
	roles []string, ownerRuns []record.OwnerImplementationRange,
) (bool, error) {
	var architectCommits map[string]bool
	matched, err := github.AnyComparedCommit(ctx, base, head, func(sha, message string) (bool, error) {
		if !strings.Contains(message, session) {
			return false, nil
		}
		implementation, architect, err := authoredRoles(ctx, gitPath, message, session, roles)
		if err != nil {
			return false, fmt.Errorf("read attribution of commit %s: %w", sha, err)
		}
		if implementation {
			return true, nil
		}
		// An older owner slot kept its launch role when it did implementation.
		// An architect trailer alone therefore does not identify the work role.
		if len(ownerRuns) != 0 && architect {
			if architectCommits == nil {
				architectCommits = map[string]bool{}
			}
			architectCommits[sha] = true
		}
		return false, nil
	})
	if err != nil || matched || len(architectCommits) == 0 {
		return matched, err
	}
	for _, run := range ownerRuns {
		if len(run.Bases) == 0 || run.Head == "" {
			continue
		}
		var candidates []string
		matched, err := github.AnyComparedCommit(ctx, run.Bases[0], run.Head, func(sha, _ string) (bool, error) {
			if !architectCommits[sha] {
				return false, nil
			}
			if len(run.Bases) == 1 {
				return true, nil
			}
			candidates = append(candidates, sha)
			return false, nil
		})
		if err != nil || matched {
			return matched, err
		}
		for _, candidate := range candidates {
			own, err := outsideOwnerInputs(ctx, github, candidate, run.Bases[1:])
			if err != nil || own {
				return own, err
			}
		}
	}
	return false, nil
}

// Git defines which paragraph is a trailer block. Parse the message outside
// any worktree and without its configuration or the daemon's environment.
func authoredRoles(ctx context.Context, gitPath, message, session string, roles []string) (implementation, architect bool, err error) {
	if !filepath.IsAbs(gitPath) {
		return false, false, fmt.Errorf("no absolute Git executable for reading commit attribution")
	}
	cmd := exec.CommandContext(ctx, gitPath, "interpret-trailers", "--parse", "--no-divider")
	cmd.Dir = string(filepath.Separator)
	cmd.Env = []string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "LC_ALL=C"}
	cmd.Stdin = strings.NewReader(message)
	out, err := cmd.Output()
	if err != nil {
		return false, false, fmt.Errorf("git interpret-trailers: %w", err)
	}
	// The writer adds only missing trailers. A role can precede its
	// session or be shared by several sessions after an amend.
	var named bool
	for line := range strings.SplitSeq(string(out), "\n") {
		key, value, _ := strings.Cut(line, ":")
		switch {
		case strings.EqualFold(key, "Omp-Session"):
			named = named || strings.TrimSpace(value) == session
		case strings.EqualFold(key, "Legion-Role"):
			role := strings.TrimSpace(value)
			implementation = implementation || slices.Contains(roles, role)
			architect = architect || role == "architect"
		}
	}
	return named && implementation, named && architect, nil
}

func outsideOwnerInputs(ctx context.Context, github githubrest.Client, candidate string, inputs []string) (bool, error) {
	for _, input := range inputs {
		inherited, err := attesterHeadContains(ctx, github, candidate, input)
		if err != nil || inherited {
			return false, err
		}
	}
	return true, nil
}
