//go:build unix

package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/shellword"
	"github.com/sjawhar/envoy/internal/testwait"
)

// printedRenewCommand is the command the enrolment named, taken out of its stderr line.
var printedRenewCommand = regexp.MustCompile(`keep this lease alive with: (.*)`)

// If this test fails because it is brittle, delete it.
// TestThePrintedRenewalCommandRunsFromAnOutDirectory enrols a pod with --out and no
// AGENT_SECRETS_KEY_DIR in the environment, then runs the printed command through /bin/sh with
// the variable still empty. The renewal must reach the broker, which it can only do by finding
// key.pem and enrollment in the directory the printed command names.
func TestThePrintedRenewalCommandRunsFromAnOutDirectory(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	token := fakePodToken(t, testPodAccount, testPodUID)
	tokenFile := writePodToken(t, token)
	broker, calls := servePodBroker(t, "enrollment-of-the-pod")
	out := filepath.Join(t.TempDir(), "key d'ir")
	onPath := t.TempDir()
	if err := os.Symlink(binary, filepath.Join(onPath, "agent-secrets")); err != nil {
		t.Fatal(err)
	}

	home, runtimeDir, stateHome, signInDir := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	environment := func() []string {
		var env []string
		for _, entry := range os.Environ() {
			name, _, _ := strings.Cut(entry, "=")
			if strings.HasPrefix(name, "AGENT_SECRETS_") || strings.HasPrefix(name, "XDG_") {
				continue
			}
			env = append(env, entry)
		}
		return append(env,
			"HOME="+home,
			"XDG_RUNTIME_DIR="+runtimeDir,
			"XDG_STATE_HOME="+stateHome,
			"AGENT_SECRETS_SIGNIN_DIR="+signInDir,
			"AGENT_SECRETS_URL="+broker.URL,
			"AGENT_SECRETS_KEY_DIR=",
			"AGENT_SECRETS_HELPER_SOCK=",
			"PATH="+onPath+string(os.PathListSeparator)+os.Getenv("PATH"))
	}

	enrolled := exec.Command(binary, "enroll", "--pod", "--service", testPodService, "--pod-token-file", tokenFile, "--out", out)
	enrolled.Env = environment()
	var enrolErr strings.Builder
	enrolled.Stderr = &enrolErr
	if err := enrolled.Run(); err != nil {
		t.Fatalf("enroll --pod --out %q: %v, stderr %q", out, err, enrolErr.String())
	}
	found := printedRenewCommand.FindStringSubmatch(enrolErr.String())
	if found == nil {
		t.Fatalf("stderr %q names no renewal command", enrolErr.String())
	}
	command := strings.TrimSpace(found[1])
	if !strings.HasPrefix(command, "AGENT_SECRETS_KEY_DIR=") {
		t.Fatalf("the printed command %q does not begin with the key directory", command)
	}

	bareCtx, cancelBare := context.WithTimeout(context.Background(), testwait.UntilGiveUp(t))
	defer cancelBare()
	bare := exec.CommandContext(bareCtx, "/bin/sh", "-c", "agent-secrets renew --pod-token-file "+shellword.Word(tokenFile))
	bare.Env = environment()
	bare.Cancel = func() error { return syscall.Kill(-bare.Process.Pid, syscall.SIGKILL) }
	bare.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	output, err := bare.CombinedOutput()
	if bareCtx.Err() != nil {
		t.Fatalf("the command without the key directory had not exited %s before the test binary's deadline; it found an identity it should not have. Output %q", waitMargin(), output)
	}
	if err == nil {
		t.Fatalf("the command without the key directory succeeded, output %q; want it refused", output)
	}
	if code := bare.ProcessState.ExitCode(); code != 1 || !strings.Contains(string(output), "no broker identity for this process") {
		t.Fatalf("the command without the key directory = exit %d, output %q; want 1 naming no broker identity", code, output)
	}

	renew := exec.Command("/bin/sh", "-c", command)
	renew.Env = environment()
	renew.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var renewErr syncWriter
	renew.Stderr = &renewErr
	if err := renew.Start(); err != nil {
		t.Fatalf("run the printed command: %v", err)
	}
	defer func() {
		_ = syscall.Kill(-renew.Process.Pid, syscall.SIGKILL)
		_ = renew.Wait()
	}()

	renewed := func() bool {
		for _, call := range calls() {
			if call.path == "/v1/enrollments/enrollment-of-the-pod/renew" {
				return true
			}
		}
		return false
	}
	for !renewed() {
		if waitsGaveUp(t) {
			t.Fatalf("the printed command sent no renewal, %s before the test binary's deadline; stderr %q", waitMargin(), renewErr.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got := renewErr.String(); strings.Contains(got, "no broker identity for this process") {
		t.Fatalf("the printed command found no session identity: %q", got)
	}
}
