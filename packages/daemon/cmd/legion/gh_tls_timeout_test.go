package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/tlstimeout/tlstimeouttest"

	"github.com/cybermonklabs/legion/packages/daemon/internal/execfile"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/shellprefix"
)

func tlsRecordLine(host, event string) string {
	return "legion-gh: tls handshake timeout recorded: host=" + host + " event=" + event + " "
}

func tlsRecordEnv(t *testing.T, env map[string]string) map[string]string {
	t.Helper()
	env[testTLSStampsEnv] = filepath.Join(t.TempDir(), "stamps")
	env[testTLSBoundEnv] = "1s"
	return env
}

func tlsCurlStandIn(t *testing.T, answer string) (program, probe string) {
	t.Helper()
	dir := t.TempDir()
	program, probe = filepath.Join(dir, "curl"), filepath.Join(dir, "probe")
	script := "#!/bin/sh\ncase \" $* \" in\n*\" -w \"*)\n  printf '%s\\n' \"$@\" > " + shellprefix.Literal(probe) + "\n  env > " + shellprefix.Literal(probe+".env") + "\n" +
		"  printf '0.001 0.002 0.000 1.000'\n  exit 28;;\nesac\ncat >/dev/null\n" + answer
	if err := execfile.Write(program, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return program, probe
}

func TestTheRelayRecordsItsOwnTLSHandshakeTimeout(t *testing.T) {
	t.Parallel()
	env, _ := ghRelayRig(t)
	silent := tlstimeouttest.Silent(t)
	env["HTTPS_PROXY"], env["https_proxy"] = "https://"+silent, "https://"+silent
	curl, _ := tlsCurlStandIn(t, "")
	env[testCurlEnv] = curl
	tlsRecordEnv(t, env)
	run := ghRelayRun(t, env, "api", "rate_limit")
	if run.code != 1 {
		t.Fatalf("legion gh exited %d, want gh's 1: %s", run.code, run.stderr)
	}
	if strings.Count(run.stderr, tlsRecordLine("api.github.com", "handshake_timeout")) != 1 {
		t.Errorf("want one record of the relay's TLS handshake timeout: %s", run.stderr)
	}
	if strings.Contains(run.stderr, "child_user_s=") || strings.Contains(run.stderr, "child_sys_s=") {
		t.Errorf("the relay recorded a child's CPU: %s", run.stderr)
	}
	ghRelayRequireSocket(t, env)
}
