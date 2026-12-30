package main

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// gitCacheFront is the host of the git cache's front, where a routed pod's include sends GitHub's
// URLs (lattice gitcache/client/routes.on.gitconfig).
const gitCacheFront = "git-cache.git-cache.svc.cluster.local"

func TestWorkingCopyGoesPastARefusedGitCacheFront(t *testing.T) {
	t.Parallel()
	v, _, branch, task, head := taskVolume(t)
	clock := v.instantClock()
	_, port, err := net.SplitHostPort(testport.Refused(t))
	if err != nil {
		t.Fatal(err)
	}
	// The route sends origin, which the volume reads at a local path, to the front at a loopback
	// port that refuses each connection, as a routed pod's include sends https://github.com/.
	route := filepath.Join(t.TempDir(), "routes.gitconfig")
	config := "[url \"https://" + gitCacheFront + ":" + port + "/acme/widgets\"]\n\tinsteadOf = " + v.env["WINIT_REMOTE"] + "\n" +
		"[http]\n\tcurloptResolve = " + gitCacheFront + ":" + port + ":127.0.0.1\n"
	if err := os.WriteFile(route, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	marker, err := json.Marshal([]string{route})
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{
		"GIT_CONFIG_COUNT": "1", "GIT_CONFIG_KEY_0": "include.path", "GIT_CONFIG_VALUE_0": route,
		"GIT_ALLOW_PROTOCOL": "https:file", "no_proxy": "127.0.0.1," + gitCacheFront, "NO_PROXY": "127.0.0.1," + gitCacheFront,
	} {
		v.env[name] = value
	}

	// Control: without the marker that names the route as the pod's include, nothing leaves the
	// route out, so the command reads origin through the refused front and fails.
	code, stdout, stderr := v.workingCopy("--branch", branch)
	if code == 0 || !strings.Contains(stderr, "Failed to connect to "+gitCacheFront+" port "+port) {
		t.Fatalf("control: legion working-copy with no pod include marker = exit %d, stdout %q, stderr %q; want a failure on the refused front", code, stdout, stderr)
	}
	if _, err := os.Stat(task); err == nil {
		t.Fatalf("control: the failed run made the task's working copy %s", task)
	}

	v.env[workspace.PodGitIncludesEnv] = string(marker)
	waited := len(clock.waits)
	code, stdout, stderr = v.workingCopy("--branch", branch)
	if code != 0 || stdout != task+"\n" {
		t.Fatalf("legion working-copy with the cache's front refusing = exit %d, stdout %q, stderr %q; want exit 0 and the task's working copy %s", code, stdout, stderr, task)
	}
	if !strings.Contains(stderr, "could not reach the git cache's front at "+gitCacheFront) || strings.Contains(stderr, "retrying in") || len(clock.waits) != waited {
		t.Fatalf("legion working-copy wrote %q and waited %v; want a line naming the front and no retry or wait", stderr, clock.waits[waited:])
	}
	if parent := v.commitAt(t, task, "@-"); parent != head {
		t.Fatalf("the task's working copy stands on %s, want the head of %s on origin, %s", parent, branch, head)
	}
}
