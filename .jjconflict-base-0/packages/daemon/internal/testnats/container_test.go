package testnats

import (
	"os/exec"
	"path/filepath"
	"testing"
)

// The endpoint the fixture reaches is the one the docker CLI resolves, under every setting that
// chooses it: DOCKER_HOST, DOCKER_CONTEXT, both at once in either local/remote combination, and
// the configuration's current context. Each row sets them, asks the CLI which context it resolves
// (`docker context show`) and that context's endpoint (`docker context inspect <name>`), and holds
// cliEndpoint to the answer. The contexts live in a DOCKER_CONFIG of the test's own, so the user's
// configuration is neither read nor changed, and no daemon is dialled. The rows must reach at
// least three different endpoints, or they would show nothing about which setting wins. A machine
// with no docker CLI runs no fixture container at all, so the test skips there.
func TestTheFixtureReachesTheEndpointTheDockerCLIResolves(t *testing.T) {
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skipf("no docker CLI on PATH (%v), and the fixture starts its containers through one", err)
	}
	const (
		localSocket  = "unix:///var/run/docker.sock"
		otherSocket  = "unix:///run/user/1000/docker.sock"
		remoteHost   = "tcp://10.1.2.3:2376"
		remoteServer = "tcp://10.9.8.7:2376"
	)
	t.Setenv("DOCKER_CONFIG", filepath.Join(t.TempDir(), "docker"))
	t.Setenv("DOCKER_HOST", "")
	t.Setenv("DOCKER_CONTEXT", "")
	for name, host := range map[string]string{"remote": remoteServer, "local": otherSocket} {
		if _, err := docker(t.Context(), nil, "context", "create", name, "--docker", "host="+host); err != nil {
			t.Fatalf("create the test's docker context %s: %v", name, err)
		}
	}
	reached := map[string]bool{}
	for _, tc := range []struct {
		name, dockerHost, dockerContext, current string
	}{
		{"neither variable, the default context", "", "", ""},
		{"neither variable, a current context of the configuration", "", "", "remote"},
		{"DOCKER_HOST alone", remoteHost, "", ""},
		{"DOCKER_CONTEXT alone", "", "remote", ""},
		{"a local DOCKER_HOST beside a remote DOCKER_CONTEXT", localSocket, "remote", ""},
		{"a remote DOCKER_HOST beside a local DOCKER_CONTEXT", remoteHost, "local", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current := tc.current
			if current == "" {
				current = "default"
			}
			if _, err := docker(t.Context(), nil, "context", "use", current); err != nil {
				t.Fatalf("docker context use %s: %v", current, err)
			}
			t.Setenv("DOCKER_HOST", tc.dockerHost)
			t.Setenv("DOCKER_CONTEXT", tc.dockerContext)
			resolved, err := docker(t.Context(), nil, "context", "show")
			if err != nil {
				t.Fatalf("docker context show: %v", err)
			}
			want, err := docker(t.Context(), nil, "context", "inspect", "--format", "{{.Endpoints.docker.Host}}", resolved)
			if err != nil {
				t.Fatalf("docker context inspect %s: %v", resolved, err)
			}
			got, err := cliEndpoint(t.Context())
			if err != nil {
				t.Fatalf("cliEndpoint = %v", err)
			}
			if got != want {
				t.Errorf("the fixture reaches %s, and the docker CLI resolves context %s at %s", got, resolved, want)
			}
			reached[want] = true
		})
	}
	if len(reached) < 3 {
		t.Fatalf("the rows reached %d endpoint(s), %v: too few to show which setting wins", len(reached), reached)
	}
}
