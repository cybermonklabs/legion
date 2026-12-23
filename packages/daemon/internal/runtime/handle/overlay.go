package handle

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const overlayTimeout = 45 * time.Second

type RoleReader func(context.Context, ghrepo.Repository, string, string) (string, error)

// NewRoleReader takes only the configured origin, the resolved Git binary, and a read grant.
func NewRoleReader(git string, origin workspace.GitOrigin, host paneuser.Switch, token func(context.Context, ghrepo.Repository) (string, error)) RoleReader {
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
		var staging string
		var run workspace.Runner
		if host == nil {
			staging, err = os.MkdirTemp("/tmp", "legion-role-overlay-")
			if err != nil {
				return "", err
			}
			defer os.RemoveAll(staging)
			run = workspace.NewRunnerIn(procgroup.NoReaper, []string{"LC_ALL=C", "PATH=/usr/bin:/bin"}, overlayTimeout, map[string]string{"git": git})
		} else {
			answer, err := paneuser.HostOne[paneuser.RunAnswer](ctx, host, paneuser.OpRun, paneuser.RunRequest{
				Argv: []string{"/usr/bin/mktemp", "-d", "/tmp/legion-role-overlay-XXXXXXXX"}, Dir: "/tmp", CleanEnv: true,
			})
			staging = strings.TrimSpace(answer.Stdout)
			if err != nil || answer.Exit != 0 || filepath.Dir(staging) != "/tmp" || !strings.HasPrefix(filepath.Base(staging), "legion-role-overlay-") {
				return "", fmt.Errorf("pane user could not make its role overlay staging directory: %w", err)
			}
			defer func() {
				cleanup, end := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				defer end()
				_, _ = paneuser.HostOne[paneuser.RunAnswer](cleanup, host, paneuser.OpRun, paneuser.RunRequest{
					Argv: []string{"/usr/bin/rm", "-rf", "--", staging}, Dir: "/tmp", CleanEnv: true,
				})
			}()
			run = paneOverlayGit{host: host, git: git}
		}
		return workspace.ReadRoleOverlay(ctx, run, staging, origin, repo, base, role, lease)
	}
}

type paneOverlayGit struct {
	host paneuser.Switch
	git  string
}

func (p paneOverlayGit) Timeout() time.Duration { return overlayTimeout }

func (p paneOverlayGit) Run(ctx context.Context, cmd workspace.Command) (workspace.Result, error) {
	ctx, cancel := context.WithTimeout(ctx, cmd.Timeout)
	defer cancel()
	env := map[string]string{"LC_ALL": "C", "PATH": "/usr/bin:/bin"}
	for _, pair := range cmd.Env {
		if name, value, ok := strings.Cut(pair, "="); ok {
			env[name] = value
		}
	}
	answer, err := paneuser.HostOne[paneuser.RunAnswer](ctx, p.host, paneuser.OpRun, paneuser.RunRequest{
		Argv: append([]string{p.git}, cmd.Argv[1:]...), Dir: cmd.Dir, Env: env, CleanEnv: true,
	})
	if err == nil && answer.Error != "" {
		err = errors.New(answer.Error)
	}
	return workspace.Result{Stdout: answer.Stdout, Stderr: answer.Stderr, ExitCode: answer.Exit}, err
}
