<<<<<<< A
=======
package shim_test

import (
	"context"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testexec"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// taskPod is an issue pod as provisioning lays it out (workspace.Location): the shared clone of a
// remote and the issue's working copy, a workspace of it, with the task branches the daemon made
// on the remote when each task started.
type taskPod struct {
	remote, home, clone, issue string
	user, email                string
	heads                      map[string]string
}

func newTaskPod(t *testing.T) *taskPod {
	t.Helper()
	root := t.TempDir()
	state := filepath.Join(root, "state")
	pod := &taskPod{remote: filepath.Join(root, "remote"), home: filepath.Join(root, "home"), user: "tester", email: "tester@example.test", heads: map[string]string{}}
	remote, seed := pod.remote, filepath.Join(root, "seed")
	located, err := workspace.Location(state, ghrepo.MustParse("acme/widgets"), "INFRA-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{pod.home, remote, seed, filepath.Dir(located.Clone), filepath.Dir(located.Dir)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// ProvisionTask runs its jj and git under the process's own environment (workspace's
	// execRunner), so the process reads the fixture's home and identity, as the shim does.
	for _, entry := range append(fixtureenv.Home(pod.home), "JJ_USER="+pod.user, "JJ_EMAIL="+pod.email) {
		key, value, _ := strings.Cut(entry, "=")
		t.Setenv(key, value)
	}
	// That runner reaches a remote over https alone, and the fixture's remote is a local path, which
	// git reaches over its file transport: the git and jj the shim finds on PATH add that transport,
	// as the tools of the workspace package's own tests do (its testTools).
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"git", "jj"} {
		path, err := exec.LookPath(tool)
		if err != nil {
			t.Skipf("%s is required: %v", tool, err)
		}
		script := "#!/bin/sh\n[ -z \"${GIT_ALLOW_PROTOCOL+set}\" ] || export GIT_ALLOW_PROTOCOL=\"$GIT_ALLOW_PROTOCOL:file\"\nexec '" + path + "' \"$@\"\n"
		if err := testexec.WriteFile(filepath.Join(bin, tool), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	pod.git(t, remote, fixturegit.InitBare(remote, "")[1:]...)
	pod.git(t, seed, fixturegit.InitWorkTree(seed, "main")[1:]...)
	if err := os.WriteFile(filepath.Join(seed, "f.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	pod.git(t, seed, "add", "-A")
	pod.git(t, seed, "commit", "--quiet", "-m", "one")
	pod.git(t, seed, "push", "--quiet", remote, "main", "main:refs/heads/legion/INFRA-1")
	pod.git(t, root, "clone", "--quiet", "--no-local", remote, located.Clone)
	pod.jj(t, located.Clone, fixturegit.JJInit(located.Clone, true)[1:]...)
	pod.jj(t, located.Clone, "bookmark", "track", "main@origin", "legion/INFRA-1@origin")
	pod.jj(t, located.Clone, "workspace", "add", "--name", filepath.Base(located.Dir), located.Dir)
	pod.clone, pod.issue = located.Clone, located.Dir
	// Each task's branch is made on the remote at its start, after the pod cloned it, with a
	// commit of its own.
	for _, task := range []string{"d", "b.2"} {
		branch := "legion/INFRA-1." + task
		if err := os.WriteFile(filepath.Join(seed, task+".txt"), []byte(task+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		pod.git(t, seed, "add", "-A")
		pod.git(t, seed, "commit", "--quiet", "-m", "start "+task)
		pod.git(t, seed, "push", "--quiet", remote, "HEAD:refs/heads/"+branch)
		pod.heads[branch] = pod.git(t, seed, "rev-parse", "HEAD")
	}
	return pod
}

// taskCopy makes the pod's agent session's own working copy of branch beside the issue's, as a
// role's `legion working-copy` makes it (workspace.ProvisionTask), and answers its directory.
func (pod *taskPod) taskCopy(t *testing.T, branch string) string {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	jj, err := exec.LookPath("jj")
	if err != nil {
		t.Fatal(err)
	}
	run := workspace.NewRunner(procgroup.NoReaper, time.Minute, map[string]string{"git": git, "jj": jj})
	made, err := workspace.ProvisionTask(context.Background(), context.Background(), run, pod.issue, branch, claim.Agent(pod.user), func(string) {})
	if err != nil {
		t.Fatalf("make the working copy of %s: %v", branch, err)
	}
	return made.Dir
}

func (pod *taskPod) git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	return pod.run(t, dir, append([]string{"git"}, args...))
}

func (pod *taskPod) jj(t *testing.T, dir string, args ...string) string {
	t.Helper()
	return pod.run(t, dir, append([]string{"jj"}, args...))
}

func (pod *taskPod) run(t *testing.T, dir string, args []string) string {
	t.Helper()
	return fixturegit.Isolated(t, pod.home).With(
		"JJ_USER="+pod.user, "JJ_EMAIL="+pod.email,
		"GIT_AUTHOR_NAME="+pod.user, "GIT_AUTHOR_EMAIL="+pod.email,
		"GIT_COMMITTER_NAME="+pod.user, "GIT_COMMITTER_EMAIL="+pod.email,
	).Run(dir, args...)
}
>>>>>>> A-target
