package main

import (
	"bytes"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testport"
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
	// routeTo writes an include that sends origin, which the volume reads at a local path, to host
	// at a loopback port that refuses each connection, as a routed pod's include sends
	// https://github.com/ to the cache's front.
	routeTo := func(host string) string {
		route := filepath.Join(t.TempDir(), "routes.gitconfig")
		config := "[url \"https://" + host + ":" + port + "/acme/widgets\"]\n\tinsteadOf = " + v.env["WINIT_REMOTE"] + "\n" +
			"[http]\n\tcurloptResolve = " + host + ":" + port + ":127.0.0.1\n"
		if err := os.WriteFile(route, []byte(config), 0o600); err != nil {
			t.Fatal(err)
		}
		return route
	}
	const other = "other-cache.example.svc.cluster.local"
	for name, value := range map[string]string{
		"GIT_CONFIG_COUNT": "1", "GIT_CONFIG_KEY_0": "include.path",
		"GIT_ALLOW_PROTOCOL": "https:file", "no_proxy": "127.0.0.1," + gitCacheFront + "," + other, "NO_PROXY": "127.0.0.1," + gitCacheFront + "," + other,
	} {
		v.env[name] = value
	}
	workingCopy := func() (code int, stdout, stderr string) {
		var out, errs bytes.Buffer
		code = runIn(t.Context(), []string{"legion", "working-copy", "--branch", branch}, &out, &errs, v.process())
		return code, out.String(), errs.String()
	}

	// Control: an include that sends origin to another host is no route to the cache's front, so
	// nothing leaves it out, and the command fails on the refused connection.
	v.env["GIT_CONFIG_VALUE_0"] = routeTo(other)
	code, stdout, stderr := workingCopy()
	if code == 0 || !strings.Contains(stderr, "Failed to connect to "+other+" port "+port) || strings.Contains(stderr, "could not reach the git cache's front") {
		t.Fatalf("control: legion working-copy through a refused route to %s = exit %d, stdout %q, stderr %q; want a failure on the refused connection, run once", other, code, stdout, stderr)
	}
	if _, err := os.Stat(task); err == nil {
		t.Fatalf("control: the failed run made the task's working copy %s", task)
	}

	v.env["GIT_CONFIG_VALUE_0"] = routeTo(gitCacheFront)
	waited := len(clock.waits)
	code, stdout, stderr = workingCopy()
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
