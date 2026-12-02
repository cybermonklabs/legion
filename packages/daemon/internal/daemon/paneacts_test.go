package daemon

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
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

// rigPaneUser is the account the rows of the inventory stand in for the operator's pane user.
// No act a row makes gives a file to its group: every one goes through the switch.
var rigPaneUser = paneuser.Account{Name: "legion-pane", UID: 4242, GID: 4242, Home: "/home/legion-pane"}

// paneUserOf is the pane user of a deployment whose panes run as account, built whole as readTmux
// builds it (paneuser.NewDeployment): host stands in for the helper every act runs through, and
// the sudo is one an operator's rule admits, which nothing a row runs reaches.
func paneUserOf(t *testing.T, account paneuser.Account, host paneuser.Switch) *paneuser.Deployment {
	t.Helper()
	pane, err := paneuser.NewDeployment(account, host, "/usr/bin/sudo")
	if err != nil {
		t.Fatalf("the pane user %s: %v", account.Name, err)
	}
	return pane
}

// paneUserRig is what one row of the inventory drives: a state directory with a shared clone and
// an issue's workspace in it, and the layout above the issue's reviewer clone, standing as earlier
// provisions left them (an act leaves a layout directory that stands as it is, ensureLayout); the
// recording git, jj and Oh My Pi the daemon would run itself; and the switch every act must go
// through instead.
type paneUserRig struct {
	host      *paneUserSwitch
	pane      *paneuser.Deployment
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
	review, err := workspace.ReviewLocation(stateDir, acmeWidgets, "DEMO-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{located.Dir, filepath.Join(located.Clone, ".git"), filepath.Dir(review)} {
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

// outbox is the outbox of a daemon under a pane user, holding the acts newOutbox is given, and
// outboxOf the same one of a daemon whose acts are the ones given: a deployment with no pane
// user hands newPaneActs no pane user, and every act of it runs in this process.
func (r *paneUserRig) outbox(t *testing.T) *outbox {
	t.Helper()
	return r.outboxOf(t, r.acts)
}

func (r *paneUserRig) outboxOf(t *testing.T, acts paneActs) *outbox {
	t.Helper()
	return newOutbox(nil, nil, nil, nil, nil, nil, nil, nil, nil, "legion", "DEMO", r.stateDir, "", nil, acts, false, quietLogger())
}

// reviewRequest is the reviewer's own clone of the rig's issue, as the outbox asks for one
// (ensureReviewClone): made from the rig's shared clone into the place ReviewLocation names.
func (r *paneUserRig) reviewRequest(t *testing.T) workspace.ReviewRequest {
	t.Helper()
	review, err := workspace.ReviewLocation(r.stateDir, acmeWidgets, "DEMO-1")
	if err != nil {
		t.Fatal(err)
	}
	return workspace.ReviewRequest{
		Clone: r.workspace.Clone, Dir: review, Repo: acmeWidgets, Issue: "DEMO-1", DefaultBranch: "main",
	}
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
		_, _ = rig.outbox(t).acts.Provision(ctx, workspace.Request{
			StateDir: rig.stateDir, Repo: acmeWidgets, Issue: "DEMO-1", DefaultBranch: "main",
		}, nil)
		rig.held(t, "workspace")
	})

	t.Run("the outbox provisions the reviewer's own clone", func(t *testing.T) {
		t.Parallel()
		rig := newPaneUserRig(t)
		_ = rig.outbox(t).acts.ProvisionReview(ctx, rig.stateDir, rig.reviewRequest(t), reviewOrigin{})
		rig.held(t, "workspace")

		// The same act of a deployment that names no pane user runs in this process, where it
		// always has: the git it clones the shared clone with is the one this rig records.
		here := newPaneUserRig(t)
		_ = here.outboxOf(t, newPaneActs(nil, here.tools, "")).acts.ProvisionReview(ctx, here.stateDir, here.reviewRequest(t), reviewOrigin{})
		if ran, err := os.ReadFile(here.ran); err != nil || !strings.Contains(string(ran), "git") {
			t.Errorf("the review clone of a daemon with no pane user ran %q, %v in this process; want the git it is cloned with", ran, err)
		}
		if took := here.host.took(); len(took) != 0 {
			t.Errorf("the review clone of a daemon with no pane user went through the switch as %q", took)
		}
	})

	t.Run("the outbox removes the reviewer's own clone with the workspace", func(t *testing.T) {
		t.Parallel()
		rig := newPaneUserRig(t)
		review := rig.reviewRequest(t).Dir
		if err := os.MkdirAll(filepath.Join(review, ".jj"), 0o750); err != nil {
			t.Fatal(err)
		}
		_ = rig.acts.RemoveReview(ctx, review)
		rig.held(t, "workspace")
		// The clone and every file below it are the pane user's, so the daemon deletes none of
		// it here: the helper the switch took the act for does.
		if _, err := os.Stat(review); err != nil {
			t.Errorf("the daemon removed the review clone %s in its own process: %v", review, err)
		}

		// With no pane user the same act removes it here, where it always has.
		here := newPaneUserRig(t)
		gone := here.reviewRequest(t).Dir
		if err := os.MkdirAll(filepath.Join(gone, ".jj"), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := newPaneActs(nil, here.tools, "").RemoveReview(ctx, gone); err != nil {
			t.Fatalf("the review clone removal of a daemon with no pane user: %v", err)
		}
		if _, err := os.Lstat(gone); !os.IsNotExist(err) {
			t.Errorf("%s is still there after the removal: %v", gone, err)
		}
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
		_ = rig.outbox(t).acts.Remove(ctx, rig.workspace, &sync.Mutex{})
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
		cfg := config.Config{StateDir: rig.stateDir, Runtime: config.Runtime{Tmux: &config.Tmux{PaneUser: rigPaneUser.Name}}}
		opts := tmuxOptions(cfg, "legion", nil, "", "", tmuxReads{pane: rig.pane}, quietLogger())
		if opts.PaneUser.Account() != rigPaneUser || opts.PaneUser.Switch() == nil {
			t.Errorf("the runtime is told pane user %+v and switch %v, want %+v and the daemon's switch", opts.PaneUser.Account(), opts.PaneUser.Switch(), rigPaneUser)
		}
		none := tmuxOptions(config.Config{StateDir: rig.stateDir}, "legion", nil, "", "", tmuxReads{}, quietLogger())
		if none.PaneUser != nil {
			t.Errorf("a deployment with no pane user gives the runtime a pane user: %v", none.PaneUser)
		}
	})
}
