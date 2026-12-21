package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/answer"
	"github.com/sjawhar/legion/daemon/internal/answerchains"
	"github.com/sjawhar/legion/daemon/internal/answerloop"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/omprpc"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbin"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// chainWiring uses the stopped machine, real store and question hand-off of answer_wiring_test.
// Its engine call is replaceable, but the per-question chain read is the one attachAnswers uses.
type chainWiring struct {
	st             *store.Store
	s              *supervision
	c              supervise.ClaimView
	cfg            config.Config
	w              *workflowRuntime
	omp, dir, file string
	environ        []string
	log            testlog.Buffer
}

func newChainWiring(t *testing.T) *chainWiring {
	t.Helper()
	omp, err := filepath.EvalSymlinks(testbin.OMP(t))
	if err != nil {
		t.Fatal(err)
	}
	st, s, m := answerMachine(t, fake.NewRuntime(), supervise.StateSuspended, supervise.SuspendedByOperator)
	r := &chainWiring{st: st, s: s, c: m.View(), omp: omp, dir: t.TempDir()}
	r.file = writeChainWiringFile(t, r.dir, "2026-12-06T00-00-00.000Z_"+r.c.Session+".jsonl", "")
	r.cfg = config.Config{
		Project: strings.ToUpper(r.c.Project), StateDir: t.TempDir(), OmpInvocation: shellprefix.Word(omp),
		Answers: &config.Answers{}, RoleConfigFiles: map[claim.Role][]string{},
		Runtime: config.Runtime{Tmux: &config.Tmux{}},
	}
	r.environ = []string{"LEGION_OMP_PATH=" + omp, "PATH=/usr/local/bin:/usr/bin:/bin", "TMPDIR=" + t.TempDir(), "LANG=C.UTF-8"}
	r.w = &workflowRuntime{
		pool: st.Pool(), records: projectRecords{project: r.cfg.Project, Store: record.NewStore()},
		answers: &answering{start: procgroup.NoReaper}, log: slog.New(slog.NewJSONHandler(&r.log, nil)),
	}
	testbin.OMPHome(t, omp, answerChainsHome(r.dir))
	return r
}

func (r *chainWiring) loop(t *testing.T, runAnswer func(context.Context, answer.Request) (answer.Reply, error), configure ...func(*answerloop.Config)) *answerloop.Loop {
	t.Helper()
	cfg := answerQuestionLoopConfig(t, r.st, r.s, r.c, r.file, r.cfg, plan{project: r.c.Project},
		r.w.answerWithChains(r.cfg, r.s.runtime, r.st, r.dir, r.environ, runAnswer))
	cfg.Log = r.w.log
	for _, change := range configure {
		change(&cfg)
	}
	loop, err := answerloop.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	runAnswerLoop(t, t.Context(), loop)
	return loop
}

func writeChainWiringFile(t *testing.T, dir, name, body string) string {
	t.Helper()
	file := filepath.Join(dir, name)
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

// ompConfig prepares an independent pinned settings read under the launch's whole overlay list.
func (r *chainWiring) ompConfig(t *testing.T, overlays []string, args ...string) *exec.Cmd {
	t.Helper()
	home := t.TempDir()
	testbin.OMPHome(t, r.omp, home)
	cmd := exec.CommandContext(testwait.Context(t), r.omp, args...)
	cmd.Dir = "/"
	cmd.Env = append(append([]string{}, r.environ...), "HOME="+home, "PI_CONFIG_FILES="+strings.Join(overlays, ":"))
	return cmd
}

// printed is the value the pinned Oh My Pi prints for `config get <key> --json` under the launch's
// whole list, in a run of its own, apart from the wiring's read.
func (r *chainWiring) printed(t *testing.T, overlays []string, key string) json.RawMessage {
	t.Helper()
	cmd := r.ompConfig(t, overlays, "config", "get", key, "--json")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("Oh My Pi config get %s under PI_CONFIG_FILES=%q: %v\n%s", key, strings.Join(overlays, ":"), err, out)
	}
	var printed struct {
		Value json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal(out, &printed); err != nil {
		t.Fatalf("Oh My Pi printed %q: %v", out, err)
	}
	return printed.Value
}

// listed reads both settings from one independent `config list --json` invocation. RawMessage
// keeps every role value and both objects' key order without a Go map round trip.
func (r *chainWiring) listed(t *testing.T, overlays []string) answerchains.Settings {
	t.Helper()
	cmd := r.ompConfig(t, overlays, "config", "list", "--json")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("Oh My Pi config list under PI_CONFIG_FILES=%q: %v\n%s%s", strings.Join(overlays, ":"), err, stdout.String(), stderr.String())
	}
	type entry struct {
		Value json.RawMessage `json:"value"`
	}
	var printed struct {
		Chains entry `json:"retry.fallbackChains"`
		Roles  entry `json:"modelRoles"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &printed); err != nil {
		t.Fatalf("Oh My Pi printed no JSON listing: %v", err)
	}
	return answerchains.Settings{FallbackChains: printed.Chains.Value, ModelRoles: printed.Roles.Value}
}

// chainJSONTokens compares values without losing member order or changing raw role types.
func chainJSONTokens(t *testing.T, raw json.RawMessage) []json.Token {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var tokens []json.Token
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			return tokens
		}
		if err != nil {
			t.Fatalf("invalid JSON %s: %v", raw, err)
		}
		tokens = append(tokens, token)
	}
}

func requireChainJSON(t *testing.T, setting string, got, want json.RawMessage) {
	t.Helper()
	if !reflect.DeepEqual(chainJSONTokens(t, got), chainJSONTokens(t, want)) {
		t.Fatalf("%s = %s, want the complete raw object in its key order: %s", setting, got, want)
	}
}

// printedChains parses both complete raw objects from an independent pinned list, returns them
// with the parsed chains, and checks them against independent get reads. Every requested key must
// have a nonempty configured chain.
func (r *chainWiring) printedChains(t *testing.T, overlays []string, keys ...string) (answer.FallbackChains, answerchains.Settings) {
	t.Helper()
	printed := r.listed(t, overlays)
	requireChainJSON(t, "retry.fallbackChains from list and get", printed.FallbackChains, r.printed(t, overlays, "retry.fallbackChains"))
	requireChainJSON(t, "modelRoles from list and get", printed.ModelRoles, r.printed(t, overlays, "modelRoles"))
	chains, err := answer.ParseFallbackChains(printed.FallbackChains, printed.ModelRoles)
	if err != nil {
		t.Fatalf("Oh My Pi printed chains %s and raw roles %s: %v", printed.FallbackChains, printed.ModelRoles, err)
	}
	var keyed map[string][]string
	if err := json.Unmarshal(printed.FallbackChains, &keyed); err != nil {
		t.Fatal(err)
	}
	for _, key := range keys {
		if len(keyed[key]) == 0 {
			t.Fatalf("Oh My Pi's configured chains %s have no nonempty %s chain", printed.FallbackChains, key)
		}
	}
	return chains, printed
}

const chainModelRolesMarker = "LEGION_TEST_MODEL_ROLES="

// The literal settings import is the one probe.mjs uses. The callback observes the host's native
// settings after session initialization; it changes no settings, tools, providers or prompts.
const chainModelRolesProbe = `import type { ExtensionAPI } from "@oh-my-pi/pi-coding-agent";
export default function observeNativeModelRoles(api: ExtensionAPI): void {
  api.on("session_start", async () => {
    const { settings } = await import("@oh-my-pi/pi-coding-agent/config/settings");
    process.stderr.write("` + chainModelRolesMarker + `" + JSON.stringify(settings.getModelRoles()) + "\n");
  });
}
`

func observedChainModelRoles(t *testing.T, stderr string) json.RawMessage {
	t.Helper()
	var marked []string
	for _, line := range strings.Split(stderr, "\n") {
		if value, ok := strings.CutPrefix(line, chainModelRolesMarker); ok {
			marked = append(marked, value)
		}
	}
	if len(marked) != 1 {
		t.Fatalf("native settings observer printed %d role records, want exactly one:\n%s", len(marked), stderr)
	}
	raw := json.RawMessage(marked[0])
	if value := bytes.TrimSpace(raw); !json.Valid(raw) || len(value) == 0 || value[0] != '{' {
		t.Fatalf("native settings observer printed no complete JSON object: %s", raw)
	}
	return raw
}

// nativeModelRoles observes the asking agent's normalized roles in an independent pinned host.
// Like verifySessionStorage, RPC with EOF and --no-session initializes without a prompt or a
// restored session. The fresh profile and explicit environment contain no live session store.
func (r *chainWiring) nativeModelRoles(t *testing.T, overlays []string, models, probe string, start procgroup.Starter) json.RawMessage {
	t.Helper()
	home := t.TempDir()
	testbin.OMPHome(t, r.omp, home)
	testbin.WriteOMPProfile(t, home, models, "{}\n")
	cmd := exec.CommandContext(testwait.Context(t), r.omp, "--mode", "rpc", "--no-session", "--no-tools", "--no-skills", "--no-rules",
		"--no-context-files", "--no-extensions", "--no-lsp", "--extension", probe)
	cmd.Dir = "/"
	cmd.Env = append(testbin.OMPEnviron(home), "PI_CONFIG_FILES="+strings.Join(overlays, ":"), "LANG=C.UTF-8")
	if tmp, ok := envValue(r.environ, "TMPDIR"); ok {
		cmd.Env = append(cmd.Env, "TMPDIR="+tmp)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	procgroup.Configure(cmd)
	if err := procgroup.Run(cmd, start); err != nil {
		t.Fatalf("native agent settings observer: %v\n%s%s", err, stdout.String(), stderr.String())
	}
	return observedChainModelRoles(t, stderr.String())
}

// Start the pinned Oh My Pi without a prompt so it creates its own session
// schema. The answer process itself starts with schema creation disabled.
func (r *chainWiring) prepareAuditSessionStore(t *testing.T, dsnFile, models string) {
	t.Helper()
	home := t.TempDir()
	testbin.OMPHome(t, r.omp, home)
	testbin.WriteOMPProfile(t, home, models, "{}\n")
	client, err := omprpc.Start(omprpc.Spec{
		Path: r.omp,
		Args: []string{"--mode", "rpc", "--no-tools", "--no-skills", "--no-rules", "--no-context-files", "--no-extensions", "--no-lsp"},
		Env: append(testbin.OMPEnviron(home), ompsessions.StorageVariable+"="+ompsessions.SQLStorage,
			ompsessions.DSNFileVariable+"="+dsnFile, "OMP_SESSION_SQL_CREATE_TABLE=1"),
		Dir: r.dir, Start: procgroup.NoReaper,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if _, err := client.Ready(testwait.Context(t)); err != nil {
		t.Fatalf("Oh My Pi did not initialize its test session schema: %v", err)
	}
}

func captureChainRequest(seen chan<- answer.Request) func(context.Context, answer.Request) (answer.Reply, error) {
	return func(_ context.Context, req answer.Request) (answer.Reply, error) {
		seen <- req
		return answer.Reply{Kind: answer.Answered, Text: "The test passed."}, nil
	}
}

func TestAStoppedAgentsAnswerCarriesTheChainsOhMyPiReadsFromItsWholeOverlayList(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"the roles own overlay", "an experiment arms overlay", "operator and role keys compose"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newChainWiring(t)
			own := writeChainWiringFile(t, r.dir, "tester.yml", "retry:\n  fallbackChains:\n    default: [anthropic/claude-opus-5-5, openai/gpt-5.2]\n")
			r.cfg.RoleConfigFiles[r.c.Role] = []string{own}
			overlays := []string{own}
			keys := []string{"default"}
			switch name {
			case "an experiment arms overlay":
				arm := writeChainWiringFile(t, r.dir, "arm.yml", "retry:\n  fallbackChains:\n    slow: [anthropic/claude-sonnet-5-5]\n")
				r.cfg.Projects = map[string]config.Project{r.cfg.Project: {Experiments: []config.Experiment{{
					Name: "answer-chains", Unit: config.ExperimentTree, Mode: config.ExperimentOn, OnVariant: "treatment",
					Variants: []config.Variant{{Name: "treatment", ConfigFiles: []string{arm}}},
				}}}}
				// The assignment belongs to the tree, not the asking issue. A reader that uses the
				// issue key for both misses the arm, even though it can read the role's own chain.
				root := r.cfg.Project + "-2"
				if err := store.Transact(t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
					records := record.NewStore()
					issue, err := records.Issue(ctx, tx, r.c.Issue)
					if err != nil {
						return err
					}
					tree := *issue
					tree.Key, tree.Tree = root, root
					if _, err := seedIssueAt(ctx, tx, records, tree, tree.Phase); err != nil {
						return err
					}
					issue.Tree = root
					if _, err := seedIssueAt(ctx, tx, records, *issue, issue.Phase); err != nil {
						return err
					}
					now := time.Now()
					_, err = records.PutAssignments(ctx, tx, root, []record.Assignment{{
						Experiment: "answer-chains", Unit: "tree", Variant: "treatment", Mode: "on", DrawnAt: &now,
					}})
					return err
				}); err != nil {
					t.Fatal(err)
				}
				overlays = append(overlays, arm)
				keys = append(keys, "slow")
			case "operator and role keys compose":
				operator := writeChainWiringFile(t, r.dir, "operator.yml", "retry:\n  fallbackChains:\n    slow: [openai/gpt-5.2]\n")
				r.cfg.Runtime.Tmux.PiConfigFiles = []string{operator}
				overlays = []string{operator, own}
				keys = append(keys, "slow")
			}
			want, _ := r.printedChains(t, overlays, keys...)
			seen := make(chan answer.Request, 1)
			loop := r.loop(t, captureChainRequest(seen))
			receiveAnswerQuestion(t, loop, r.c, "whole-list")
			got := testwait.Receive(t, "the stopped agent's engine request", seen)
			if got.Agent.Role != r.c.Role || got.Agent.Issue != r.c.Issue || !reflect.DeepEqual(got.FallbackChains, want) {
				t.Fatalf("engine request for %+v carries fallback chains and model roles %#v, want role %s, issue %s and Oh My Pi's fallback chains and model roles %#v", got.Agent, got.FallbackChains, r.c.Role, r.c.Issue, want)
			}
		})
	}
}

type chainLaunchRuntime struct {
	runtime.Runtime
	read func(context.Context, claim.Token, claim.Role, []runtime.Variant) ([]string, error)
}

func (r chainLaunchRuntime) LaunchOverlays(ctx context.Context, token claim.Token, role claim.Role, variants []runtime.Variant) ([]string, error) {
	return r.read(ctx, token, role, variants)
}

func TestAKeptPodsAnswerReadsNativeChainsFromItsEffectiveLaunchOverlays(t *testing.T) {
	t.Parallel()
	for _, empty := range []bool{false, true} {
		t.Run(fmt.Sprintf("empty-record=%t", empty), func(t *testing.T) {
			t.Parallel()
			r := newChainWiring(t)
			overlay := func(name, chain, model string) string {
				return writeChainWiringFile(t, r.dir, name, fmt.Sprintf(
					"retry:\n  fallbackChains:\n    %s: [%s]\nmodelRoles:\n  %s: %s\n", chain, model, chain, model))
			}
			opA := overlay("operator-a.yml", "vision", "openai/gpt-5.2")
			opB := overlay("operator-b.yml", "vision", "anthropic/claude-opus-5-5")
			removed := overlay("removed.yml", "slow", "anthropic/claude-sonnet-5-5")
			roleA := overlay("role-a.yml", "default", "openai/gpt-5.2")
			roleB := overlay("role-b.yml", "default", "anthropic/claude-opus-5-5")
			added := overlay("added.yml", "smol", "anthropic/claude-haiku-4-5")
			addedRole := overlay("role-added.yml", "plan", "openai/gpt-5.2")
			r.cfg.Runtime = config.Runtime{Kubernetes: &config.Kubernetes{Pod: config.PodConfig{
				Env: map[string]string{"PI_CONFIG_FILES": strings.Join([]string{opB, opA, added}, ":")},
			}}}
			r.cfg.RoleConfigFiles[r.c.Role] = []string{roleB, roleA, addedRole}
			effective := []string{opA, opB, removed, roleA, roleB}
			if empty {
				effective = nil
			}
			r.s.runtime = chainLaunchRuntime{Runtime: r.s.runtime, read: func(_ context.Context, token claim.Token, role claim.Role, variants []runtime.Variant) ([]string, error) {
				if token != r.c.Token || role != r.c.Role || len(variants) != 0 {
					t.Errorf("launch query = %s, %s, %+v; want exact token %s and base role %s without variants", token, role, variants, r.c.Token, r.c.Role)
				}
				return effective, nil
			}}
			want, _ := r.printedChains(t, effective)
			printed := r.listed(t, []string{opB, opA, added, roleB, roleA, addedRole})
			current, err := answer.ParseFallbackChains(printed.FallbackChains, printed.ModelRoles)
			if err != nil {
				t.Fatalf("Oh My Pi printed current chains %s and raw roles %s: %v", printed.FallbackChains, printed.ModelRoles, err)
			}
			if reflect.DeepEqual(want, current) {
				t.Fatal("the effective and current lists produce the same native settings, so this case proves no mismatch")
			}
			started := make(chan *exec.Cmd, 2)
			r.w.answers.start = func(cmd *exec.Cmd) (func(), error) {
				started <- cmd
				return procgroup.NoReaper(cmd)
			}
			seen := make(chan answer.Request, 1)
			loop := r.loop(t, captureChainRequest(seen))
			receiveAnswerQuestion(t, loop, r.c, "kept-overlays")
			got := testwait.Receive(t, "the kept pod's engine request after the native read", seen)
			if got.Agent.Token != r.c.Token || !reflect.DeepEqual(got.FallbackChains, want) {
				t.Fatalf("engine request for %+v carries %#v, want native chains and raw model roles %#v from the effective list", got.Agent, got.FallbackChains, want)
			}
			if len(started) != 1 {
				t.Fatalf("native reads = %d, want exactly one", len(started))
			}
			if files, _ := envValue((<-started).Env, "PI_CONFIG_FILES"); files != strings.Join(effective, ":") {
				t.Errorf("native PI_CONFIG_FILES = %q, want the complete effective list %q", files, strings.Join(effective, ":"))
			}
		})
	}
}

func TestAnUnreadableAskingRoleOverlayLeavesTheAnswerWithoutChainsAndLogsItsFileAndRole(t *testing.T) {
	t.Parallel()
	r := newChainWiring(t)
	own := writeChainWiringFile(t, r.dir, "tester.yml", "retry:\n  fallbackChains:\n    default: [anthropic/claude-sonnet-5-5]\n")
	missing := filepath.Join(r.dir, "unreadable.yml")
	r.cfg.RoleConfigFiles[r.c.Role] = []string{own, missing}
	seen := make(chan answer.Request, 1)
	loop := r.loop(t, captureChainRequest(seen))
	receiveAnswerQuestion(t, loop, r.c, "unreadable")
	if got := testwait.Receive(t, "the request without a partial chain", seen); !reflect.DeepEqual(got.FallbackChains, answer.FallbackChains{}) {
		t.Fatalf("engine request carries %v, want the zero value, no chain: one overlay cannot be read", got.FallbackChains)
	}
	lines := loggedMessages(t, r.log.String(), "answer chains: the daemon cannot read an overlay of the asking role, so its question carries no fallback chains")
	if len(lines) != 1 || lines[0]["level"] != "WARN" || lines[0]["role"] != string(r.c.Role) || lines[0]["file"] != missing || lines[0]["error"] == nil {
		t.Fatalf("log = %v, want one warning naming %s, %s and the read error", lines, r.c.Role, missing)
	}
}

func TestTheAskingAgentsChainReadUsesTheAnswersStarterExactlyOnce(t *testing.T) {
	t.Parallel()
	r := newChainWiring(t)
	own := writeChainWiringFile(t, r.dir, "tester.yml", "retry:\n  fallbackChains:\n    default: [anthropic/claude-sonnet-5-5]\n")
	r.cfg.RoleConfigFiles[r.c.Role] = []string{own}
	want, _ := r.printedChains(t, []string{own})
	started := make(chan *exec.Cmd, 2)
	r.w.answers.start = func(cmd *exec.Cmd) (func(), error) {
		started <- cmd
		return procgroup.NoReaper(cmd)
	}
	seen := make(chan answer.Request, 1)
	loop := r.loop(t, captureChainRequest(seen))
	receiveAnswerQuestion(t, loop, r.c, "starter")
	got := testwait.Receive(t, "the engine request after its chain read", seen)
	if !reflect.DeepEqual(got.FallbackChains, want) {
		t.Fatalf("engine request carries fallback chains and model roles %#v, want Oh My Pi's fallback chains and model roles %#v", got.FallbackChains, want)
	}
	if len(started) != 1 {
		t.Fatalf("the question started %d commands through the answer's starter, want exactly one chain read", len(started))
	}
	cmd := <-started
	if want := []string{"/bin/sh", "-c", "exec " + r.cfg.OmpInvocation + " config list --json"}; !reflect.DeepEqual(cmd.Args, want) {
		t.Fatalf("starter ran %q, want %q", cmd.Args, want)
	}
	if files, _ := envValue(cmd.Env, "PI_CONFIG_FILES"); files != own {
		t.Errorf("starter's PI_CONFIG_FILES = %q, want %q", files, own)
	}
	if home, _ := envValue(cmd.Env, "HOME"); home != answerChainsHome(r.dir) {
		t.Errorf("starter's HOME = %q, want %q", home, answerChainsHome(r.dir))
	}
	if work := answer.WorkDirectory(r.dir); filepath.Dir(cmd.Dir) != work || !strings.HasPrefix(filepath.Base(cmd.Dir), "answer-") {
		t.Errorf("starter's directory = %q, want an answer-* directory directly under the engine's work directory %s", cmd.Dir, work)
	}
}

func TestEachQuestionReadsTheAskingRolesChainsAgain(t *testing.T) {
	t.Parallel()
	r := newChainWiring(t)
	own := writeChainWiringFile(t, r.dir, "tester.yml", "retry:\n  fallbackChains:\n    default: [anthropic/claude-sonnet-5-5]\n")
	r.cfg.RoleConfigFiles[r.c.Role] = []string{own}
	seen := make(chan answer.Request, 1)
	loop := r.loop(t, captureChainRequest(seen))
	for i, selector := range []string{"anthropic/claude-sonnet-5-5", "openai/gpt-5.2"} {
		roles := fmt.Sprintf(`{"default":%q,"plan":[%q],"smol":null}`, selector, selector)
		writeChainWiringFile(t, r.dir, "tester.yml", "retry:\n  fallbackChains:\n    default: ["+selector+"]\nmodelRoles: "+roles+"\n")
		receiveAnswerQuestion(t, loop, r.c, fmt.Sprintf("question-%d", i))
		want, _ := r.printedChains(t, []string{own})
		if got := testwait.Receive(t, "the engine request with the current fallback chains and model roles", seen); !reflect.DeepEqual(got.FallbackChains, want) {
			t.Fatalf("question %d carries stale fallback chains and model roles %#v, want the current overlay's model %s and raw roles %s", i, got.FallbackChains, selector, roles)
		}
	}
}

const chainResponseCreated = "event: response.created\ndata: {\"type\":\"response.created\",\"sequence_number\":0,\"response\":{\"id\":\"resp_1\",\"object\":\"response\",\"created_at\":1,\"status\":\"in_progress\",\"model\":\"gpt-5.2\",\"output\":[]}}\n\n"
const chainJudgeRoles = "anthropic/claude-haiku-5-5, anthropic/claude-sonnet-5-5, openai/gpt-5.2"
const chainVisionNativeRoles = `{"default":"anthropic/claude-sonnet-5-5","vision":"openai/gpt-5.2","plan":"anthropic/claude-haiku-5-5,anthropic/claude-sonnet-5-5","judge":"` + chainJudgeRoles + `"}`

type answerChainCase struct {
	name, chains, roles, model string
	nativeRoles, inherited     bool
	firstFailure               func(*testing.T, http.ResponseWriter)
	withoutFallback            bool
	auditControl               string
	postgres                   bool
}

func TestAnAnswerUsesTheNextModelAfterAProviderFailureAndPostsItsReply(t *testing.T) {
	t.Parallel()
	// Use a configured provider without discovery so the negative controls can require
	// zero HTTP requests to that endpoint, not just zero model completions.
	const chain = `{"openai/gpt-5.2":["transport-fallback/claude-sonnet-5-5"]}`
	var cases []answerChainCase
	for _, failure := range []struct {
		name string
		send func(*testing.T, http.ResponseWriter)
	}{
		{"http_503", func(t *testing.T, w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			if _, err := io.WriteString(w, `{"error":{"type":"server_error","message":"The provider is unavailable."}}`); err != nil {
				t.Errorf("write the HTTP 503 response: %v", err)
			}
		}},
		{"dropped_stream", func(t *testing.T, w http.ResponseWriter) {
			w.Header().Set("Content-Type", "text/event-stream")
			// Flush a valid opening event, then close before the declared body length
			// and before any terminal event. This is not a clean SSE EOF or an error event.
			w.Header().Set("Content-Length", fmt.Sprint(len(chainResponseCreated)+1024))
			if _, err := io.WriteString(w, chainResponseCreated); err != nil {
				t.Errorf("write the opening event: %v", err)
			}
			if err := http.NewResponseController(w).Flush(); err != nil {
				t.Errorf("flush the opening event before the connection closes: %v", err)
			}
		}},
	} {
		cases = append(cases,
			answerChainCase{name: failure.name + "/with_chain", chains: chain, roles: `{}`, model: "claude-sonnet-5-5", firstFailure: failure.send},
			answerChainCase{name: failure.name + "/without_chain", chains: `{}`, roles: `{}`, model: "claude-sonnet-5-5", firstFailure: failure.send, withoutFallback: true},
		)
	}
	testAnswerChain(t, cases)
}

func TestA10NoUnconfiguredFallbackRequestAfterRefusalOrProviderFailure(t *testing.T) {
	for _, failure := range []string{"refusal", "provider_failure"} {
		t.Run(failure, func(t *testing.T) {
			c := answerChainCase{
				name: "no_successor", chains: `{}`, roles: `{}`, inherited: true,
				model: "claude-sonnet-5-5", withoutFallback: true,
			}
			if failure == "provider_failure" {
				c.firstFailure = func(t *testing.T, w http.ResponseWriter) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusServiceUnavailable)
					if _, err := io.WriteString(w, `{"error":{"type":"server_error","message":"The provider is unavailable."}}`); err != nil {
						t.Errorf("write provider failure: %v", err)
					}
				}
			}
			mutant := c
			mutant.name, mutant.auditControl = "control_inject_unconfigured_failed_request", "unconfigured_successor"
			files := []answerChainCase{c, mutant}
			testAnswerChain(t, append(files, a10PostgresChainCases(files)...))
		})
	}
}

func TestA12ListedLastModelRefusesOnPenultimateCallAndThirdModelReplies(t *testing.T) {
	c := answerChainCase{
		name: "saved_second_model_then_third", chains: `{"openai/gpt-5.2":["anthropic/claude-haiku-5-5"]}`,
		roles:     `{"default":"unused-default/model-a","plan":"openai/gpt-5.2","smol":"anthropic/claude-haiku-5-5"}`,
		inherited: true, model: "claude-haiku-5-5",
	}
	mutant := c
	mutant.name, mutant.auditControl, mutant.withoutFallback = "control_force_first_listed_model", "force_first_listed", true
	files := []answerChainCase{c, mutant}
	testAnswerChain(t, append(files, a10PostgresChainCases(files)...))
}

func a10PrimaryModelRequests(primary, firstListed int32) error {
	if primary < 1 || firstListed != 0 {
		return fmt.Errorf("saved model got %d requests, first-listed or unconfigured model got %d", primary, firstListed)
	}
	return nil
}

func a10PostgresChainCases(files []answerChainCase) []answerChainCase {
	cases := slices.Clone(files)
	for i := range cases {
		cases[i].name += "_postgres"
		cases[i].postgres = true
	}
	return cases
}

// TestARefusedAnswerUsesTheNextModelOfTheAskingRolesChainAndPostsItsReply answers the stopped
// tester through the engine and the pinned Oh My Pi, and the stand-in of the session's model
// refuses the answer's first call. Each case's overlay gives the session's model a chain to a
// stand-in Anthropic model, and that stand-in's reply names the model the call asked for, so the
// posted reply shows which model answered. The tied cases give the session's model two keys with
// different chains: the plain selector and the same selector with a leading space, which Oh My
// Pi trims, so both keys match at the same priority and their order alone decides the chain
// (answer's TestFallbackChainKeyOrderDecidesTiedModelSelection). The plain key sorts after the
// spaced one, so a daemon that sorts the keys, or otherwise loses Oh My Pi's order, answers
// "plain key before spaced key" on the wrong model.
//
// The vision case assigns vision the session's model, with default, a plan role that no chain key
// names, assigned an array, and a null smol role beside it. The array is plan's, not vision's: Oh
// My Pi joins an array with commas, and fallback resolution parses a role's whole assignment as one
// selector (getRetryFallbackPrimarySelector in session/retry-fallback-chains.ts at the pin), so a
// role assigned a joined list matches no session model, in the agent's run as in the answer. The
// complete raw record must reach the request; only the answering Oh My Pi may normalize the array
// or omit the null role. The inherited-default case configures a chain under default alone, with
// default on model A and plan on the restored session's model B. A refusal from B must reach the
// chain's model C, and model A's endpoint must get no request at all, a catalog read included.
// Both cases fail if Go keeps only the assignments of chain keys. Every case compares the engine
// request with the complete raw objects from independent pinned list and get reads, in their key
// order.
//
// Both provider stand-ins answer their provider's model catalog, GET /v1/models, with an empty
// list, as answer's stand-in does (standIn.serve). The Anthropic stand-in also answers its token
// count. Each stand-in refuses every other request but its model call. Model A's endpoint answers
// nothing: its provider is a models.yml provider of its own, unused-default, which names no
// `discovery:`, and the pinned Oh My Pi reads a catalog only for its built-in providers and for a
// configured provider that names one (#collectBuiltInModelManagerOptions and the `discovery`
// check of the configured providers in config/model-registry.ts at the pin).
func TestARefusedAnswerUsesTheNextModelOfTheAskingRolesChainAndPostsItsReply(t *testing.T) {
	t.Parallel()
	const plain = `"openai/gpt-5.2": ["anthropic/claude-haiku-5-5"]`
	const spaced = `" openai/gpt-5.2": ["anthropic/claude-sonnet-5-5"]`
	testAnswerChain(t, []answerChainCase{
		{name: "an ordinary chain", chains: `{"openai/gpt-5.2": ["anthropic/claude-sonnet-5-5"]}`, roles: `{}`, model: "claude-sonnet-5-5"},
		{name: "plain key before spaced key", chains: "{" + plain + ", " + spaced + "}", roles: `{}`, model: "claude-haiku-5-5"},
		{name: "spaced key before plain key", chains: "{" + spaced + ", " + plain + "}", roles: `{}`, model: "claude-sonnet-5-5"},
		{
			name: "a vision role's chain", chains: `{"vision": ["anthropic/claude-haiku-5-5"]}`,
			roles: `{"default":"anthropic/claude-sonnet-5-5","vision":"openai/gpt-5.2","plan":["anthropic/claude-haiku-5-5","anthropic/claude-sonnet-5-5"],"smol":null,"judge":"` + chainJudgeRoles + `"}`,
			model: "claude-haiku-5-5", nativeRoles: true,
		},
		{
			name: "an inherited default chain", chains: `{"default":["anthropic/claude-haiku-5-5"]}`,
			roles: `{"default":"unused-default/model-a","plan":"openai/gpt-5.2"}`,
			model: "claude-haiku-5-5", inherited: true,
		},
	})
}

func testAnswerChain(t *testing.T, cases []answerChainCase) {
	t.Helper()
	const answered = " answered the stopped tester."
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newChainWiring(t)
			var firstCalls, secondCalls, secondRequests, defaultCalls atomic.Int32
			first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method == http.MethodGet && req.URL.Path == "/v1/models" {
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, `{"data":[]}`)
					return
				}
				if req.Method != http.MethodPost || req.URL.Path != "/v1/responses" {
					t.Errorf("unexpected first endpoint request %s %s", req.Method, req.URL.Path)
					http.Error(w, "unexpected request", http.StatusBadRequest)
					return
				}
				firstCalls.Add(1)
				var body struct {
					Model string `json:"model"`
				}
				if err := json.NewDecoder(req.Body).Decode(&body); err != nil || body.Model != "gpt-5.2" {
					t.Errorf("restored session model request = %+v, %v, want model B gpt-5.2", body, err)
				}
				if tc.firstFailure != nil {
					tc.firstFailure(t, w)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, chainResponseCreated+
					"event: response.failed\ndata: {\"type\":\"response.failed\",\"sequence_number\":1,\"response\":{\"id\":\"resp_1\",\"object\":\"response\",\"created_at\":1,\"status\":\"failed\",\"model\":\"gpt-5.2\",\"output\":[],\"error\":{\"code\":\"invalid_request_error\",\"message\":\"The first model refuses this request.\"},\"usage\":{\"input_tokens\":1,\"output_tokens\":0,\"total_tokens\":1,\"input_tokens_details\":{\"cached_tokens\":0},\"output_tokens_details\":{\"reasoning_tokens\":0}}}}\n\n")
			}))
			t.Cleanup(first.Close)
			second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				secondRequests.Add(1)
				if req.Method == http.MethodGet && req.URL.Path == "/v1/models" {
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, `{"data":[]}`)
					return
				}
				if strings.HasSuffix(req.URL.Path, "/count_tokens") {
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, `{"input_tokens":1}`)
					return
				}
				if req.Method != http.MethodPost || req.URL.Path != "/v1/messages" {
					t.Errorf("unexpected second endpoint request %s %s", req.Method, req.URL.Path)
					http.Error(w, "unexpected request", http.StatusBadRequest)
					return
				}
				secondCalls.Add(1)
				var body struct {
					Model string `json:"model"`
				}
				if err := json.NewDecoder(req.Body).Decode(&body); err != nil || body.Model != tc.model {
					t.Errorf("fallback model request = %+v, %v, want %s for the chains %s", body, err, tc.model, tc.chains)
				}
				w.Header().Set("Content-Type", "text/event-stream")
				event := func(name, data string) { _, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, data) }
				event("message_start", fmt.Sprintf(`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":%q,"content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":1,"output_tokens":1}}}`, body.Model))
				event("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"reply_1","name":"reply","input":{}}}`)
				input, _ := json.Marshal(map[string]string{"kind": "answered", "text": body.Model + answered})
				event("content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":%q}}`, input))
				event("content_block_stop", `{"type":"content_block_stop","index":0}`)
				event("message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":1}}`)
				event("message_stop", `{"type":"message_stop"}`)
			}))
			t.Cleanup(second.Close)
			key := writeChainWiringFile(t, r.dir, "model.key", "stand-in-key\n")
			var unusedRoutes string
			var unusedEndpoint config.AnswerEndpoint
			if tc.inherited {
				// A has its own endpoint, so a request for the configured default model cannot hide
				// among B's refused request or C's reply. Every request counts, a catalog read too.
				unused := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					defaultCalls.Add(1)
					http.Error(w, "model A refuses the request", http.StatusBadRequest)
				}))
				t.Cleanup(unused.Close)
				unusedRoutes = "  unused-default:\n    api: anthropic-messages\n    apiKey: stand-in-key\n    baseUrl: " + unused.URL + "\n    models:\n      - {id: model-a, name: Unused default A, reasoning: false, maxTokens: 4000}\n"
				unusedEndpoint = config.AnswerEndpoint{BaseURL: unused.URL, Credential: config.AnswerCredential{File: key}}
			}
			fallbackProvider, modelCalls := config.AnswerProvider("anthropic"), 2
			if tc.firstFailure != nil {
				fallbackProvider, modelCalls = "transport-fallback", 8
			}
			fallbackPrefix := string(fallbackProvider) + "/"
			models := "providers:\n" +
				"  openai:\n    api: openai-responses\n    apiKey: stand-in-key\n    baseUrl: " + first.URL + "/v1\n    models:\n      - {id: gpt-5.2, name: First, reasoning: false, maxTokens: 4000}\n" +
				"  " + string(fallbackProvider) + ":\n    api: anthropic-messages\n    apiKey: stand-in-key\n    baseUrl: " + second.URL + "\n    models:\n" +
				"      - {id: claude-sonnet-5-5, name: Second, reasoning: false, maxTokens: 4000}\n" +
				"      - {id: claude-haiku-5-5, name: Other second, reasoning: false, maxTokens: 4000}\n" + unusedRoutes
			routes := writeChainWiringFile(t, r.dir, "models.yml", models)
			r.cfg.Answers = &config.Answers{
				RoutesFile: routes,
				Providers: map[config.AnswerProvider]config.AnswerEndpoint{
					"openai":         {BaseURL: first.URL + "/v1", Credential: config.AnswerCredential{File: key}},
					fallbackProvider: {BaseURL: second.URL, Credential: config.AnswerCredential{File: key}},
				},
				Prices: map[string]config.AnswerPrice{
					"openai/gpt-5.2":                     {Input: 3, Output: 15, CacheWrite: 3.75, CacheRead: 0.3},
					fallbackPrefix + "claude-sonnet-5-5": {Input: 1, Output: 5, CacheWrite: 1.25, CacheRead: 0.1},
					fallbackPrefix + "claude-haiku-5-5":  {Input: 1, Output: 5, CacheWrite: 1.25, CacheRead: 0.1},
				},
				Bounds: config.AnswerBounds{Answer: 2 * time.Minute, ModelCalls: modelCalls, OutputTokens: 4000, GHCall: time.Second, GHCalls: 1, GHOutputChars: 1000},
			}
			if tc.inherited {
				r.cfg.Answers.Providers["unused-default"] = unusedEndpoint
				r.cfg.Answers.Prices["unused-default/model-a"] = config.AnswerPrice{Input: 1, Output: 5, CacheWrite: 1.25, CacheRead: 0.1}
			}
			// The chains and the roles are JSON, which YAML reads as flow mappings in the same key
			// order.
			overlay := "retry:\n  fallbackChains: " + tc.chains + "\nmodelRoles: " + tc.roles + "\n"
			own := writeChainWiringFile(t, r.dir, "tester.yml", overlay)
			r.cfg.RoleConfigFiles[r.c.Role] = []string{own}
			want, printed := r.printedChains(t, []string{own})
			requireChainJSON(t, "the configured chains", printed.FallbackChains, json.RawMessage(tc.chains))
			requireChainJSON(t, "the complete raw roles", printed.ModelRoles, json.RawMessage(tc.roles))
			// A files-store conversation of the stopped agent, in this test's own directory, on the
			// first model with a concrete thinking level so no classifier makes another model call.
			session := fmt.Sprintf(`{"type":"session","version":3,"id":%q,"timestamp":"2026-12-06T00:00:00.000Z","cwd":%q}`+"\n", r.c.Session, r.dir) +
				`{"id":"e0000001","parentId":null,"timestamp":"2026-12-06T00:00:00.000Z","type":"model_change","model":"openai/gpt-5.2"}` + "\n" +
				`{"id":"e0000002","parentId":"e0000001","timestamp":"2026-12-06T00:00:00.000Z","type":"thinking_level_change","thinkingLevel":"off"}` + "\n" +
				`{"id":"e0000003","parentId":"e0000002","timestamp":"2026-12-06T00:00:00.000Z","type":"message","message":{"role":"user","content":[{"type":"text","text":"Remember the test."}],"timestamp":1}}` + "\n" +
				`{"id":"e0000004","parentId":"e0000003","timestamp":"2026-12-06T00:00:00.000Z","type":"message","message":{"role":"assistant","content":[{"type":"text","text":"Remembered."}],"api":"openai-responses","provider":"openai","model":"gpt-5.2","usage":{"input":1,"output":1,"cacheRead":0,"cacheWrite":0,"totalTokens":2,"cost":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0,"total":0}},"stopReason":"stop","timestamp":2}}` + "\n"
			if tc.postgres {
				dsn, dsnFile := testdb.DSNFile(t, "legion_answer_model_audit")
				r.prepareAuditSessionStore(t, dsnFile, models)
				conn, err := ompsessions.ConnectURL(t.Context(), dsn)
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close(context.Background())
				if _, err := ompsessions.Import(t.Context(), conn, r.file, []byte(session), time.Now()); err != nil {
					t.Fatal(err)
				}
				r.cfg.Answers.ConversationStore.DSNFile = dsnFile
			} else {
				writeChainWiringFile(t, r.dir, filepath.Base(r.file), session)
			}
			testbin.OMPHome(t, r.omp, filepath.Join(r.dir, "home"))
			host, err := answer.ReadHostOMP(t.Context(), r.cfg.OmpInvocation, func(name string) string { value, _ := envValue(r.environ, name); return value }, procgroup.NoReaper)
			if err != nil {
				t.Fatal(err)
			}
			var agentNativeRoles json.RawMessage
			var answerStderr testlog.Buffer
			startAnswer := r.w.answers.start
			if tc.nativeRoles {
				probe := writeChainWiringFile(t, r.dir, "observe-model-roles.ts", chainModelRolesProbe)
				agentNativeRoles = r.nativeModelRoles(t, []string{own}, models, probe, startAnswer)
				requireChainJSON(t, "agent native model roles", agentNativeRoles, json.RawMessage(chainVisionNativeRoles))
				if firstCalls.Load() != 0 || secondCalls.Load() != 0 {
					t.Fatalf("the no-session observer made model calls: first %d, second %d; want none", firstCalls.Load(), secondCalls.Load())
				}
				baseStart := startAnswer
				startAnswer = func(cmd *exec.Cmd) (func(), error) {
					mode := slices.Index(cmd.Args, "--mode")
					rpc := mode >= 0 && mode+1 < len(cmd.Args) && cmd.Args[mode+1] == "rpc"
					configured := slices.ContainsFunc(cmd.Args, func(arg string) bool {
						return strings.HasPrefix(arg, "--config=") && strings.HasSuffix(arg, ".yml")
					})
					if rpc && configured {
						// Engine.launch forwards these arguments through "$@" unchanged.
						cmd.Args = append(cmd.Args, "--extension", probe)
						cmd.Stderr = io.MultiWriter(cmd.Stderr, &answerStderr)
					}
					return baseStart(cmd)
				}
			}
			if tc.auditControl == "force_first_listed" {
				baseStart := startAnswer
				startAnswer = func(cmd *exec.Cmd) (func(), error) {
					if slices.ContainsFunc(cmd.Args, func(arg string) bool { return arg == "--resume" || strings.HasPrefix(arg, "--resume=") }) {
						cmd.Args = append(cmd.Args, "--model", "unused-default/model-a")
					}
					return baseStart(cmd)
				}
			}
			engine, err := answer.New(answer.Config{OMP: host, Dir: r.dir, Answers: *r.cfg.Answers, Environ: r.environ, Start: startAnswer, Log: r.w.log})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(engine.Close)
			posted := make(chan string, 1)
			client := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				body, err := io.ReadAll(req.Body)
				if err != nil {
					t.Errorf("read the posted answer: %v", err)
				}
				posted <- string(body)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusCreated)
				_, _ = io.WriteString(w, `{"id":"second-model-reply"}`)
			}))
			t.Cleanup(client.Close)
			requests := make(chan answer.Request, 1)
			extraChain, err := answer.ParseFallbackChains([]byte(`{"openai/gpt-5.2":["unused-default/model-a"]}`), []byte(tc.roles))
			if err != nil {
				t.Fatal(err)
			}
			loop := r.loop(t, func(ctx context.Context, req answer.Request) (answer.Reply, error) {
				requests <- req
				if tc.auditControl == "unconfigured_successor" {
					req.FallbackChains = extraChain
				}
				reply, err := engine.Answer(ctx, req)
				if tc.firstFailure != nil {
					t.Logf("engine outcome: kind=%s fault=%s detail=%q calls=%d err=%v", reply.Kind, reply.Fault, reply.Detail, reply.Calls, err)
				}
				return reply, err
			}, func(cfg *answerloop.Config) {
				cfg.Dispatch = dispatch.New(client.URL, dispatch.BearerTransport("test", nil))
			})
			const question = "try-the-first-model"
			receiveAnswerQuestion(t, loop, r.c, question)
			text := tc.model + answered
			testwait.Eventually(t, "the daemon settles the answer", func() bool {
				id := answerloop.QuestionID(r.c.Project, "dispatch:"+question, string(r.c.Token))
				q, found, err := r.st.Question(t.Context(), id)
				if err != nil {
					t.Fatal(err)
				}
				if !found {
					return false
				}
				switch q.State {
				case store.QuestionPassedOn:
					if tc.withoutFallback {
						return true
					}
					t.Fatalf("the answer was passed on instead of answered (primary calls %d, fallback model calls %d): %+v\n%s", firstCalls.Load(), secondCalls.Load(), q, r.log.String())
				case store.QuestionPosted:
					if tc.withoutFallback || q.ReplyText != text {
						t.Fatalf("unexpected posted answer %q with chains %s", q.ReplyText, tc.chains)
					}
					return true
				}
				return false
			})
			if err := a10PrimaryModelRequests(firstCalls.Load(), defaultCalls.Load()); tc.auditControl == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || defaultCalls.Load() == 0 || (firstCalls.Load() == 0) != (tc.auditControl == "force_first_listed") {
				t.Fatalf("the control must fail on a real request to the wrong model: %v", err)
			}
			if tc.withoutFallback {
				if got := secondRequests.Load(); got != 0 {
					t.Errorf("fallback endpoint received %d HTTP requests without a chain; want none", got)
				}
				// The loop can post its own failure notice before it passes the question on.
				select {
				case body := <-posted:
					if strings.Contains(body, text) {
						t.Errorf("Dispatch post contains the fallback model's reply without a chain: %s", body)
					}
				default:
				}
			} else {
				if body := testwait.Receive(t, "the fallback model's reply posted to Dispatch", posted); !strings.Contains(body, text) {
					t.Fatalf("Dispatch post = %s, want %s's %q", body, tc.model, text)
				}
				if secondCalls.Load() != 1 {
					t.Fatalf("fallback model calls = %d; want one reply from %s", secondCalls.Load(), tc.model)
				}
			}
			if tc.firstFailure == nil && tc.auditControl != "force_first_listed" && firstCalls.Load() != 1 {
				t.Fatalf("primary model calls = %d; want one refusal", firstCalls.Load())
			}
			// Read after the answer's outcome, so a request without an assignment fails on that
			// outcome first.
			if got := testwait.Receive(t, "the request the engine took", requests); !reflect.DeepEqual(got.FallbackChains, want) {
				t.Fatalf("engine request carries fallback chains and model roles %#v, want Oh My Pi's configured chains %s and complete raw roles %s in their order: %#v", got.FallbackChains, printed.FallbackChains, printed.ModelRoles, want)
			}
			if tc.nativeRoles {
				// RPC readiness precedes extension initialization, so observe the complete marker
				// rather than treating Ready as proof that session_start has run.
				testwait.Eventually(t, "the answering host's native model-role observation", func() bool {
					_, value, found := strings.Cut(answerStderr.String(), chainModelRolesMarker)
					return found && strings.Contains(value, "\n")
				})
				answerNativeRoles := observedChainModelRoles(t, answerStderr.String())
				requireChainJSON(t, "answer and agent native model roles", answerNativeRoles, agentNativeRoles)
			}
		})
	}
}
