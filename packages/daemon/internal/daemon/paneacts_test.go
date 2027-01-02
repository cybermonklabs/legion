package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/capabilities"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/execfile"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/githubrest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/paneuser"
	"github.com/cybermonklabs/legion/packages/daemon/internal/paneuser/paneusertest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store/storetext"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

type paneUserSwitch struct {
	mu  sync.Mutex
	ops []string
}

var _ paneuser.Switch = (*paneUserSwitch)(nil)

func (s *paneUserSwitch) Host(_ context.Context, op string, _ any, _ func(line []byte) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ops = append(s.ops, op)
	return nil
}

func (s *paneUserSwitch) took() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.ops...)
}

var rigPaneUser = paneuser.Account{Name: "legion-pane", UID: 4242, GID: 4242, Home: "/home/legion-pane"}

func paneUserOf(t *testing.T, account paneuser.Account, host paneuser.Switch) *paneuser.Deployment {
	t.Helper()
	pane, err := paneuser.NewDeployment(account, host, "/usr/bin/sudo")
	if err != nil {
		t.Fatalf("the pane user %s: %v", account.Name, err)
	}
	return pane
}

type paneUserRig struct {
	host      *paneUserSwitch
	pane      *paneuser.Deployment
	acts      paneActs
	stateDir  string
	tools     map[string]string
	ran       string
	workspace workspace.Workspace
	image     capabilities.Image
	overlay   string
}

var acmeWidgets = ghrepo.MustParse("acme/widgets")

func newPaneUserRig(t *testing.T) *paneUserRig {
	t.Helper()
	stateDir, bin := t.TempDir(), t.TempDir()
	ran := filepath.Join(t.TempDir(), "ran")
	rig := &paneUserRig{host: &paneUserSwitch{}, stateDir: stateDir, ran: ran, tools: map[string]string{}}
	for _, name := range []string{"git", "jj", "codegraph", "omp"} {
		path := filepath.Join(bin, name)
		if err := execfile.Write(path, []byte("#!/bin/sh\necho "+name+" >>"+ran+"\nexit 0\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		rig.tools[name] = path
	}
	located, err := workspace.Location(stateDir, acmeWidgets, "DEMO-1")
	if err != nil {
		t.Fatal(err)
	}
	rig.workspace = located
	for _, dir := range []string{located.Dir, filepath.Join(located.Clone, ".git", "objects")} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	rig.overlay = filepath.Join(t.TempDir(), "overlay.yml")
	if err := os.WriteFile(rig.overlay, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rig.pane = paneUserOf(t, rigPaneUser, rig.host)
	rig.acts = newPaneActs(rig.pane, rig.tools, "/usr/local/bin:/usr/bin")
	rig.image = capabilities.Image{Launch: rig.tools["omp"], Env: []string{"PATH=" + bin}, WorkDir: stateDir, PaneUser: rig.pane}
	return rig
}

func (r *paneUserRig) outbox(t *testing.T) *outbox {
	t.Helper()
	return r.outboxOf(t, r.acts)
}

func (r *paneUserRig) outboxOf(t *testing.T, acts paneActs) *outbox {
	t.Helper()
	return newOutbox(nil, nil, nil, nil, nil, nil, nil, nil, tellCoreNothing, refuseCorePoint, time.Now, nil, "legion", "DEMO", r.stateDir, "", nil, acts, false, quietLogger())
}

func (r *paneUserRig) review() reviewObjects {
	return reviewObjects{located: r.workspace, git: r.tools["git"], base: strings.Repeat("b", 40), head: strings.Repeat("a", 40), store: &sync.Mutex{}}
}

func (r *paneUserRig) held(t *testing.T, ops ...string) {
	t.Helper()
	if took := r.host.took(); !slices.Equal(took, ops) {
		t.Errorf("the switch took %q, want %q", took, ops)
	}
	if body, err := os.ReadFile(r.ran); err == nil {
		t.Errorf("the daemon ran %q in its own process; under a pane user every one of these runs as that user", body)
	} else if !os.IsNotExist(err) {
		t.Fatalf("read %s: %v", r.ran, err)
	}
}

func TestEveryWorkspaceActUnderAPaneUserRunsThroughTheSwitch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("the outbox provisions a workspace", func(t *testing.T) {
		t.Parallel()
		rig := newPaneUserRig(t)
		_, _ = rig.outbox(t).acts.Provision(ctx, workspace.Request{
			StateDir: rig.stateDir, Repo: acmeWidgets, Issue: "DEMO-1", DefaultBranch: "main",
		}, nil, paneuser.Lines{})
		rig.held(t, "workspace")
	})

	t.Run("the outbox prepares a reviewer's launch commits", func(t *testing.T) {
		t.Parallel()
		rig := newPaneUserRig(t)
		_ = rig.outbox(t).acts.PrepareReview(ctx, rig.stateDir, rig.review(), reviewOrigin{}, paneuser.Lines{})
		rig.held(t, "workspace")

		here := newPaneUserRig(t)
		_ = here.outboxOf(t, newPaneActs(nil, here.tools, "")).acts.PrepareReview(ctx, here.stateDir, here.review(), reviewOrigin{}, paneuser.Lines{})
		if ran, err := os.ReadFile(here.ran); err != nil || !strings.Contains(string(ran), "git") {
			t.Errorf("the review preparation of a daemon with no pane user ran %q, %v in this process; want the git it prepares with", ran, err)
		}
		if took := here.host.took(); len(took) != 0 {
			t.Errorf("the review preparation of a daemon with no pane user went through the switch as %q", took)
		}
	})

	t.Run("the outbox warms the workspace's codegraph index", func(t *testing.T) {
		t.Parallel()
		rig := newPaneUserRig(t)
		_ = rig.acts.WarmCodegraphIndex(ctx, rig.stateDir, rig.workspace.Dir)
		index := filepath.Join(rig.workspace.Dir, ".codegraph")
		t.Cleanup(func() {
			if _, err := os.Stat(index); err == nil {
				t.Errorf("the daemon built %s in its own process", index)
			}
		})
		rig.held(t, "warm-codegraph")
	})

	t.Run("the outbox removes an issue and its task copies", func(t *testing.T) {
		t.Parallel()
		rig := newPaneUserRig(t)
		_ = rig.outbox(t).acts.RemoveIssue(ctx, rig.workspace, &sync.Mutex{}, paneuser.Lines{})
		rig.held(t, "workspace")
	})

	t.Run("the outbox reads why a workspace needs provisioning", func(t *testing.T) {
		t.Parallel()
		rig := newPaneUserRig(t)
		_, _ = rig.outbox(t).unprovisioned(ctx, "DEMO-1", rig.workspace)
		rig.held(t, "workspace")
	})

	t.Run("boot brings each shared clone to the credential helper", func(t *testing.T) {
		t.Parallel()
		rig := newPaneUserRig(t)
		cfg := config.Config{StateDir: rig.stateDir}
		_ = reconfigureCloneCredential(ctx, cfg, rig.tools, rig.acts, quietLogger())
		rig.held(t, "configure-credential")
	})

	t.Run("the boot gate verifies the plugins", func(t *testing.T) {
		t.Parallel()
		rig := newPaneUserRig(t)
		gate := pluginGate{
			env: map[string]string{"PATH": filepath.Dir(rig.tools["omp"])}, workDir: rig.stateDir,
			invocation: rig.tools["omp"], contract: 1, timeout: time.Minute, log: quietLogger(), pane: rig.pane,
		}
		_ = gate.verify(ctx)
		rig.held(t, "gate")
	})

	t.Run("the boot gate reads each role's overlays", func(t *testing.T) {
		t.Parallel()
		rig := newPaneUserRig(t)
		cfg := config.Config{StateDir: rig.stateDir, RoleConfigFiles: map[claim.Role][]string{claim.RoleTester: {rig.overlay}}}
		_ = checkPaneRoleOverlays(ctx, cfg, rig.image, quietLogger())
		rig.held(t, "run", "run")
	})

	t.Run("boot reads whether Oh My Pi falls back to another model", func(t *testing.T) {
		t.Parallel()
		rig := newPaneUserRig(t)
		_, _ = capabilities.ReadModelFallback(ctx, rig.image)
		rig.held(t, "run")
	})

	t.Run("the runtime searches a recorded session", func(t *testing.T) {
		t.Parallel()
		rig := newPaneUserRig(t)
		cfg := config.Config{StateDir: rig.stateDir, Runtime: config.Runtime{Tmux: &config.Tmux{PaneUser: rigPaneUser.Name}}}
		opts := tmuxOptions(cfg, "legion", nil, "", "", tmuxReads{pane: rig.pane}, quietLogger(), "/test/legion")
		if opts.PaneUser.Account() != rigPaneUser || opts.PaneUser.Switch() == nil {
			t.Errorf("the runtime is told pane user %+v and switch %v, want %+v and the daemon's switch", opts.PaneUser.Account(), opts.PaneUser.Switch(), rigPaneUser)
		}
		none := tmuxOptions(config.Config{StateDir: rig.stateDir}, "legion", nil, "", "", tmuxReads{}, quietLogger(), "/test/legion")
		if none.PaneUser != nil {
			t.Errorf("a deployment with no pane user gives the runtime a pane user: %v", none.PaneUser)
		}
	})
}

type recordingWorkspaceSwitch struct {
	mu    sync.Mutex
	asked []paneuser.WorkspaceRequest
}

func (s *recordingWorkspaceSwitch) Host(_ context.Context, _ string, request any, _ func(line []byte) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, request.(paneuser.WorkspaceRequest))
	return context.Canceled
}

func (s *recordingWorkspaceSwitch) requests() []paneuser.WorkspaceRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.asked)
}

func TestPaneUserActsSendTheConfiguredOriginsBundleNotItsPath(t *testing.T) {
	t.Parallel()
	rig := newPaneUserRig(t)
	host := &recordingWorkspaceSwitch{}
	acts := newPaneActs(paneUserOf(t, rigPaneUser, host), rig.tools, "")
	bundle := originCertificate(t)
	caFile := filepath.Join(t.TempDir(), "operator-ca.pem")
	if err := os.WriteFile(caFile, bundle, 0o600); err != nil {
		t.Fatal(err)
	}
	origin := workspace.GitOrigin{Base: "https://git.example.test/mirror", CAFile: caFile}
	request := workspace.Request{StateDir: rig.stateDir, Repo: acmeWidgets, Issue: "DEMO-1", DefaultBranch: "main", Origin: origin}
	_, _ = acts.Provision(t.Context(), request, nil, paneuser.Lines{})
	_ = acts.PrepareReview(t.Context(), rig.stateDir, rig.review(), reviewOrigin{URL: origin.URL(acmeWidgets), Git: origin}, paneuser.Lines{})
	_ = acts.PrepareReview(t.Context(), rig.stateDir, rig.review(), reviewOrigin{Git: origin}, paneuser.Lines{})
	asked := host.requests()
	if len(asked) != 3 {
		t.Fatalf("the switch took %d workspace requests, want a provision and two review preparations", len(asked))
	}
	for _, request := range asked[:2] {
		if request.GitBase != origin.Base || request.GitCA != string(bundle) || strings.Contains(request.GitCA, caFile) {
			t.Errorf("the %s request names base %q and CA %q, want %q and the bundle's bytes rather than %s", request.Act, request.GitBase, request.GitCA, origin.Base, caFile)
		}
	}
	if asked[2].GitBase != "" || asked[2].GitCA != "" {
		t.Errorf("a review with no fetch URL sent base %q and CA %q, want neither", asked[2].GitBase, asked[2].GitCA)
	}

	refused := filepath.Join(t.TempDir(), "not-a-bundle.pem")
	if err := os.WriteFile(refused, []byte("not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	request.Origin.CAFile = refused
	if _, err := acts.Provision(t.Context(), request, nil, paneuser.Lines{}); err == nil || !strings.Contains(err.Error(), "git_ca_file "+refused) {
		t.Fatalf("a provision with a bundle boot refuses = %v, want the git_ca_file refusal", err)
	}
	if got := len(host.requests()); got != 3 {
		t.Fatalf("the refused bundle still sent a request: the switch took %d", got)
	}
}

func TestACloneAsTheDaemonsOwnUserKeepsItsTokenInTheSecretsDirectory(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		linked bool
	}{
		{"an empty state directory", false},
		{"a secrets directory that is a link, as in a run that keeps its sign-ins in memory", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			state, seen := t.TempDir(), t.TempDir()
			secrets := runtime.SecretsDir(state)
			if tc.linked {
				memory := filepath.Join(t.TempDir(), "memory")
				if err := errors.Join(os.Mkdir(memory, 0o700), os.Symlink(memory, secrets)); err != nil {
					t.Fatal(err)
				}
				secrets = memory
			}
			script := `#!/bin/sh
[ -n "$LEGION_PROVISIONING_TOKEN_FILE" ] || exit 0
chmod 0600 "$(dirname "$LEGION_PROVISIONING_TOKEN_FILE")/helper"
n=0
while [ "$n" -lt "$GIT_CONFIG_COUNT" ]; do
  eval "key=\$GIT_CONFIG_KEY_$n value=\$GIT_CONFIG_VALUE_$n"
  [ "$key" != credential.https://github.com.helper ] || helper=$value
  n=$((n + 1))
done
sh -c "${helper#!} get" >'` + seen + `/answer'
grep -rl clone-token '` + state + `' >'` + seen + `/state'
grep -rl clone-token '` + secrets + `' >'` + seen + `/secrets'
exit 1
`
			tools := map[string]string{}
			for _, name := range []string{"git", "jj"} {
				tools[name] = filepath.Join(t.TempDir(), name)
				if err := execfile.Write(tools[name], []byte(script), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			request := workspace.Request{StateDir: state, Repo: acmeWidgets, Issue: "DEMO-1", DefaultBranch: "main", CredentialHelper: workspace.GitHubCredentialHelper}
			token := func(context.Context) (string, error) { return "clone-token", nil }
			if _, err := newPaneActs(nil, tools, "").Provision(t.Context(), request, token, paneuser.Lines{}); err == nil {
				t.Fatal("the provision passed on a git that fails")
			}
			read := func(name string) string {
				t.Helper()
				content, err := os.ReadFile(filepath.Join(seen, name))
				if err != nil {
					t.Fatal(err)
				}
				return string(content)
			}
			if answer := read("answer"); !strings.Contains(answer, "password=clone-token\n") {
				t.Errorf("the clone's credential helper answered %q, want the token", answer)
			}
			if read("secrets") == "" {
				t.Errorf("during the clone the secrets directory held no token")
			}
			for _, file := range strings.Fields(read("state")) {
				if !strings.HasPrefix(file, runtime.SecretsDir(state)+"/") {
					t.Errorf("during the clone %s held the token, want it below %s alone", file, runtime.SecretsDir(state))
				}
			}
			if made, err := os.Stat(secrets); err != nil || made.Mode().Perm() != 0o700 {
				t.Errorf("the secrets directory after the clone: %v (%v), want mode 0700", made, err)
			}
			if left, err := os.ReadDir(secrets); err != nil || len(left) != 0 {
				t.Errorf("the clone left %v (%v) in the secrets directory", left, err)
			}
		})
	}
}

func TestAnActAsThePaneUserKeepsTheClassOfItsFailedMint(t *testing.T) {
	t.Parallel()
	const answer = "git fetch could not authenticate"
	helper := `read -r request || exit 3
printf '%s\n' '{"kind":"token"}'
read -r reply || exit 4
case "$reply" in *'"error"'*) ;; *) exit 5 ;; esac
printf '%s\n' '{"kind":"done","error":"` + answer + `"}'
`
	for _, tc := range []struct {
		name           string
		mint           error
		refused, waits bool
	}{
		{name: "GitHub's refusal", mint: fmt.Errorf("mint the implement App token for acme: %w", appauth.ErrNotInstalled), refused: true},
		{name: "GitHub's trouble", mint: &appauth.TransientError{Err: errors.New("GitHub answered HTTP 502")}, waits: true},
		{name: "an ordinary failure", mint: errors.New("read the App's key: permission denied")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			host := paneusertest.StandIn(t, boundRowAccount(t), helper).Switch
			asked := 0
			_, err := PaneAct(t.Context(), host, paneuser.OpWorkspace, paneuser.WorkspaceRequest{}, PaneAnswers{
				Token: func(context.Context) (string, error) { asked++; return "", tc.mint },
			})
			if asked != 1 || err == nil || err.Error() != answer {
				t.Fatalf("the act asked for %d tokens and answered %v, want one token asked for and the helper's answer alone", asked, err)
			}
			classified := appauth.LaunchFailure(err)
			refused, waits := errors.As(classified, new(*runtime.CredentialRefused)), errors.As(classified, new(*runtime.CredentialWaits))
			if refused != tc.refused || waits != tc.waits {
				t.Fatalf("the act's error reads as refused %v and waits %v at the launch, want %v and %v", refused, waits, tc.refused, tc.waits)
			}
		})
	}
}

func TestAnInterruptedPaneActKeepsTheClassOfItsFailedMint(t *testing.T) {
	t.Parallel()
	const ask = `read -r request || exit 3
printf '%s\n' '{"kind":"token"}'
read -r reply || exit 4
case "$reply" in *'"error"'*) ;; *) exit 5 ;; esac
`
	refusal := fmt.Errorf("Cipher: installation suspended for acme: %w", appauth.ErrNotInstalled)
	const retryAfter = 42 * time.Second
	wait := &appauth.TransientError{Err: &appauth.AnswerError{
		Err:    errors.New("GitHub rate limited the mint"),
		Answer: &githubrest.Answer{RateLimited: true, RetryAfter: retryAfter},
	}}
	ordinary := errors.New("read the App's key: permission denied")
	for _, end := range []struct {
		name, script, diagnostic string
	}{
		{"nonzero exit", "printf 'helper diagnostic %3072d\\n' 0 >&2\nexit 17\n", "exit status 17"},
		{"no done line", "exit 0\n", "the workspace helper ended before it answered"},
	} {
		t.Run(end.name, func(t *testing.T) {
			t.Parallel()
			for _, mint := range []struct {
				name    string
				err     error
				refused bool
				wait    time.Duration
			}{
				{name: "refusal", err: refusal, refused: true},
				{name: "wait", err: wait, wait: retryAfter},
				{name: "ordinary failure", err: ordinary},
			} {
				t.Run(mint.name, func(t *testing.T) {
					t.Parallel()
					host := paneusertest.StandIn(t, boundRowAccount(t), ask+end.script).Switch
					asked := 0
					_, err := PaneAct(t.Context(), host, paneuser.OpWorkspace, paneuser.WorkspaceRequest{}, PaneAnswers{
						Token: func(context.Context) (string, error) { asked++; return "", mint.err },
					})
					if asked != 1 || err == nil || !strings.Contains(err.Error(), end.diagnostic) {
						t.Fatalf("the act asked for %d tokens and returned %v, want one request and %q", asked, err, end.diagnostic)
					}
					classified := appauth.LaunchFailure(err)
					var waits *runtime.CredentialWaits
					refused := errors.As(classified, new(*runtime.CredentialRefused))
					waiting := errors.As(classified, &waits)
					if refused != mint.refused || waiting != (mint.wait != 0) {
						t.Fatalf("lost mint classification: refused=%v, waits=%v, want refused=%v, waits=%v (helper: %s)", refused, waiting, mint.refused, mint.wait != 0, end.diagnostic)
					}
					if waiting && waits.RetryAfter != mint.wait {
						t.Errorf("retry after %s, want %s", waits.RetryAfter, mint.wait)
					}
					if refused && !strings.Contains(storetext.FarSideError(classified.Error()), mint.err.Error()) {
						t.Errorf("the claim would not record the refusal %q", mint.err)
					}
					if !refused && !waiting && errors.Is(err, mint.err) {
						t.Errorf("ordinary mint failure replaced the helper's error: %v", err)
					}
				})
			}
		})
	}
}
