package main

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
)

// This directory deliberately has no listening socket. A nested legion command must recover
// the routed directory before validating it; gh itself gets a new live relay directory instead.
// Accidentally using this socket fails immediately and never falls back to a real host.
func ghRelayInheritedConfig(t *testing.T, routed string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.yml"), []byte("version: \"1\"\nhttp_unix_socket: /nonexistent/legion-gh-fixture.socket\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(routed, "hosts.yml"), filepath.Join(dir, "hosts.yml")); err != nil {
		t.Fatal(err)
	}
	return dir
}

// If this test fails because it is brittle, delete it.
func TestEveryReaderOfGHConfigDirInGhsTreeFindsTheRoutedDirectory(t *testing.T) {
	t.Parallel()
	for _, reader := range []string{
		"gh and go-gh read the linked routed token",
		"credential forkReadToken reads the bundle token",
		"credential forkReads line names the bundle owner",
		"ghUnsetRefusal accepts the inherited directory",
		"pre-push ghRunnable validates the routed directory",
		"shared check ghRunnable validates the routed directory",
		"caller GH_TOKEN visibility child keeps the routed directory",
		"guardReads line names the routed owner",
		"ghChildKeeps sees the routed placeholder and keeps the airlock",
	} {
		t.Run(reader, func(t *testing.T) {
			t.Parallel()
			env, proxy := ghRelayRig(t)
			routed := env["GH_CONFIG_DIR"]
			env["LEGION_GH_ROUTED_DIR"] = routed
			env["GH_CONFIG_DIR"] = ghRelayInheritedConfig(t, routed)
			proxy.relayReplies("api.github.com", "GET", "/repos/acme/widgets/commits/main", ghRelayOK())
			args := []string{"api", "repos/acme/widgets/commits/main"}
			wantAuth := "token ghs_acme_write"
			if strings.HasPrefix(reader, "ghUnsetRefusal") {
				args = []string{"api", "rate_limit"}
				proxy.relayReplies("api.github.com", "GET", "/rate_limit", ghRelayReply{Body: `{}`})
			}
			if strings.HasPrefix(reader, "caller GH_TOKEN") {
				env["GH_TOKEN"] = "fixture-callers-token"
				wantAuth = "token fixture-callers-token"
			}
			if strings.HasPrefix(reader, "shared check") || strings.HasPrefix(reader, "caller GH_TOKEN") || strings.HasPrefix(reader, "guardReads") {
				env[leakguard.VisibilityReadVar] = "acme/widgets"
				args = leakguard.VisibilityReadArgs("acme/widgets")
			}
			if strings.HasPrefix(reader, "ghChildKeeps") {
				ghRelayRewriteToken(t, routed, airlockPlaceholder)
				airlock, err := url.Parse(proxy.url)
				if err != nil {
					t.Fatal(err)
				}
				airlock.User = url.UserPassword(cipheraddr.AirlockProxyUser, "fixture-proxy-password")
				env["HTTPS_PROXY"], env["https_proxy"] = airlock.String(), airlock.String()
				env["SSL_CERT_FILE"] = proxy.caFile
				delete(env, testGhChildEnv)
				wantAuth = "token " + airlockPlaceholder
			}
			var run ghShimRun
			switch {
			case strings.HasPrefix(reader, "credential"):
				env[testCurlEnv] = ghRelayCurlProgram(t, proxy)
				proxy.relayReplies("api.github.com", "GET", "/repos/outside-author/sample-project", ghRelayReply{Body: ghRelayForkBody})
				_, wait := ghShim(t, t.TempDir(), "", env, forkRequest("outside-author/sample-project.git"), "auth", "git-credential", "get")
				run = wait()
				wantAuth = "Bearer ghs_acme_write"
			case strings.HasPrefix(reader, "pre-push"):
				dir, _, line := aPushFixture(t, "a fixture commit")
				env[leakguard.RulesFileVar] = leakguardtest.WriteRules(t, t.TempDir())
				env[testCurlEnv] = ghRelayCurlProgram(t, proxy)
				env["PATH"] = gitWithNoAdvertisedTips(t) + ":" + ghWrapperDir(t) + ":" + os.Getenv("PATH")
				run = ghRelayPrePushRun(t, dir, env, line)
			default:
				run = ghRelayRun(t, env, args...)
			}
			if run.code != 0 {
				t.Fatalf("missing intended routed-directory behavior: exit %d, stderr %q", run.code, run.stderr)
			}
			requests := proxy.relayTake()
			if len(requests) != 1 {
				t.Fatalf("reader sent %d requests, want one: %+v", len(requests), requests)
			}
			if requests[0].auth != wantAuth {
				t.Error("reader did not send the routed fixture token")
			}
			if strings.HasPrefix(reader, "credential") || strings.HasPrefix(reader, "guardReads") {
				lines := run.lines(t)
				if len(lines) != 1 || lines[0]["owner"] != "acme" {
					t.Errorf("owner is not the routed owner: %v", lines)
				}
			}
			if !strings.HasPrefix(reader, "credential") {
				ghRelayRequireSocket(t, env)
			}
			for _, observation := range ghRelaySeen(t, env) {
				if observation.RoutedDir != routed {
					t.Errorf("gh inherited routed dir %q, want %q", observation.RoutedDir, routed)
				}
				if observation.Session != env["DISPATCH_SESSION_ID"] {
					t.Errorf("gh's tree lost its session: %q", observation.Session)
				}
				if strings.HasPrefix(reader, "ghChildKeeps") && (observation.Proxy != env["HTTPS_PROXY"] || observation.Roots != proxy.caFile) {
					t.Errorf("placeholder lost its airlock: %+v", observation)
				}
			}
		})
	}
	t.Run("real gh reads the linked routed token", func(t *testing.T) {
		t.Parallel()
		candidates, _ := realGHCandidates()
		if len(candidates) == 0 {
			t.Skip("no real gh installed; stand-in go-gh row still runs")
		}
		env, proxy := ghRelayRig(t)
		routed := env["GH_CONFIG_DIR"]
		env["GH_CONFIG_DIR"], env["LEGION_GH_ROUTED_DIR"] = ghRelayInheritedConfig(t, routed), routed
		env["LEGION_GH_PATH"] = candidates[0]
		proxy.relayReplies("api.github.com", "GET", "/repos/acme/widgets/commits/main", ghRelayOK())
		run := ghRelayRun(t, env, "api", "repos/acme/widgets/commits/main")
		if run.code != 0 || run.stdout != ghRelayBody {
			t.Fatalf("missing intended real-gh directory behavior: exit %d, stdout %q, stderr %q", run.code, run.stdout, run.stderr)
		}
		requests := proxy.relayTake()
		if len(requests) != 1 || requests[0].auth != "token ghs_acme_write" {
			t.Errorf("real gh did not send the routed fixture token")
		}
	})
}

func TestTheRelaysConfigDirectoryHoldsNoTokenWhileGhRuns(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	routed := env["GH_CONFIG_DIR"]
	// The relay must preserve the routed version and aliases, not synthesize new defaults.
	config := "version: \"1\"\naliases:\n  fixture: api repos/acme/widgets\n"
	if err := os.WriteFile(filepath.Join(routed, "config.yml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	proxy.relayReplies("api.github.com", "GET", "/repos/acme/widgets/commits/main", ghRelayOK())
	run := ghRelayRun(t, env, "api", "repos/acme/widgets/commits/main")
	if run.code != 0 {
		t.Fatalf("legion gh exited %d: %s", run.code, run.stderr)
	}
	ghRelayRequireSocket(t, env)
	for _, observation := range ghRelaySeen(t, env) {
		if observation.TokenInRegular {
			t.Error("a regular file of gh's relay config directory held the token while gh ran")
		}
		if observation.HostsLink != filepath.Join(routed, "hosts.yml") {
			t.Errorf("hosts.yml link=%q, want routed hosts.yml", observation.HostsLink)
		}
		if !strings.Contains(observation.Config, "fixture:") || !strings.Contains(observation.Config, "version:") {
			t.Error("relay discarded the routed config's alias or version")
		}
	}
}
