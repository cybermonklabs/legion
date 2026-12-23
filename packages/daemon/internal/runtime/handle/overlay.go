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

func NewRoleReader(git string, origin workspace.GitOrigin, token func(context.Context, ghrepo.Repository) (string, error)) RoleReader {
	return func(ctx context.Context, repo ghrepo.Repository, base, role string) (string, error) {
		if !filepath.IsAbs(git) || token == nil {
			return "", errors.New("role overlay needs the resolved Git tool and a repository read credential")
		}
		ctx, cancel := context.WithTimeout(ctx, overlayTimeout)
		defer cancel()
		lease, err := token(ctx, repo)
		if err != nil {
			return "", err
		}
		staging, err := os.MkdirTemp("", "legion-role-overlay-")
		if err != nil {
			return "", err
		}
		defer os.RemoveAll(staging)
		run := workspace.NewRunnerIn(procgroup.NoReaper, []string{"LC_ALL=C", "PATH=/usr/bin:/bin"}, overlayTimeout, map[string]string{"git": git})
		return workspace.ReadRoleOverlay(ctx, run, staging, origin, repo, base, role, lease)
	}
}
