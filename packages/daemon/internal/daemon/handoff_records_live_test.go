//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/hosttool"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const handoffRecordsUser = "legion-e2e"

type cliOutput struct {
	stdout, stderr []byte
}

func liveCheckout(t *testing.T) string {
	t.Helper()
	root := os.Getenv(testbuild.RootEnv)
	if root == "" {
		root = filepath.Join("..", "..", "..", "..")
	}
	root, err := filepath.Abs(root)
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func liveCLICheckout(t *testing.T) string {
	t.Helper()
	root := liveCheckout(t)
	if _, err := exec.LookPath("bun"); err != nil {
		t.Fatalf("bun is not on PATH, and the dispatch CLI runs under it: %v", err)
	}
	return root
}

func dispatchCLI(root string) string {
	if plugins := proofPluginsDir(); plugins != "" {
		return filepath.Join(plugins, "claude-envoy", "dist", "dispatch.js")
	}
	return filepath.Join(root, "packages", "envoy-client", "bin", "dispatch.ts")
}

type cliShell struct {
	t                         *testing.T
	dir, session, base, token string
	env                       []string
	bound                     context.Context
	cut                       func(why string)
}

func (s cliShell) bun(extra []string, program string, args ...string) (cliOutput, int) {
	s.t.Helper()
	bun, err := hosttool.Path("bun")
	if err != nil {
		s.t.Fatalf("the shell runs %s under bun: %v", program, err)
	}
	return s.run(extra, bun, append([]string{program}, args...)...)
}

func (s cliShell) run(extra []string, name string, args ...string) (cliOutput, int) {
	s.t.Helper()
	home := filepath.Join(s.dir, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		s.t.Fatal(err)
	}
	bound := s.bound
	if bound == nil {
		bound = testwait.Context(s.t)
	}
	command := exec.CommandContext(bound, name, args...)
	command.WaitDelay = time.Second
	command.Dir = s.dir
	command.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"TMPDIR=" + s.dir,
		"XDG_CONFIG_HOME=" + filepath.Join(s.dir, "config"),
		"XDG_STATE_HOME=" + filepath.Join(s.dir, "state"),
		"XDG_CACHE_HOME=" + filepath.Join(s.dir, "cache"),
		"ENVOY_CONFIG_FILE=" + filepath.Join(s.dir, "envoy.json"),
		"DISPATCH_STATE_DIR=" + filepath.Join(s.dir, "dispatch-state"),
		"DISPATCH_HOST=omp",
		"DISPATCH_SESSION_ID=" + s.session,
		"DISPATCH_URL=" + s.base,
	}
	if s.token != "" {
		command.Env = append(command.Env, "DISPATCH_TOKEN="+s.token)
	}
	command.Env = append(command.Env, s.env...)
	command.Env = append(command.Env, extra...)
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	err := command.Run()
	if bound.Err() != nil {
		why := fmt.Sprintf("run %s %s: gave up waiting for it to exit when its bound ended: %v", name, strings.Join(args, " "), err)
		if s.cut != nil {
			s.cut(why)
		}
		s.t.Fatal(why)
	}
	code := 0
	if err != nil {
		exit, ok := err.(*exec.ExitError)
		if !ok {
			s.t.Fatalf("run %s %s: %v", name, strings.Join(args, " "), err)
		}
		code = exit.ExitCode()
	}
	return cliOutput{stdout: stdout.Bytes(), stderr: stderr.Bytes()}, code
}

func headBody(issue, word, head string) []byte {
	return []byte(fmt.Sprintf("{\"schemaVersion\": 1, \"phase\": %q, \"issue\": %q, \"summary\": %q, \"head\": %q, \"proof\": [{\"criterion\": \"live\", \"observed\": %q}]}\n",
		word, issue, "worked against "+head, head, "the head this report names"))
}

func headCommit(issue, word string) string {
	sum := sha256.Sum256([]byte(issue + " " + word))
	return hex.EncodeToString(sum[:])[:40]
}

func digest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])[:16]
}

type handoffDispatch struct {
	*scratchDispatch
	client *http.Client
}

func (d *handoffDispatch) user(method, path string, body any, want int, into any) {
	d.t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		d.t.Fatal(err)
	}
	request, err := http.NewRequest(method, d.base+path, bytes.NewReader(encoded))
	if err != nil {
		d.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", handoffRecordsUser)
	status, answer := d.do(request)
	if status != want {
		d.t.Fatalf("Dispatch %s %s = %d %s, want %d", method, path, status, answer, want)
	}
	if into != nil {
		if err := json.Unmarshal(answer, into); err != nil {
			d.t.Fatalf("decode Dispatch's answer to %s %s: %v", method, path, err)
		}
	}
}

func (d *handoffDispatch) agentGet(path string, into any) {
	d.t.Helper()
	request, err := http.NewRequest(http.MethodGet, d.base+path, nil)
	if err != nil {
		d.t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+d.token)
	status, answer := d.do(request)
	if status != http.StatusOK {
		d.t.Fatalf("Dispatch GET %s = %d %s, want 200", path, status, answer)
	}
	if err := json.Unmarshal(answer, into); err != nil {
		d.t.Fatalf("decode Dispatch's answer to GET %s: %v", path, err)
	}
}

func (d *handoffDispatch) do(request *http.Request) (int, []byte) {
	d.t.Helper()
	response, err := d.client.Do(request)
	if err != nil {
		d.t.Fatalf("Dispatch %s %s: %v", request.Method, request.URL.Path, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		d.t.Fatalf("read Dispatch's answer to %s %s: %v", request.Method, request.URL.Path, err)
	}
	return response.StatusCode, answer
}

type handoffDispatchIssue struct {
	Title             string `json:"title"`
	Status            string `json:"status"`
	Rank              string `json:"rank"`
	LastSeq           int64  `json:"last_seq"`
	PrimaryArtifactID string `json:"primary_artifact_id"`
}

func (d *handoffDispatch) issue(key string) handoffDispatchIssue {
	var issue handoffDispatchIssue
	d.agentGet("/api/v1/issues/"+key, &issue)
	return issue
}

type handoffRecord struct {
	ID          string `json:"id"`
	IssueKey    string `json:"issue_key"`
	Phase       string `json:"phase"`
	Version     int    `json:"version"`
	Body        string `json:"body"`
	CreatedAt   string `json:"created_at"`
	StepSession string `json:"step_session"`
	Author      struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
		Act  *struct {
			Session       string `json:"session"`
			SessionProven bool   `json:"session_proven"`
		} `json:"act"`
	} `json:"author"`
}

func (d *handoffDispatch) handoffs(key string) []handoffRecord {
	d.t.Helper()
	path := "/api/v2/issues/" + key + "/handoffs"
	var page struct {
		Items []handoffRecord `json:"items"`
		Total int             `json:"total"`
	}
	d.agentGet(path, &page)
	if page.Items == nil || len(page.Items) != page.Total {
		d.t.Fatalf("GET %s: received %d handoffs in the fixture list, want all %d in items", path, len(page.Items), page.Total)
	}
	return page.Items
}

func (d *handoffDispatch) latest(key, word string) handoffRecord {
	d.t.Helper()
	path := "/api/v2/issues/" + key + "/handoffs?phase=" + word + "&sort=-version&limit=1&include=body"
	var page struct {
		Items []handoffRecord `json:"items"`
	}
	d.agentGet(path, &page)
	if len(page.Items) != 1 || page.Items[0].IssueKey != key || page.Items[0].Phase != word {
		d.t.Fatalf("GET %s: received %+v, want one handoff of %s in phase %s", path, page.Items, key, word)
	}
	return page.Items[0]
}
