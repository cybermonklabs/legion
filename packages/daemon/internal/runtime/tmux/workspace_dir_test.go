package tmux

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

func TestTheWorkspaceDirIsThePanesStartDirectory(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	r := &Runtime{stateDir: stateDir}
	for name, repository := range map[string]ghrepo.Repository{
		"a repository's workspace": ghrepo.MustParse("sjawhar/legion"),
		"no repository":            {},
	} {
		t.Run(name, func(t *testing.T) {
			spec := testSpec()
			spec.Repository = repository
			want, err := WorkspaceDir(stateDir, repository, spec.Issue)
			if err != nil {
				t.Fatal(err)
			}
			if !repository.IsZero() {
				if err := os.MkdirAll(want, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			got, err := r.workspaceDir(spec)
			if err != nil || got != want {
				t.Fatalf("the pane's workspace = %q, %v; want the WorkspaceDir %q", got, err, want)
			}
			command := launcherShellCommand(launcherCommand{
				tmux: "/usr/bin/tmux", socket: "socket", workspace: got, legion: "legion",
				streamAddress: "unix:///stream", bootTokenFile: "/token",
			}, runtime.Locator{Claim: spec.Claim, Tmux: &runtime.TmuxLocator{Generation: 1}}, spec.Role, time.Second)
			if enter := "cd " + shellprefix.Word(want) + " && "; !strings.HasPrefix(command, enter) {
				t.Fatalf("the pane's shell command %q does not begin with %q", command, enter)
			}
		})
	}
}
