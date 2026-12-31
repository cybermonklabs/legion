package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/execfile"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghconfig"
	"github.com/cybermonklabs/legion/packages/daemon/internal/paneuser"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/shellprefix"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/tmux"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func launchFiles(t *testing.T, stateDir string, token claim.Token) {
	t.Helper()
	for _, name := range []string{string(token), string(token) + "-envoy_token"} {
		writeFile(t, runtime.SecretFilePath(stateDir, name))
	}
	for _, name := range []string{ghconfig.HostsFile, ghconfig.ConfigFile} {
		writeFile(t, filepath.Join(runtime.GHConfigDir(stateDir, token), name))
	}
}

func secretEntries(t *testing.T, stateDir string) []string {
	t.Helper()
	entries, err := os.ReadDir(runtime.SecretsDir(stateDir))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	slices.Sort(names)
	return names
}

func TestTheClaimPruneTakesTheGhDirectoryOfAClaimWrittenWithNoProcess(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	project, _ := claim.ProjectToken("omp")
	ended, _ := claim.NewToken(project, "LEGION-1", claim.RoleTester)
	live, _ := claim.NewToken(project, "LEGION-2", claim.RoleImplementer)
	launchFiles(t, stateDir, ended)
	launchFiles(t, stateDir, live)
	writeFile(t, filepath.Join(config.ProviderEnvDir(stateDir), "ANTHROPIC_API_KEY"))
	writeFile(t, runtime.SecretFilePath(stateDir, runtime.DispatchTokenFileName))

	store := pruningStore{dir: runtime.SecretsDir(stateDir), log: quietLogger()}
	store.written(supervise.Claim{Token: ended})

	want := []string{runtime.DispatchTokenFileName, string(live), string(live) + "-envoy_token", string(live) + "-gh", "provider-env"}
	if got := secretEntries(t, stateDir); !slices.Equal(got, want) {
		t.Fatalf("after the claim's write the secrets directory holds %v, want %v", got, want)
	}
	if _, err := os.Stat(runtime.GHConfigDir(stateDir, ended)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the ended claim's gh directory is still there (%v)", err)
	}
	for _, name := range []string{ghconfig.HostsFile, ghconfig.ConfigFile} {
		if _, err := os.Stat(filepath.Join(runtime.GHConfigDir(stateDir, live), name)); err != nil {
			t.Errorf("the live claim's %s: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(config.ProviderEnvDir(stateDir), "ANTHROPIC_API_KEY")); err != nil {
		t.Errorf("the provider key: %v", err)
	}

	store.written(supervise.Claim{Token: live, Locator: &runtime.Locator{
		Runtime: runtime.RuntimeTmux, Claim: live, Incarnation: "4242:1", Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"},
	}})
	if got := secretEntries(t, stateDir); !slices.Equal(got, want) {
		t.Fatalf("after the live claim's write the secrets directory holds %v, want %v", got, want)
	}
}

type releaseStore struct {
	supervise.Store
	err error
}

func (s releaseStore) ReleaseHolds(context.Context, supervise.Claim, []supervise.Hold) ([]supervise.Hold, bool, error) {
	return nil, false, s.err
}

func TestAReleaseOfAClaimWithNoProcessPrunesItsSecretFiles(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	project, _ := claim.ProjectToken("omp")
	ended, _ := claim.NewToken(project, "LEGION-1", claim.RoleTester)
	launchFiles(t, stateDir, ended)
	held := secretEntries(t, stateDir)
	ctx := context.Background()

	refused := pruningStore{Store: releaseStore{err: errors.New("the database refused the claim write")}, dir: runtime.SecretsDir(stateDir), log: quietLogger()}
	if _, _, err := refused.ReleaseHolds(ctx, supervise.Claim{Token: ended}, nil); err == nil {
		t.Fatal("the refused release answered no error")
	}
	if got := secretEntries(t, stateDir); !slices.Equal(got, held) {
		t.Fatalf("a release the store refused left the secrets directory holding %v, want %v: the claim was not written", got, held)
	}

	taken := pruningStore{Store: releaseStore{}, dir: runtime.SecretsDir(stateDir), log: quietLogger()}
	if _, _, err := taken.ReleaseHolds(ctx, supervise.Claim{Token: ended}, nil); err != nil {
		t.Fatalf("the release = %v", err)
	}
	if got := secretEntries(t, stateDir); len(got) != 0 {
		t.Fatalf("after a release the store took, the secrets directory holds %v, want nothing of %s: the claim was written with no process", got, ended)
	}
}

func TestBootsPruneTakesTheGhDirectoriesOfClaimsWithNoProcess(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	project, _ := claim.ProjectToken("omp")
	crashed, _ := claim.NewToken(project, "LEGION-1", claim.RoleTester)
	suspended, _ := claim.NewToken(project, "LEGION-3", claim.RoleArchitect)
	live, _ := claim.NewToken(project, "LEGION-2", claim.RoleImplementer)
	for _, token := range []claim.Token{crashed, suspended, live} {
		launchFiles(t, stateDir, token)
	}
	writeFile(t, filepath.Join(config.ProviderEnvDir(stateDir), "ANTHROPIC_API_KEY"))
	writeFile(t, runtime.SecretFilePath(stateDir, runtime.DispatchTokenFileName))

	pruneAllBut(runtime.SecretsDir(stateDir), []supervise.Claim{
		{Token: suspended},
		{Token: live, Locator: &runtime.Locator{
			Runtime: runtime.RuntimeTmux, Claim: live, Incarnation: "4242:1", Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"},
		}},
	}, quietLogger())

	want := []string{runtime.DispatchTokenFileName, string(live), string(live) + "-envoy_token", string(live) + "-gh", "provider-env"}
	if got := secretEntries(t, stateDir); !slices.Equal(got, want) {
		t.Fatalf("after boot's prune the secrets directory holds %v, want %v", got, want)
	}
	for _, name := range []string{ghconfig.HostsFile, ghconfig.ConfigFile} {
		if _, err := os.Stat(filepath.Join(runtime.GHConfigDir(stateDir, live), name)); err != nil {
			t.Errorf("the live claim's %s: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(config.ProviderEnvDir(stateDir), "ANTHROPIC_API_KEY")); err != nil {
		t.Errorf("the provider key: %v", err)
	}
}

func TestAPanesWorkerSettingsSurviveBootAndLeaveOnRelease(t *testing.T) {
	t.Parallel()
	for _, boot := range []bool{true, false} {
		name := "release"
		if boot {
			name = "boot"
		}
		t.Run(name, func(t *testing.T) {
			stateDir := t.TempDir()
			capture := filepath.Join(stateDir, "overlay-path")
			bin := filepath.Join(stateDir, "tmux")
			paneProcess := exec.Command("sh", "-c", "while kill -0 "+strconv.Itoa(os.Getpid())+" 2>/dev/null; do sleep 0.05; done")
			if err := paneProcess.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_ = paneProcess.Process.Kill()
				_ = paneProcess.Wait()
			})
			script := fmt.Sprintf(`#!/bin/sh
shift 2
case "$1" in
  has-session|set-option) exit 0 ;;
  new-window)
    for entry do
      case "$entry" in PI_CONFIG_FILES=*) printf '%%s' "${entry#PI_CONFIG_FILES=}" > %s ;; esac
    done
    printf '@1 %%s %%s\n' '%%1' %d
    ;;
  *) exit 2 ;;
esac
`, shellprefix.Word(capture), paneProcess.Process.Pid)
			if err := execfile.Write(bin, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			rt, err := tmux.New(tmux.Options{
				Project: "omp", StateDir: stateDir, TmuxPath: bin, StreamAddress: "unix:///fixture",
				DaemonURL: "http://127.0.0.1:1", EnvoyURL: "http://127.0.0.1:2", Conns: fake.NewConns(),
				Launchers: map[runtime.Backend]tmux.Launcher{runtime.BackendOmp: tmux.NewOmpLauncher(nil, "omp")},
				StopGrace: time.Second, ProbeInterval: time.Second, Environ: []string{"PATH=" + stateDir},
			})
			if err != nil {
				t.Fatal(err)
			}
			const issue = "LEGION-1"
			token, err := claim.NewToken("omp", issue, claim.RoleTester)
			if err != nil {
				t.Fatal(err)
			}
			prompt := filepath.Join(stateDir, "prompt.md")
			if err := os.WriteFile(prompt, []byte("Run the fixture."), 0o600); err != nil {
				t.Fatal(err)
			}
			loc, err := rt.Spawn(t.Context(), runtime.SpawnSpec{
				Claim: token, Project: "omp", Issue: issue, Tree: issue, Role: claim.RoleTester, Generation: 1,
				BootToken: "fixture", Prompt: runtime.PromptParts{RolePromptPaths: []string{prompt}},
			})
			if err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(capture)
			if err != nil {
				t.Fatal(err)
			}
			dir := runtime.SecretsDir(stateDir)
			paths := filepath.SplitList(string(raw))
			if len(paths) != 1 || filepath.Dir(paths[0]) != dir {
				t.Fatalf("the pane's PI_CONFIG_FILES = %q, want one file staged under %q", raw, dir)
			}
			overlay := paths[0]
			before, err := os.ReadFile(overlay)
			if err != nil || len(before) == 0 {
				t.Fatalf("read the staged settings %q: %d bytes, %v", overlay, len(before), err)
			}
			if boot {
				orphan := filepath.Join(dir, "unowned-fixture")
				if err := os.WriteFile(orphan, []byte("orphan"), 0o600); err != nil {
					t.Fatal(err)
				}
				pruneAllBut(dir, []supervise.Claim{{Token: token, Locator: &loc}}, quietLogger())
				if _, err := os.Stat(orphan); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("boot left the unowned control file: %v", err)
				}
				if after, err := os.ReadFile(overlay); err != nil || !bytes.Equal(after, before) {
					t.Errorf("boot lost the running pane's settings %q: %v", overlay, err)
				}
				return
			}
			store := pruningStore{Store: releaseStore{}, dir: dir, log: quietLogger()}
			if _, _, err := store.ReleaseHolds(t.Context(), supervise.Claim{Token: token}, nil); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(overlay); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("release left the pane's settings %q: stat returned %v", overlay, err)
			}
		})
	}
}

func TestTheClaimPrunesTakeAPanesAgentSecretsDirectoryWithItsClaim(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	project, _ := claim.ProjectToken("omp")
	ended, _ := claim.NewToken(project, "LEGION-1", claim.RoleTester)
	crashed, _ := claim.NewToken(project, "LEGION-3", claim.RoleArchitect)
	live, _ := claim.NewToken(project, "LEGION-2", claim.RoleImplementer)
	keyDir := func(token claim.Token) string {
		return runtime.SecretFilePath(stateDir, string(token)+"-agent_secrets")
	}
	for _, token := range []claim.Token{ended, crashed, live} {
		writeFile(t, runtime.SecretFilePath(stateDir, string(token)))
		for _, name := range []string{"key.pem", "registration.json"} {
			writeFile(t, filepath.Join(keyDir(token), name))
		}
	}
	liveLocator := &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: live, Incarnation: "4242:1", Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"}}

	store := pruningStore{dir: runtime.SecretsDir(stateDir), log: quietLogger()}
	store.written(supervise.Claim{Token: ended})
	store.written(supervise.Claim{Token: live, Locator: liveLocator})

	want := []string{string(live), string(live) + "-agent_secrets", string(crashed), string(crashed) + "-agent_secrets"}
	if got := secretEntries(t, stateDir); !slices.Equal(got, want) {
		t.Fatalf("after the claims' writes the secrets directory holds %v, want %v", got, want)
	}

	pruneAllBut(runtime.SecretsDir(stateDir), []supervise.Claim{{Token: crashed}, {Token: live, Locator: liveLocator}}, quietLogger())

	want = []string{string(live), string(live) + "-agent_secrets"}
	if got := secretEntries(t, stateDir); !slices.Equal(got, want) {
		t.Fatalf("after boot's prune the secrets directory holds %v, want %v", got, want)
	}
	for _, name := range []string{"key.pem", "registration.json"} {
		if _, err := os.Stat(filepath.Join(keyDir(live), name)); err != nil {
			t.Errorf("the live claim's %s: %v", name, err)
		}
	}
}

func TestThePruneTakesAGhDirectoryWithoutFollowingALinkInIt(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("as root a 0555 directory does not stop the unlink, so the removal never opens the link")
	}
	for _, tc := range []struct {
		name     string
		stateDir func(t *testing.T) string
	}{
		{"under a state directory that is a link", func(t *testing.T) string {
			stateDir := filepath.Join(t.TempDir(), "state")
			if err := os.Symlink(t.TempDir(), stateDir); err != nil {
				t.Fatal(err)
			}
			return stateDir
		}},
		{"a secrets directory that is itself a link", func(t *testing.T) string {
			stateDir := t.TempDir()
			if err := os.Symlink(t.TempDir(), runtime.SecretsDir(stateDir)); err != nil {
				t.Fatal(err)
			}
			return stateDir
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			outside := t.TempDir()
			precious := filepath.Join(outside, "precious")
			if err := os.WriteFile(precious, []byte("kept\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			stateDir := tc.stateDir(t)
			project, _ := claim.ProjectToken("omp")
			ended, _ := claim.NewToken(project, "LEGION-1", claim.RoleTester)
			launchFiles(t, stateDir, ended)
			gh := runtime.GHConfigDir(stateDir, ended)
			if err := os.Symlink(outside, filepath.Join(gh, "outside")); err != nil {
				t.Fatal(err)
			}
			locked := filepath.Join(gh, "locked")
			if err := os.Mkdir(locked, 0o755); err != nil {
				t.Fatal(err)
			}
			link := filepath.Join(locked, "link")
			if err := os.Symlink(outside, link); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(locked, 0o555); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })

			var logged bytes.Buffer
			store := pruningStore{dir: runtime.SecretsDir(stateDir), log: bufferedLogger(&logged)}
			store.written(supervise.Claim{Token: ended})

			if body, err := os.ReadFile(precious); err != nil || string(body) != "kept\n" {
				t.Fatalf("%s, in the directory the planted links name, is %q (%v), want it kept", precious, body, err)
			}
			if got, want := secretEntries(t, stateDir), []string{string(ended) + "-gh"}; !slices.Equal(got, want) {
				t.Fatalf("after the claim's write the secrets directory holds %v, want %v: the claim's other files go", got, want)
			}
			if got, want := secretFiles(t, gh), []string{"locked"}; !slices.Equal(got, want) {
				t.Fatalf("after the claim's write its gh directory holds %v, want %v: all it can remove goes", got, want)
			}
			if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
				t.Fatalf("the planted link %s is %v (%v), want it left as it was", link, info, err)
			}
			if !strings.Contains(logged.String(), "secrets: remove a pane's gh directory") || !strings.Contains(logged.String(), "permission denied") {
				t.Errorf("the prune logged %q, want the gh directory's removal refused (permission denied)", logged.String())
			}
		})
	}
}

func launchWrites(t *testing.T, stateDir string, token claim.Token) map[string]string {
	t.Helper()
	text := "the work of " + string(token)
	writers := map[string]func() (string, error){
		runtime.ClaimFile(token, runtime.SystemPromptFile): func() (string, error) {
			return runtime.WriteSystemPrompt(stateDir, string(token), text, paneuser.Modes{})
		},
		planRolePromptName(token): func() (string, error) { return writePlanRolePrompt(stateDir, token, text, paneuser.Modes{}) },
	}
	deployment := config.Config{EnvoyTokenFile: "/run/legion/ENVOY_TOKEN", NatsNkeySeedFile: "/run/legion/NATS_NKEY_SEED",
		PrivateNameRulesFile: "/etc/legion/private-names.toml", PrivateNameRulesNamedBy: "private_name_rules_file"}
	files := []string{string(token), runtime.ClaimFile(token, runtime.SystemPromptFile+runtime.SystemPromptArmsSuffix)}
	for _, secret := range launchSecretNames(deployment, lookup(nil)) {
		files = append(files, runtime.ClaimFile(token, strings.ToLower(secret)))
	}
	for _, name := range files {
		writers[name] = func() (string, error) { return runtime.WriteSecretFile(stateDir, name, name, text, paneuser.Modes{}) }
	}
	wrote := map[string]string{}
	keep := func(path string) {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		wrote[path] = string(body)
	}
	for name, write := range writers {
		if _, err := os.Lstat(runtime.SecretFilePath(stateDir, name)); err == nil {
			continue
		}
		path, err := write()
		if err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		keep(path)
	}
	gh := runtime.GHConfigDir(stateDir, token)
	if info, err := os.Lstat(gh); err == nil && !info.IsDir() {
		return wrote
	}
	for _, name := range []string{ghconfig.HostsFile, ghconfig.ConfigFile} {
		path := filepath.Join(gh, name)
		writeFile(t, path)
		keep(path)
	}
	return wrote
}

func TestThePruneOfAClaimLeavesEveryFileOfAClaimWhoseTokenExtendsItsOwn(t *testing.T) {
	t.Parallel()
	project, _ := claim.ProjectToken("omp")
	agent := func(issue string, name claim.Agent) claim.Token {
		token, err := claim.AgentToken(project, issue, name)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	for _, pair := range []struct {
		name        string
		short, long claim.Token
	}{
		{"a role of a plan that extends the reviewer", agent("LEGION-43", "reviewer"), agent("LEGION-43", "reviewer-security")},
		{"a second agent of the implementer", agent("LEGION-43", "implementer"), agent("LEGION-43", "implementer-2")},
		{"a role whose name ends in -gh", agent("LEGION-43", "reviewer"), agent("LEGION-43", "reviewer-gh")},
		{"an issue of the project CONTROLLER", claim.ControllerToken(project), agent("CONTROLLER-1", "reviewer")},
	} {
		for _, way := range []struct{ ended, live claim.Token }{{pair.short, pair.long}, {pair.long, pair.short}} {
			for _, prune := range []struct {
				name string
				run  func(dir string)
			}{
				{"the claim's prune", func(dir string) {
					pruningStore{dir: dir, log: quietLogger()}.written(supervise.Claim{Token: way.ended})
				}},
				{"boot's prune", func(dir string) {
					pruneAllBut(dir, []supervise.Claim{{Token: way.ended}, {Token: way.live, Locator: pluginTestLocator(way.live)}}, quietLogger())
				}},
			} {
				t.Run(pair.name+", "+prune.name+" of "+string(way.ended), func(t *testing.T) {
					t.Parallel()
					stateDir := t.TempDir()
					live := launchWrites(t, stateDir, way.live)
					ended := launchWrites(t, stateDir, way.ended)
					prune.run(runtime.SecretsDir(stateDir))
					for path, want := range live {
						if got, err := os.ReadFile(path); err != nil || string(got) != want {
							t.Errorf("the live %s's file %s holds %q (%v), want %q", way.live, path, got, err, want)
						}
					}
					for path := range ended {
						if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
							t.Errorf("the pruned %s's file %s is still there (%v)", way.ended, path, err)
						}
					}
				})
			}
		}
	}
}
