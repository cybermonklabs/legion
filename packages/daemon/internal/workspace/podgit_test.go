package workspace

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/execfile"
)

// podGitWrapper runs the image's wrapper over the fixture's compiled Git, not the host's wrapper.
func podGitWrapper(t *testing.T, git string) string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("..", "..", "docker", "git"))
	if err != nil {
		t.Fatal(err)
	}
	const realGit = "real=/usr/bin/git\n"
	script := string(body)
	if !strings.Contains(script, realGit) {
		t.Fatalf("docker/git holds no %q to repoint", realGit)
	}
	script = strings.Replace(script, realGit, "real='"+git+"'\n", 1)
	path := filepath.Join(t.TempDir(), "git")
	if err := execfile.Write(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// Every role's ordinary Git honors repository, global, system and command-line configuration.
// In particular, a reviewer's explicit external diff runs the configured fixture program.
func TestPodGitHonorsOrdinaryReviewerConfiguration(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	base := f.commit("base", map[string]string{"notes.txt": "one\n"})
	head := f.commit("topic", map[string]string{"notes.txt": "one\ntwo\n"})
	wrapper := podGitWrapper(t, f.git)
	diff := filepath.Join(t.TempDir(), "external-diff")
	if err := execfile.Write(diff, []byte("#!/bin/sh\nprintf 'configured external diff\\n'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	f.fixture.Run(f.ws.Clone, f.git, "config", "diff.external", diff)
	global, system := filepath.Join(t.TempDir(), "global"), filepath.Join(t.TempDir(), "system")
	for path, body := range map[string]string{
		global: "[alias]\n\tread-global = config --get legion.global\n[legion]\n\tglobal = global setting\n",
		system: "[legion]\n\tsystem = system setting\n",
	} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, role := range []string{"implementer", "reviewer"} {
		t.Run(role, func(t *testing.T) {
			t.Parallel()
			run := f.fixture.With("LEGION_ROLE="+role, "GIT_CONFIG_GLOBAL="+global, "GIT_CONFIG_SYSTEM="+system, "GIT_CONFIG_NOSYSTEM=0")
			run.Ctx = t.Context()
			for _, args := range [][]string{
				{"read-global"},
				{"config", "--get", "legion.system"},
				{"-c", "core.fsmonitor=true", "config", "--get", "core.fsmonitor"},
				{"-c", "core.hooksPath=fixture-hooks", "config", "--get", "core.hooksPath"},
				{"diff", "--no-ext-diff", base, head},
				{"show", "--textconv", head},
				{"range-diff", base + ".." + head, base + ".." + head},
			} {
				want := run.Out(f.ws.Clone, append([]string{f.git}, args...)...)
				if got := run.Out(f.ws.Clone, append([]string{wrapper}, args...)...); got != want {
					t.Errorf("%s git %q printed %q, want ordinary Git's %q", role, args, got, want)
				}
			}
			if got := run.Out(f.ws.Clone, wrapper, "diff", "--ext-diff", base, head); got != "configured external diff\n" {
				t.Errorf("%s git diff --ext-diff printed %q, want the configured program's output", role, got)
			}
		})
	}
}
