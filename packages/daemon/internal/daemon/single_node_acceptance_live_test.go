//go:build e2e

package daemon

// The Hub supplies disposable repositories, distinct role Apps, signed deliveries and a probe PR.
// Those fixtures replace the proof-human sign-in, broker App login/permission proof, gh repo-view
// preflight, relay polling and rate-limit checks, and the external probe and blind-repository inputs.
// LEGION_E2E_SOURCE selects the binaries and image. Bazel supplies its own built Dispatch and image.
// The service helper uses Go JetStream fixture provisioning in place of the compose buckets job.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

const singleNodeRepository = "acme/single-node"

const singleNodeGitHubUser = "single-node-fixture-driver"

func singleNodeVerdict(t *testing.T, name string) func(string) {
	t.Helper()
	var unknown string
	t.Cleanup(func() {
		switch {
		case unknown != "":
			t.Logf("%s: UNKNOWN (%s)", name, unknown)
		case t.Failed():
			t.Logf("%s: FAIL (see failed check)", name)
		case t.Skipped():
			t.Logf("%s: UNKNOWN (see missing observation)", name)
		default:
			t.Logf("%s: PASS (teardown verified)", name)
		}
	})
	return func(reason string) {
		unknown = reason
		t.Fatal(reason)
	}
}

func singleNodeEvidence(t *testing.T) string {
	t.Helper()
	root := os.Getenv("LEGION_E2E_EVIDENCE_DIR")
	if root == "" {
		return t.TempDir()
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(root, t.Name()+"-")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("single-node evidence: %s", dir)
	return dir
}

func singleNodeRig(t *testing.T, ci bool, options deliveryRigOptions) (*deliveryRig, *singleNodeServices) {
	t.Helper()
	options.Project = singleNodeProjectKey()
	options.Repository = singleNodeRepository
	options.CI = ci
	operator, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("locate the operator home before isolating the daemon: %v", err)
	}
	rustup, cargo := os.Getenv("RUSTUP_HOME"), os.Getenv("CARGO_HOME")
	homes := singleNodeToolchainHomes(operator, rustup, cargo, "")
	t.Setenv("RUSTUP_HOME", homes["RUSTUP_HOME"])
	t.Setenv("CARGO_HOME", homes["CARGO_HOME"])
	options.WithoutDesignGate = true
	options.Hub = newDeliveryHub(t, options.Repository, ci)
	s := startSingleNodeServices(t, ci, options.Hub)
	options.Source, options.NATSURL, options.ListenerURL, options.WebhookURL = s.source, s.natsURL, s.listenerURL, s.webhookURL
	options.EnvoyToken, options.WebhookSecret = s.envoyToken, s.webhookSecret
	options.EnvoyAccountTokenFile = s.accountFile
	r := startDeliveryRig(t, options)
	// The rig discards work, state and private files. Its final scan covers the saved evidence,
	// including any files copied there from those directories and the configured key-file input.
	model := deliveryModelInputs()
	if model.route == "key-file" && model.file != "" && model.command == "" && r.modelUnavailable == "" {
		r.secretFiles = append(r.secretFiles, model.file)
	}
	if r.configPath != "" {
		want := singleNodeToolchainHomes(operator, rustup, cargo, r.stateDir)
		for _, key := range []string{"RUSTUP_HOME", "CARGO_HOME"} {
			if !slices.Contains(r.env, key+"="+want[key]) {
				t.Fatalf("daemon environment does not pin %s to the selected toolchain home", key)
			}
		}
		if !slices.Contains(r.paneEnv, "XDG_CONFIG_HOME="+want["XDG_CONFIG_HOME"]) {
			t.Fatal("rig pane environment does not select the daemon state directory's .config")
		}
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if data, err := s.listenerLog(ctx); err != nil {
			t.Errorf("read listener log: %v", err)
		} else {
			r.writeEvidence("logs/listener.log", data)
		}
	})
	singleNodeRepositoryCleanup(t, r)
	return r, s
}

func singleNodeTestInputs(t *testing.T, scenario string) singleNodeInputs {
	t.Helper()
	inputs, err := parseSingleNodeInputs(scenario, os.Getenv("LEGION_E2E_EXPECT"), os.Getenv("LEGION_E2E_TREE_STOP_CONTROL"))
	if err != nil {
		t.Fatal(err)
	}
	return inputs
}

type singleNodePull struct {
	Number         int
	State          string
	Merged         bool
	MergedAt       time.Time `json:"merged_at"`
	MergeCommitSHA string    `json:"merge_commit_sha"`
	Head           struct{ Ref, SHA string }
}

func singleNodeGitHub(ctx context.Context, r *deliveryRig, method, path string, data, result any) error {
	_, err := deliveryHTTP(ctx, r.githubClient, method, "https://api.github.com/repos/"+r.repository+path,
		"Authorization", "Bearer "+singleNodeGitHubUser, data, result)
	return err
}

func singleNodeRepositoryCleanup(t *testing.T, r *deliveryRig) {
	t.Helper()
	t.Cleanup(func() {
		t.Log("== teardown")
		r.stopDaemon()
		if r.tmux != "" && r.tmuxRoot != "" {
			r.killDeliveryTmux()
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		var before []singleNodePull
		if err := singleNodeGitHub(ctx, r, http.MethodGet, "/pulls?state=all&per_page=100", nil, &before); err != nil || before == nil {
			t.Errorf("could not enumerate Hub pull requests for cleanup: %v", err)
		}
		singleNodeAbortRuns(ctx, r)
		for _, pull := range before {
			if pull.State != "open" {
				continue
			}
			if err := singleNodeGitHub(ctx, r, http.MethodPatch, fmt.Sprintf("/pulls/%d", pull.Number), map[string]string{"state": "closed"}, nil); err != nil {
				t.Errorf("close Hub pull request %d: %v", pull.Number, err)
			}
		}
		type ref struct{ Ref string }
		var branches []ref
		if err := singleNodeGitHub(ctx, r, http.MethodGet, "/git/matching-refs/heads/", nil, &branches); err != nil {
			t.Errorf("list Hub branches for cleanup: %v", err)
		}
		for _, branch := range branches {
			name := strings.TrimPrefix(branch.Ref, "refs/heads/")
			if name == "main" {
				continue
			}
			if err := singleNodeGitHub(ctx, r, http.MethodDelete, "/git/refs/heads/"+url.PathEscape(name), nil, nil); err != nil {
				t.Errorf("delete Hub branch %s: %v", name, err)
			}
		}
		singleNodeRepositoryReadBack(ctx, r, before, "github-cleanup.json")
		if r.work != "" && r.configPath != "" {
			singleNodeSweepProcesses(ctx, r)
			singleNodeRepositoryReadBack(ctx, r, before, "github-cleanup-after-sweep.json")
		}
	})
}

func singleNodeRepositoryReadBack(ctx context.Context, r *deliveryRig, before []singleNodePull, evidence string) {
	t := r.t
	t.Helper()
	var after []singleNodePull
	if err := singleNodeGitHub(ctx, r, http.MethodGet, "/pulls?state=open&per_page=100", nil, &after); err != nil || after == nil || len(after) != 0 {
		t.Errorf("Hub open-pull read-back: %v, open pulls %v", err, after)
	}
	for _, pull := range before {
		var closed singleNodePull
		if err := singleNodeGitHub(ctx, r, http.MethodGet, fmt.Sprintf("/pulls/%d", pull.Number), nil, &closed); err != nil || closed.Number != pull.Number || closed.State != "closed" {
			t.Errorf("Hub pull %d read-back state %q: %v", pull.Number, closed.State, err)
		}
	}
	var branches []struct{ Ref string }
	if err := singleNodeGitHub(ctx, r, http.MethodGet, "/git/matching-refs/heads/", nil, &branches); err != nil || len(branches) != 1 || branches[0].Ref != "refs/heads/main" {
		t.Errorf("Hub ref read-back: %v, refs %v, want only main", err, branches)
	}
	r.evidenceJSON(evidence, map[string]any{"open_pulls": after, "refs": branches})
}

func singleNodeSweepProcesses(ctx context.Context, r *deliveryRig) {
	t := r.t
	t.Helper()
	library := filepath.Join(proofCheckoutRoot(t), "scripts", "e2e", "lib", "process-tree.sh")
	if err := singleNodeAwait(ctx, 35*time.Second, func(ctx context.Context) error {
		out, err := r.command(ctx, "bash", "-c",
			`. "$1" && stop_marked_processes "$2" && marked_processes "$2"`,
			"single-node-process-sweep", library, r.work).CombinedOutput()
		if err != nil || len(bytes.TrimSpace(out)) != 0 {
			return fmt.Errorf("sweep and read back marked processes: %v %s", err, out)
		}
		return nil
	}); err != nil {
		t.Errorf("verify run process sweep: %v", err)
	}
}

func singleNodeAbortRuns(ctx context.Context, r *deliveryRig) {
	r.t.Helper()
	runs := filepath.Join(r.evidence, "runs")
	dirs, err := os.ReadDir(runs)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		r.t.Errorf("enumerate staging runner directories: %v", err)
		return
	}
	for _, dir := range dirs {
		run := singleNodeRun{r: r, dir: filepath.Join(runs, dir.Name())}
		var manifest struct{ Issue string }
		if err := singleNodeReadJSON(filepath.Join(run.dir, "manifest.json"), &manifest); err != nil {
			r.t.Errorf("read staging runner manifest in %s for cleanup: %v", run.dir, err)
			continue
		}
		run.issue = manifest.Issue
		if _, err := run.runner(ctx, "cleanup", "--abort"); err != nil {
			r.t.Errorf("abort or clean up staging runner in %s: %v", run.dir, err)
		}
	}
}

type singleNodeRun struct {
	r          *deliveryRig
	dir, issue string
}

func newSingleNodeRun(r *deliveryRig, label, spec, plan, verification string) singleNodeRun {
	r.t.Helper()
	run := singleNodeRun{r: r, dir: filepath.Join(r.evidence, "runs", label)}
	// The runner makes its own directory but not the parent, which the script made with its
	// evidence directories.
	if err := os.MkdirAll(filepath.Dir(run.dir), 0o700); err != nil {
		r.t.Fatalf("make the staging runner directories' parent: %v", err)
	}
	args := []string{"--case", label}
	for _, input := range []struct{ name, markdown string }{{"spec", spec}, {"plan", plan}, {"verification", verification}} {
		if input.markdown != "" {
			file := filepath.Join(r.work, label+"-"+input.name+".md")
			writeProofFile(r.t, file, input.markdown)
			args = append(args, "--"+input.name+"-file", file)
		}
	}
	out := run.must("create", args...)
	var created struct{ Issue string }
	if err := json.Unmarshal(out, &created); err != nil || !strings.HasPrefix(created.Issue, r.project+"-") {
		r.t.Fatalf("staging runner did not return the created issue: %v %s", err, out)
	}
	run.issue = created.Issue
	return run
}

func (run singleNodeRun) runner(ctx context.Context, command string, args ...string) ([]byte, error) {
	cmd := singleNodeBun(ctx, run.r, "staging-run.ts", append([]string{command, "--run-dir", run.dir}, args...)...)
	cmd.Env = append(cmd.Env, "STAGING_RUN_TARGET=single-node", "STAGING_RUN_PROJECT="+run.r.project,
		"STAGING_RUN_REPOSITORY="+run.r.repository, "STAGING_RUN_DISPATCH_URL="+run.r.dispatchURL,
		"STAGING_RUN_SCRATCH_TOKEN="+run.r.dispatch.token)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		name := run.issue
		if name == "" {
			name = filepath.Base(run.dir)
		}
		return out, fmt.Errorf("staging runner %s for %s: %w: %s", command, name, err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

func (run singleNodeRun) must(command string, args ...string) []byte {
	run.r.t.Helper()
	out, err := run.runner(run.r.ctx(), command, args...)
	if err != nil {
		run.r.t.Fatal(err)
	}
	return out
}

func (run singleNodeRun) capture() string {
	if _, err := run.runner(run.r.t.Context(), "capture", "--label", "end"); err != nil {
		run.r.t.Logf("capture incomplete: %v", err)
	}
	return filepath.Join(run.dir, "snapshots", "end")
}

func (run singleNodeRun) evidence(name string, data []byte) {
	run.r.writeEvidence(filepath.Join("runs", filepath.Base(run.dir), name), data)
}

func singleNodeBun(ctx context.Context, r *deliveryRig, script string, args ...string) *exec.Cmd {
	path := filepath.Join(proofCheckoutRoot(r.t), "scripts", "e2e", script)
	cmd := r.command(ctx, r.bun, append([]string{path}, args...)...)
	cmd.Env = append(cmd.Env, "GH_TOKEN="+singleNodeGitHubUser, "GH_PROMPT_DISABLED=1")
	// The compiled gh goes first, so the runner's "gh" is not a wrapper that hands the call on.
	// The last PATH entry wins.
	if r.ghDir != "" {
		cmd.Env = append(cmd.Env, "PATH="+r.ghDir+string(os.PathListSeparator)+singleNodeEnvValue(cmd.Env, "PATH"))
	}
	return cmd
}

func singleNodeEnvValue(env []string, name string) string {
	value := ""
	for _, entry := range env {
		if key, v, ok := strings.Cut(entry, "="); ok && key == name {
			value = v
		}
	}
	return value
}

func singleNodeCounterInstall(r *deliveryRig, dsn string) string {
	r.t.Helper()
	file := filepath.Join(r.private, "counter-store-dsn")
	writeProofFile(r.t, file, dsn+"\n")
	r.secretFiles = append(r.secretFiles, file)
	if out, err := singleNodeBun(r.t.Context(), r, "daemon-writes.ts", "install", "--dsn-file", file).CombinedOutput(); err != nil {
		r.t.Fatalf("install daemon write audit: %v %s", err, out)
	}
	return file
}

var singleNodeGeneratedTask = regexp.MustCompile(`^generated/[a-z]+/[0-9]+/.*#([^#@]+)@[0-9]+$`)

func singleNodeTask(name string) string {
	if match := singleNodeGeneratedTask.FindStringSubmatch(name); len(match) == 2 {
		return match[1]
	}
	return name
}

type singleNodeSteps struct {
	Issue string
	Tasks []deliveryStepTask
}

func singleNodePlanAnswer(file string) (string, bool, error) {
	data, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	calls := map[string]bool{}
	var answer string
	var found bool
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		var row struct {
			Message struct {
				Role, ToolName, ToolCallID string
				Content                    []struct {
					Type, Name, ID, Text string
					Arguments            struct{ Op string }
				}
			}
		}
		if json.Unmarshal(line, &row) != nil {
			continue
		}
		msg := row.Message
		switch {
		case msg.Role == "assistant":
			for _, item := range msg.Content {
				if item.Type == "toolCall" && item.Name == "legion" && item.Arguments.Op == "register_plan" && item.ID != "" {
					calls[item.ID] = true
				}
			}
		case msg.Role == "toolResult" && msg.ToolName == "legion" && calls[msg.ToolCallID] && msg.Content != nil:
			var text []string
			for _, item := range msg.Content {
				if item.Type == "text" {
					text = append(text, item.Text)
				}
			}
			answer, found = strings.Join(text, "\n"), true
		}
	}
	return answer, found, nil
}
