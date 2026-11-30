package daemon

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/capabilities"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// paneUserSwitch is a paneuser.Switch that runs nothing: it records the op of each request and
// answers with no line. A seam that still acted in the daemon's own process would run one of the
// recording tools below, which no row allows.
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

// took is the ops the daemon sent, in order.
func (s *paneUserSwitch) took() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.ops...)
}

// paneUserRig is what one row of the inventory drives: a state directory with a shared clone and
// an issue's workspace in it, the recording git, jj and Oh My Pi the daemon would run itself, and
// the switch every act must go through instead.
type paneUserRig struct {
	host      *paneUserSwitch
	acts      paneActs
	stateDir  string
	tools     map[string]string
	ran       string // the file a recording tool writes its own name into
	workspace workspace.Workspace
	image     capabilities.Image
	overlay   string
}

// acmeWidgets is the repository every row's workspace belongs to.
var acmeWidgets = ghrepo.MustParse("acme/widgets")

// newPaneUserRig builds the rig. Every tool the daemon would run is a script that records that it
// ran: a row reads the recording file to say whether the act happened in this process.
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
	for _, dir := range []string{located.Dir, filepath.Join(located.Clone, ".git")} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	rig.overlay = filepath.Join(t.TempDir(), "overlay.yml")
	if err := os.WriteFile(rig.overlay, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rig.acts = newPaneActs(rig.host, rig.tools, "/usr/local/bin:/usr/bin")
	rig.image = capabilities.Image{Launch: rig.tools["omp"], Env: []string{"PATH=" + bin}, WorkDir: stateDir, Switch: rig.host}
	return rig
}

// outbox is the outbox the production closures of a daemon under a pane user are built in.
func (r *paneUserRig) outbox(t *testing.T) *outbox {
	t.Helper()
	return newOutbox(nil, nil, nil, nil, nil, nil, nil, nil, nil, "legion", "DEMO", r.stateDir, "", nil, r.acts, false, quietLogger())
}

// held fails t unless the switch took exactly ops and no tool ran in this process.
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

// Every act a workspace, the boot gate or a capability read makes runs as the pane user, through
// the switch, and never in the daemon's own process (R4, D15): one row per seam, so a seam added
// to the daemon without a row here is caught by the list the plan's codegraph read built, and a
// seam that fell back to acting in this process is caught by the recording tool it would run.
//
// The resume searches are the runtime's seam (runtime/tmux's
// TestAResumeUnderAPaneUserSearchesThroughTheSwitch): the daemon's share of it is handing the
// runtime the pane user's account and switch, which the last row reads.
func TestEveryWorkspaceActUnderAPaneUserRunsThroughTheSwitch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("the outbox provisions a workspace", func(t *testing.T) {
		t.Parallel()
		rig := newPaneUserRig(t)
		_, _ = rig.outbox(t).provision(ctx, workspace.Request{
			StateDir: rig.stateDir, Repo: acmeWidgets, Issue: "DEMO-1", DefaultBranch: "main",
		})
		rig.held(t, "workspace")
	})

	t.Run("the outbox warms the workspace's codegraph index", func(t *testing.T) {
		t.Parallel()
		rig := newPaneUserRig(t)
		// The outbox's provision closure makes this call once the provision above has answered.
		// The in-process warm-up runs in a goroutine, so the index directory it would make is
		// read again at the row's end, by when any goroutine this call started has had the row's
		// whole span to make it.
		_ = rig.acts.WarmCodegraphIndex(ctx, rig.stateDir, rig.workspace.Dir)
		index := filepath.Join(rig.workspace.Dir, ".codegraph")
		t.Cleanup(func() {
			if _, err := os.Stat(index); err == nil {
				t.Errorf("the daemon built %s in its own process", index)
			}
		})
		rig.held(t, "warm-codegraph")
	})

	t.Run("the outbox removes a workspace", func(t *testing.T) {
		t.Parallel()
		rig := newPaneUserRig(t)
		_ = rig.outbox(t).remove(ctx, rig.workspace, &sync.Mutex{})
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
			invocation: rig.tools["omp"], contract: 1, timeout: time.Minute, log: quietLogger(), host: rig.host,
		}
		_ = gate.verify(ctx)
		rig.held(t, "gate")
	})

	t.Run("the boot gate reads each role's overlays", func(t *testing.T) {
		t.Parallel()
		rig := newPaneUserRig(t)
		cfg := config.Config{StateDir: rig.stateDir, RoleConfigFiles: map[claim.Role][]string{claim.RoleTester: {rig.overlay}}}
		_ = checkPaneRoleOverlays(ctx, cfg, rig.image, quietLogger())
		// Two runs, as a read of one role's one overlay makes in this process: the file alone,
		// then the whole PI_CONFIG_FILES value it stands in (capabilities.CheckOverlays). No
		// other role names an overlay, and a role with none is read not at all.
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
		account := paneuser.Account{Name: "legion-pane", UID: 4242, GID: 4242, Home: "/home/legion-pane"}
		cfg := config.Config{StateDir: rig.stateDir, Runtime: config.Runtime{Tmux: &config.Tmux{PaneUser: account.Name}}}
		opts := tmuxOptions(cfg, "legion", nil, "", "", nil, account, rig.host, quietLogger())
		if opts.PaneUser != account || opts.PaneSwitch == nil {
			t.Errorf("the runtime is told pane user %+v and switch %v, want %+v and the daemon's switch", opts.PaneUser, opts.PaneSwitch, account)
		}
		none := tmuxOptions(config.Config{StateDir: rig.stateDir}, "legion", nil, "", "", nil, paneuser.Account{}, nil, quietLogger())
		if none.PaneSwitch != nil {
			t.Errorf("a deployment with no pane user gives the runtime a switch: %v", none.PaneSwitch)
		}
	})
}
