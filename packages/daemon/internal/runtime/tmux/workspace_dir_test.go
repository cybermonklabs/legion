package tmux

import (
	"os"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/shellprefix"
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
			command := shimShellCommand(shimCommand{
				tmux: "/usr/bin/tmux", socket: "socket", workspace: got, legion: "legion",
				streamAddress: "unix:///stream", bootTokenFile: "/token", inner: "omp",
			})
			if enter := " --dir " + shellprefix.Word(want) + " "; !strings.Contains(command, enter) {
				t.Fatalf("the pane's shell command %q does not tell the worker shim %q", command, enter)
			}
		})
	}
}
