//go:build e2e

package daemon

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// Part two reads each pane's prompt back from the file its `--append-system-prompt` word names
// (launchedPrompt) and holds the arm to it (checkArm): the head arm's prompt carries the head's
// sentence and the base arm's does not. A pane whose file holds no prompt at all is neither arm's,
// so the run must stop rather than count that pane's outcome for the base arm: a base run judged
// on a pane with no role prompt would make the control bite for a reason the prompts under test
// do not give. A file that holds the base commit's prompt is the base arm's, and passes.
//
// checkArm ends the run through its testing.T, so each case runs it in a child of this test
// binary and reads whether that child failed.
func TestTheBaseArmRefusesAPaneWhosePromptFileHoldsNoPrompt(t *testing.T) {
	t.Parallel()
	if os.Getenv(promptFileAgentEnv) != "" {
		if _, err := os.Stdout.WriteString("ready\n"); err != nil {
			t.Fatal(err)
		}
		var end [1]byte
		_, _ = os.Stdin.Read(end[:])
		return
	}
	if os.Getenv(promptFileChildEnv) != "" {
		runPromptFileChild(t)
		return
	}
	for _, tc := range []struct {
		name   string
		prompt string
		fails  bool
	}{
		{"an empty prompt file", "", true},
		{"a file holding only whitespace", "\n\n", true},
		{"a file holding the base commit's prompt", "# Legion Reviewer\n\nReview the pull request.\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "reviewer-system-prompt.md")
			if err := os.WriteFile(file, []byte(tc.prompt), 0o600); err != nil {
				t.Fatal(err)
			}
			out, err := checkPromptFileChild(t, file, "")
			if failed := err != nil; failed != tc.fails {
				t.Fatalf("the base arm's check of a pane launched with %s failed %t, want %t; the child said:\n%s", tc.name, failed, tc.fails, out)
			}
		})
	}
}

// The same check reads the native process after a wrapper exec, not the configured wrapper's
// argv or the shim's prompt argument. Each refusal must come from the prompt reader or arm
// assertion, not from a failed process launch. The first flag may name an unreadable file when
// the last names the real prompt; reversing them must fail, as must a final flag with no value.
func TestPromptDiscoveryReadsTheWrappedAgentAndRefusesOtherChildren(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		launch string
		fails  bool
	}{
		{"the wrapper execs its native sibling", "", false},
		{"an unwrapped native agent", "direct", false},
		{"the last prompt flag names the base prompt", "last-base", false},
		{"the prompt flag was dropped", "missing-flag", true},
		{"the prompt flag was rewritten", "rewritten-flag", true},
		{"the prompt file was rewritten", "missing-file", true},
		{"the last prompt file cannot be read", "last-missing", true},
		{"the last prompt file is empty", "last-empty", true},
		{"the last prompt flag has no value", "last-without-value", true},
		{"an unrelated direct child carries the prompt flag", "unrelated", true},
		{"the native agent is not the shim's child", "outside-shim", true},
		{"there is no agent child", "no-child", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "reviewer-system-prompt.md")
			if err := os.WriteFile(file, []byte("# Legion Reviewer\n\nReview the pull request.\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			out, err := checkPromptFileChild(t, file, tc.launch)
			if failed := err != nil; failed != tc.fails {
				t.Fatalf("the launched agent's prompt check failed %t, want %t; the child said:\n%s", failed, tc.fails, out)
			}
		})
	}
}

const (
	promptFileChildEnv  = "APPROVED_VERSION_NEWS_PROMPT_FILE_CHILD"
	promptFileAgentEnv  = "APPROVED_VERSION_NEWS_PROMPT_FILE_AGENT"
	promptFileLaunchEnv = "APPROVED_VERSION_NEWS_PROMPT_FILE_LAUNCH"
)

const (
	promptFileRefusalExit  = 1
	promptFileSetupExit    = 2
	promptFileIdentityExit = 3
)

func checkPromptFileChild(t *testing.T, file, launch string) ([]byte, error) {
	t.Helper()
	// The shim stand-in itself carries the valid prompt flag too: reading its argv instead
	// of its live agent would incorrectly pass the dropped-flag and no-child cases.
	// With -test.v the child prints each t.Fatal line as it is made: a setup or identity failure
	// exits from a cleanup, which runs before a quiet test prints its buffered log.
	child := exec.Command(os.Args[0], "-test.run", "^TestTheBaseArmRefusesAPaneWhosePromptFileHoldsNoPrompt$",
		"-test.v", "-test.count=1", "-test.timeout=30s", "--", promptWord, file)
	child.Env = append(os.Environ(), promptFileChildEnv+"="+file, promptFileLaunchEnv+"="+launch, "LEGION_TEST_PG_DSN=")
	out, err := child.CombinedOutput()
	if err != nil {
		exit, ok := err.(*exec.ExitError)
		if !ok || exit.ExitCode() != promptFileRefusalExit {
			t.Fatalf("the prompt-file fixture did not return a prompt-reader result (setup exits %d, wrong identity exits %d): %v\n%s",
				promptFileSetupExit, promptFileIdentityExit, err, out)
		}
	}
	return out, err
}

// runPromptFileChild runs both live proofs' shared prompt reader and checkArm over one base-arm
// pane. This process stands in for the shim; its child is the native test binary, reached through
// a shell wrapper that execs its .real sibling, as the image wrapper does. The claim listing names
// this process, never the native child, as the shim.
func runPromptFileChild(t *testing.T) {
	// Registered first so the pane and fixture are cleaned up before a setup or identity
	// failure exits. Only the prompt reader and checkArm may produce the refusal category.
	failureExit := promptFileSetupExit
	t.Cleanup(func() {
		if failureExit != promptFileRefusalExit {
			os.Exit(failureExit)
		}
	})
	file := os.Getenv(promptFileChildEnv)
	launch := os.Getenv(promptFileLaunchEnv)
	dir := t.TempDir()
	omp := filepath.Join(dir, "omp")
	command := omp
	if launch == "unrelated" {
		command = filepath.Join(dir, "unrelated")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	native := command + ".real"
	if launch == "direct" {
		native = command
	} else if err := execfile.Write(command, []byte("#!/bin/sh\nexec \"$0.real\" \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(self, native); err != nil {
		t.Fatal(err)
	}
	args := []string{"--mode", "rpc", promptWord, file}
	switch launch {
	case "missing-flag":
		args = args[:2]
	case "rewritten-flag":
		args[2] = "--append-system-prompt-file"
	case "missing-file":
		args[3] = file + ".missing"
	case "last-base":
		args = append(args[:2], promptWord, file+".missing", promptWord, file)
	case "last-missing":
		args = append(args, promptWord, file+".missing")
	case "last-empty":
		empty := filepath.Join(dir, "empty.md")
		if err := os.WriteFile(empty, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		args = append(args, promptWord, empty)
	case "last-without-value":
		args = append(args, promptWord)
	}
	shim := os.Getpid()
	var pane *exec.Cmd
	if launch != "no-child" {
		pane = startPromptFilePane(t, command, args)
		if launch == "outside-shim" {
			shim = pane.Process.Pid
		}
	}

	const project = "as0001"
	member := &sessionsMember{key: "AS0001-2"}
	token, err := claim.NewToken(project, member.key, claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	listing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(api.OperatorClaims{Claims: []api.OperatorClaim{{Token: token, State: "working",
			Locator: &runtime.Locator{Runtime: "tmux", Claim: token, Incarnation: strconv.Itoa(shim) + ":1"}}}})
	}))
	t.Cleanup(listing.Close)
	run := &sessionsRun{arm: sessionsBase}
	run.t, run.project, run.omp = t, project, omp
	run.d = &daemon{t: t, client: listing.Client(), base: listing.URL}
	run.rt = &localRuntime{paneLogs: dir}
	failureExit = promptFileRefusalExit
	read := run.launchedPromptOf(token)
	failureExit = promptFileIdentityExit
	if pane == nil {
		t.Fatal("the prompt reader accepted a shim with no agent child")
	}
	if read.pid != pane.Process.Pid {
		t.Fatalf("read pid %d under shim %d, want the live native child %d under shim %d", read.pid, read.shim, pane.Process.Pid, shim)
	}
	failureExit = promptFileRefusalExit
	run.checkArm(member, claim.RoleReviewer, sessionsWorkerMark)
}

// startPromptFilePane waits for the exec'd native process to run before either proof reads /proc.
// Its stdin remains open until cleanup, so no sleep or shell child stands in for that process.
func startPromptFilePane(t *testing.T, command string, args []string) *exec.Cmd {
	t.Helper()
	pane := exec.Command(command, append([]string{"-test.run", "^TestTheBaseArmRefusesAPaneWhosePromptFileHoldsNoPrompt$",
		"-test.count=1", "-test.timeout=30s", "--"}, args...)...)
	pane.Env = append(os.Environ(), promptFileAgentEnv+"=1", "LEGION_TEST_PG_DSN=")
	pane.Stderr = os.Stderr
	stdin, err := pane.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := pane.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		t.Fatal(err)
	}
	if err := pane.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stdin.Close(); _ = pane.Process.Kill(); _ = pane.Wait() })
	var ready [6]byte
	if _, err := io.ReadFull(stdout, ready[:]); err != nil || string(ready[:]) != "ready\n" {
		t.Fatalf("the native child did not report ready: %q, %v", ready, err)
	}
	return pane
}
