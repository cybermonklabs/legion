//go:build codex_child_sandbox

package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testcheckout"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const codexFixtureTagsCommand = `printf 'legion-issue:%s,%s' "$LEGION_ISSUE" "$(printf %s "$OTEL_RESOURCE_ATTRIBUTES" | tr , '\n' | sed -n 's|^legion\.repository=\(.*\)%2F\(.*\)$|legion-repository:\1/\2|p')"`

// TestNativeCodexSendsTheLaunchsGatewayTags runs the native Codex worker against a stand-in gateway
// and reads the x-litellm-tags header of each Responses request. With the operator's
// LEGION_CODEX_TAGS_COMMAND, a fresh launch and its resume send what the command prints. With none, a
// launch of issue A and a launch of issue B, fresh and resumed, each send legion-project and
// legion-issue of their own LEGION_ISSUE, not a LEGION_CODEX_TAGS that the launch's environment
// brings, and a launch whose LEGION_ISSUE is not one issue key sends none. A command that fails or
// prints a control character stops the launch before it reaches the gateway.
func TestNativeCodexSendsTheLaunchsGatewayTags(t *testing.T) {
	t.Parallel()
	binary, bun := codexFixturePrograms(t)
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	t.Cleanup(cancel)
	root, write := codexFixtureRoot(t)
	requireCodexSandbox(t, ctx, binary, []string{"HOME=" + root, "PATH=/usr/bin:/bin", "TMPDIR=/tmp"})
	manifest, err := os.ReadFile(filepath.Join(testcheckout.RepositoryRoot(t), "packages/claude-envoy/codex/.codex-plugin/plugin.json"))
	if err != nil {
		t.Fatal(err)
	}
	write("plugin/.codex-plugin/plugin.json", string(manifest), 0o600)
	write("plugin/hooks/hooks.json", codexFixtureHooks, 0o600)
	write("plugin/dist/envoy-channel.js", codexFixtureEnvoyServer, 0o600)
	role := write("role.js", "", 0o600)
	boot := write("private/boot", "fixture-boot\n", 0o600)
	gateway := write("gateway/token", "fixture-gateway\n", 0o600)
	prompt := write("instructions.md", "Answer once.\n", 0o600)
	launch := write("launch-bridge", "#!/bin/sh\nunset "+runtime.CodexRoleEntryVariable+"\nexec "+codexFixtureQuote(legionCopy(t))+" \"$@\"\n", 0o700)

	install := runtime.CodexInstall{Binary: codexWithoutProjectDocs(write, binary), Bun: bun, RoleEntry: role, Plugin: filepath.Join(root, "plugin")}
	type launchFixture struct {
		argv   []string
		claims string
		taken  func() [][]string
	}
	fixtureFor := func(t *testing.T, claim string) launchFixture {
		t.Helper()
		var mu sync.Mutex
		var seen [][]string
		model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.Method != http.MethodPost || req.URL.Path != "/v1/responses" {
				http.NotFound(w, req)
				return
			}
			mu.Lock()
			seen = append(seen, req.Header.Values("x-litellm-tags"))
			mu.Unlock()
			fixtureSSE(w, fixtureAssistant("answered"))
		}))
		t.Cleanup(model.Close)
		selection, err := runtime.ResolveCodexModel(model.URL+"/v1", "gpt-5.5")
		if err != nil {
			t.Fatal(err)
		}
		return launchFixture{
			argv:   install.Argv(launch, model.URL+"/v1", selection, prompt, gateway),
			claims: filepath.Join(root, claim),
			taken: func() [][]string {
				mu.Lock()
				defer mu.Unlock()
				got := seen
				seen = nil
				return got
			},
		}
	}
	worker := func(t *testing.T, ctx context.Context, f launchFixture, spec runtime.SpawnSpec, extra ...string) *exec.Cmd {
		t.Helper()
		home, err := runtime.CodexHome(f.claims, spec)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(ctx, f.argv[0], f.argv[1:]...)
		cmd.Dir = root
		cmd.Env = slices.Concat([]string{"HOME=" + root, "PATH=/usr/bin:/bin", "TMPDIR=/tmp", testMainEnv + "=1", "LEGION_BOOT_TOKEN_FILE=" + boot,
			"LEGION_ISSUE=" + spec.Issue, runtime.SpendAttributesVariable + "=" + runtime.SpendResourceAttributes("service.name=legion-worker", spec)},
			install.Environment(home, prompt, spec), extra)
		return cmd
	}
	turn := func(t *testing.T, name string, f launchFixture, cmd *exec.Cmd) [][]string {
		t.Helper()
		rig := startCodexFixtureWorker(t, ctx, cmd)
		rig.start(name, "Answer once.")
		rig.end(name, "completed")
		stopCodexFixtureWorker(t, rig)
		got := f.taken()
		if len(got) == 0 {
			t.Fatalf("the %s launch made no Responses request to the fixture gateway", name)
		}
		return got
	}
	resumeOf := func(t *testing.T, f launchFixture, fresh runtime.SpawnSpec) runtime.SpawnSpec {
		t.Helper()
		claim, err := os.OpenFile(filepath.Join(f.claims, ".native-launch.lock"), os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer claim.Close()
		t.Logf("ended after the stop, as the worker shim does, with the launch lock open: %s", signalProcessesWithFileOpen(t, claim, syscall.SIGKILL))
		awaitNativeClaimUnlock(t, ctx, claim)
		home, err := runtime.CodexHome(f.claims, fresh)
		if err != nil {
			t.Fatal(err)
		}
		thread := readNativeBridgeMarker(t, filepath.Join(home, fmt.Sprintf("thread-%d.json", fresh.Generation)))
		resumed := fresh
		resumed.Generation++
		resumed.ResumeSessionID, resumed.ResumeSessionFile = thread["threadId"], thread["transcriptPath"]
		return resumed
	}
	repository := ghrepo.MustParse("acme/widgets")
	tagged := runtime.CodexTagsCommandVariable + "=" + codexFixtureTagsCommand
	want := []string{"legion-issue:INFRA-4045,legion-repository:acme/widgets"}

	t.Run("fresh-then-resumed", func(t *testing.T) {
		t.Parallel()
		f := fixtureFor(t, "codex")
		fresh := runtime.SpawnSpec{Generation: 1, Issue: "INFRA-4045", Repository: repository}
		for _, got := range turn(t, "fresh", f, worker(t, ctx, f, fresh, tagged)) {
			if !slices.Equal(got, want) {
				t.Errorf("a fresh launch sent x-litellm-tags %q, want %q", got, want)
			}
		}
		for _, got := range turn(t, "resume", f, worker(t, ctx, f, resumeOf(t, f, fresh), tagged)) {
			if !slices.Equal(got, want) {
				t.Errorf("a resumed launch sent x-litellm-tags %q, want %q", got, want)
			}
		}
	})
	for _, tc := range []struct {
		name, issue string
		want        []string
	}{
		{"untagged-issue-a", "ABC-12", []string{"legion-project:ABC,legion-issue:ABC-12"}},
		{"untagged-issue-b", "INFRA-4045", []string{"legion-project:INFRA,legion-issue:INFRA-4045"}},
		{"untagged-project-key", "INFRA", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := fixtureFor(t, "codex-"+tc.name)
			fresh := runtime.SpawnSpec{Generation: 3, CodexFreshGeneration: 3, Issue: tc.issue, Repository: repository}
			forged := runtime.CodexTagsVariable + "=legion-project:FORGED"
			for _, got := range turn(t, tc.name, f, worker(t, ctx, f, fresh, forged)) {
				if !slices.Equal(got, tc.want) {
					t.Errorf("a fresh launch of %q with no tag command sent x-litellm-tags %q, want %q", tc.issue, got, tc.want)
				}
			}
			for _, got := range turn(t, tc.name+"-resumed", f, worker(t, ctx, f, resumeOf(t, f, fresh), forged)) {
				if !slices.Equal(got, tc.want) {
					t.Errorf("a resumed launch of %q with no tag command sent x-litellm-tags %q, want %q", tc.issue, got, tc.want)
				}
			}
		})
	}
	for index, tc := range []struct{ name, command, want string }{
		{"failing-command", "exit 3", "The gateway tag command " + runtime.CodexTagsCommandVariable + " failed"},
		{"control-character", `printf 'legion-issue:A-1\nlegion-project:FORGED'`, "The gateway tag command " + runtime.CodexTagsCommandVariable + " printed a control character"},
	} {
		t.Run("refused-"+tc.name, func(t *testing.T) {
			t.Parallel()
			f := fixtureFor(t, "codex-refused-"+tc.name)
			refused, stop := context.WithTimeout(ctx, 10*time.Second)
			defer stop()
			generation := uint64(4 + index)
			spec := runtime.SpawnSpec{Generation: generation, CodexFreshGeneration: generation, Issue: "INFRA-4045", Repository: repository}
			output, err := worker(t, refused, f, spec, runtime.CodexTagsCommandVariable+"="+tc.command).CombinedOutput()
			if err == nil || !strings.Contains(string(output), tc.want) {
				t.Errorf("a launch whose tag command is %q ended with %v, %q; want a refusal that says %q", tc.command, err, output, tc.want)
			}
			if got := f.taken(); len(got) != 0 {
				t.Errorf("a launch whose tag command is %q reached the gateway %d times, want none", tc.command, len(got))
			}
		})
	}
}
