package main

import (
	"bytes"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testport"
)

const routedHost = "front.cache.example"

func TestWorkingCopyGoesPastARefusedRoute(t *testing.T) {
	t.Parallel()
	v, _, branch, task, head := taskVolume(t)
	clock := v.instantClock()
	_, port, err := net.SplitHostPort(testport.Refused(t))
	if err != nil {
		t.Fatal(err)
	}
	_, proxyPort, err := net.SplitHostPort(testport.Refused(t))
	if err != nil {
		t.Fatal(err)
	}
	route := filepath.Join(t.TempDir(), "routes.gitconfig")
	config := "[url \"https://" + routedHost + ":" + port + "/acme/widgets\"]\n\tinsteadOf = " + v.env["WINIT_REMOTE"] + "\n" +
		"[http]\n\tcurloptResolve = " + routedHost + ":" + port + ":127.0.0.1\n"
	if err := os.WriteFile(route, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{
		"GIT_CONFIG_COUNT": "1", "GIT_CONFIG_KEY_0": "include.path", "GIT_CONFIG_VALUE_0": route,
		"GIT_ALLOW_PROTOCOL": "https:file", "no_proxy": "127.0.0.1", "NO_PROXY": "127.0.0.1",
		"https_proxy": "http://127.0.0.1:" + proxyPort, "HTTPS_PROXY": "http://127.0.0.1:" + proxyPort,
	} {
		v.env[name] = value
	}
	workingCopy := func() (code int, stdout, stderr string) {
		var out, errs bytes.Buffer
		code = runIn(t.Context(), []string{"legion", "working-copy", "--branch", branch}, &out, &errs, v.process())
		return code, out.String(), errs.String()
	}

	code, stdout, stderr := workingCopy()
	if code == 0 || !strings.Contains(stderr, "Failed to connect to 127.0.0.1 port "+proxyPort) || strings.Contains(stderr, "running it again at once") {
		t.Fatalf("control: legion working-copy through a refusing proxy = exit %d, stdout %q, stderr %q; want a failure on the proxy, which no include routes to, run once", code, stdout, stderr)
	}
	if _, err := os.Stat(task); err == nil {
		t.Fatalf("control: the failed run made the task's working copy %s", task)
	}

	delete(v.env, "https_proxy")
	delete(v.env, "HTTPS_PROXY")
	v.env["no_proxy"], v.env["NO_PROXY"] = "127.0.0.1,"+routedHost, "127.0.0.1,"+routedHost
	waited := len(clock.waits)
	code, stdout, stderr = workingCopy()
	if code != 0 || stdout != task+"\n" {
		t.Fatalf("legion working-copy with its route refusing = exit %d, stdout %q, stderr %q; want exit 0 and the task's working copy %s", code, stdout, stderr, task)
	}
	if !strings.Contains(stderr, "could not reach "+routedHost+"; running it again at once") || strings.Contains(stderr, "retrying in") || len(clock.waits) != waited {
		t.Fatalf("legion working-copy wrote %q and waited %v; want a line naming the route's host and no retry or wait", stderr, clock.waits[waited:])
	}
	if parent := v.commitAt(t, task, "@-"); parent != head {
		t.Fatalf("the task's working copy stands on %s, want the head of %s on origin, %s", parent, branch, head)
	}
}
