package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/tlstimeout/tlstimeouttest"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

// tlsRecordLine is the start of the record line `legion gh` writes for a TLS handshake timeout to
// host (tlstimeout.Recorder.RecordContext), naming event as the line does: handshake_timeout for
// Go's `net/http: TLS handshake timeout`.
func tlsRecordLine(host, event string) string {
	return "legion-gh: tls handshake timeout recorded: host=" + host + " event=" + event + " "
}

// tlsRecordEnv is what a `legion` of these tests is handed to record a TLS handshake timeout: its
// stamps in a directory of the test's own and a bound of a second (TestMain). A run handed
// neither keeps no stamp, and so records nothing.
func tlsRecordEnv(t *testing.T, env map[string]string) map[string]string {
	t.Helper()
	env[testTLSStampsEnv] = filepath.Join(t.TempDir(), "stamps")
	env[testTLSBoundEnv] = "1s"
	return env
}

// tlsCurlStandIn is a stand-in curl (testCurlEnv) for the record's probe, which asks for its
// timings (-w): it answers as a curl whose handshake did not finish, writing its arguments, one a
// line, to probe and its environment beside it; every other run it answers with answer after it
// reads its standard input. Each path is one literal shell word (shellprefix.Literal), so a
// temporary directory holding a ' cannot end it.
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

// The timeout must come from the relay's own transport, not a line a gh stand-in prints.
// HTTPS_PROXY is a TLS peer that never answers, so no request or probe reaches the network.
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

// The real gh is given none of the variables these tests hand `legion` for its record of a TLS
// handshake timeout: the stamps directory and the bound (TestMain), which only this test binary
// reads, and which gh's allowlist (ghChildKeeps) names not.
func TestGhsChildEnvironmentGivesGhNoneOfTheTLSRecordsTestVariables(t *testing.T) {
	t.Parallel()
	for _, name := range []string{testTLSStampsEnv, testTLSBoundEnv} {
		caller := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), name + "=/an/invented/value"}
		for _, entry := range ghChildEnviron(caller, nil) {
			if strings.HasPrefix(entry, name+"=") {
				t.Errorf("gh's environment holds %q, want no %s", entry, name)
			}
		}
	}
}
