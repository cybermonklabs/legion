//go:build testhooks

package apitest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/testcheckout"
)

func AgentUploadAs(t *testing.T, handler http.Handler, issueKey, name, content string, body map[string]any) {
	t.Helper()
	path := "/api/v1/issues/" + issueKey + "/artifacts"
	request := map[string]any{
		"name": name, "content": content, "actor": SessionActor(),
		"precondition": UploadBaseNamed(t, handler, path, name),
	}
	for member, value := range body {
		request[member] = value
	}
	RequireAgentWrite(t, "the agent's "+name, SessionRequest(t, handler, http.MethodPost, path, request), http.StatusCreated)
}

func RowChangedVersion(t *testing.T, database *store.Store, document DecisionDocument, block string) int {
	t.Helper()
	var changed int
	if err := database.Pool.QueryRow(context.Background(),
		`select changed_version from document_blocks where artifact_id = $1::uuid and block_id = $2`, document.Id, block).Scan(&changed); err != nil {
		t.Fatalf("read the row of %s: %v", document.Address(block), err)
	}
	return changed
}

type CliRun struct {
	Code           int
	Stdout, Stderr string
}

func (r CliRun) String() string {
	return fmt.Sprintf("exit %d\nstdout:\n%s\nstderr:\n%s", r.Code, r.Stdout, r.Stderr)
}

func RunDispatchCLI(t *testing.T, url string, args ...string) CliRun {
	t.Helper()
	return RunDispatchCLIAs(t, url, DecidingSession, args...)
}

func dispatchCLIEntry(t *testing.T) string {
	t.Helper()
	runfiles := os.Getenv("TEST_SRCDIR")
	if entry := os.Getenv("LEGION_TEST_FIXTURE_DISPATCH_CLI"); entry != "" {
		if filepath.IsAbs(entry) {
			return entry
		}
		if runfiles == "" {
			t.Fatal("LEGION_TEST_FIXTURE_DISPATCH_CLI is a relative runfile but TEST_SRCDIR is unset")
		}
		return filepath.Join(runfiles, filepath.FromSlash(entry))
	}
	if runfiles == "" {
		return testcheckout.In(t, filepath.Join("../../..", "..", "..", "..", "envoy-client", "bin", "dispatch.ts"))
	}
	bundle := os.Getenv("DISPATCH_TEST_CLI")
	if bundle == "" {
		t.Fatal("DISPATCH_TEST_CLI is unset; under Bazel the target declares the built dispatch command and names it there")
	}
	return filepath.Join(runfiles, filepath.FromSlash(bundle), "dispatch.js")
}

func RunDispatchCLIAs(t *testing.T, url, session string, args ...string) CliRun {
	t.Helper()
	return RunDispatchCLIWithCredential(t, url, session, t.TempDir(), []string{"DISPATCH_TOKEN=agent-token"}, args...)
}

func RunDispatchCLIWithCredential(t *testing.T, url, session, home string, credentialEnv []string, args ...string) CliRun {
	t.Helper()
	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Fatalf("this case runs the dispatch command under bun, which is not on PATH: %v", err)
	}
	entry := dispatchCLIEntry(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bun, append([]string{entry}, args...)...)
	cmd.Dir = home
	cmd.Env = append([]string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"DISPATCH_STATE_DIR=" + home,
		"DISPATCH_HOST=omp",
		"DISPATCH_SESSION_ID=" + session,
		"DISPATCH_URL=" + url,
	}, credentialEnv...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	run := CliRun{Stdout: stdout.String(), Stderr: stderr.String()}
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		run.Code = exit.ExitCode()
	case err != nil:
		t.Fatalf("run dispatch %v: %v", args, err)
	}
	return run
}
