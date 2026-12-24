package handle

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const overlayTimeout = 45 * time.Second

type RoleReader func(context.Context, ghrepo.Repository, string, string) (string, error)

type DefaultBranchReader func(context.Context, ghrepo.Repository) (string, error)

func NewRoleReader(git string, origin workspace.GitOrigin, token func(context.Context, ghrepo.Repository) (string, error)) RoleReader {
	return func(ctx context.Context, repo ghrepo.Repository, base, role string) (string, error) {
		var text string
		err := readRemote(ctx, git, token, repo, func(ctx context.Context, run workspace.Runner, staging, lease string) (err error) {
			text, err = workspace.ReadRoleOverlay(ctx, run, staging, origin, repo, base, role, lease)
			return err
		})
		return text, err
	}
}

func NewDefaultBranchReader(git string, origin workspace.GitOrigin, token func(context.Context, ghrepo.Repository) (string, error)) DefaultBranchReader {
	return func(ctx context.Context, repo ghrepo.Repository) (string, error) {
		var branch string
		err := readRemote(ctx, git, token, repo, func(ctx context.Context, run workspace.Runner, staging, lease string) (err error) {
			branch, err = workspace.ReadDefaultBranch(ctx, run, staging, origin, repo, lease)
			return err
		})
		return branch, err
	}
}

func readRemote(ctx context.Context, git string, token func(context.Context, ghrepo.Repository) (string, error), repo ghrepo.Repository,
	read func(context.Context, workspace.Runner, string, string) error) error {
	if !filepath.IsAbs(git) || token == nil {
		return errors.New("a repository read needs the resolved Git tool and a repository read credential")
	}
	ctx, cancel := context.WithTimeout(ctx, overlayTimeout)
	defer cancel()
	lease, err := token(ctx, repo)
	if err != nil {
		return err
	}
	staging, err := os.MkdirTemp("", "legion-repository-read-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(staging)
	run := workspace.NewRunnerIn(procgroup.NoReaper, []string{"LC_ALL=C", "PATH=/usr/bin:/bin"}, overlayTimeout, map[string]string{"git": git})
	return read(ctx, run, staging, lease)
}
