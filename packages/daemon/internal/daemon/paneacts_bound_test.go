package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/paneuser/paneusertest"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// boundRowAccount is the pane user a stand-in helper runs as: this process's own user, which a
// switch with no sudo runs every helper as.
func boundRowAccount(t *testing.T) paneuser.Account {
	return paneuser.Account{Name: "legion-pane", UID: os.Getuid(), GID: os.Getgid(), Home: t.TempDir()}
}

// boundRowState is a state directory with the roots a boot prepares (paneuser.PrepareStateDir),
// under which an act makes the layout of its own repository (ensureLayout).
func boundRowState(t *testing.T) string {
	t.Helper()
	state := t.TempDir()
	for _, root := range []string{workspace.CloneRoot(state), workspace.WorkspaceRoot(state)} {
		if err := os.MkdirAll(root, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	return state
}

// Every act the daemon makes as the pane user waits on that user's helper, and each ends at its
// op's bound whatever its caller's context: the outbox's provision, review preparation, removal
// and state read, the codegraph warm-up, the boot's clone credential fix-up, the gate op, the
// boot's probe of the switch and each launch's run of that probe again. Each row holds one act to
// a helper the pane user stopped with SIGSTOP and to one that writes a line with no end: the act
// answers within the bound, its error names the op and the bound, and the helper is gone. The
// callers' contexts are the background one, as the outbox's lane and the boot's are: no deadline
// of theirs ends the act.
//
// The launch's session search and carry are the tmux runtime's rows
// (TestTheSessionSearchAndCarryEndAtTheirBound), the capability reads' run the capabilities
// package's (TestARunAsThePaneUserEndsAtItsBound), and the gate as the boot and each launch run
// it, which ends at a tighter bound of its own, TestALaunchsRunOfTheGateEndsAtItsOwnBound and
// TestABootUnderAPaneUserEndsItsGateAtTheOneAttemptsBound.
func TestEveryActAsThePaneUserEndsAtItsBound(t *testing.T) {
	// Not parallel: it gives each op a bound of its own (paneusertest.Bound), which its rows, run beside each other, share.
	ctx := context.Background()
	acts := []struct {
		name string
		op   string
		act  func(t *testing.T, pane *paneuser.Deployment) error
	}{
		{"the outbox provisions a workspace", paneuser.OpWorkspace, func(t *testing.T, pane *paneuser.Deployment) error {
			_, err := newPaneActs(pane, nil, "").Provision(ctx, workspace.Request{
				StateDir: boundRowState(t), Repo: acmeWidgets, Issue: "DEMO-1", DefaultBranch: "main",
				CredentialHelper: workspace.GitHubCredentialHelper, StoreLock: &sync.Mutex{},
			}, nil, paneuser.Lines{})
			return err
		}},
		{"the outbox prepares a reviewer's launch commits", paneuser.OpWorkspace, func(t *testing.T, pane *paneuser.Deployment) error {
			state := boundRowState(t)
			located, err := workspace.Location(state, acmeWidgets, "DEMO-1")
			if err != nil {
				t.Fatal(err)
			}
			return newPaneActs(pane, nil, "").PrepareReview(ctx, state, reviewObjects{
				located: located, git: "/usr/bin/git", base: strings.Repeat("b", 40), head: strings.Repeat("a", 40), store: &sync.Mutex{},
			}, reviewOrigin{}, paneuser.Lines{})
		}},
		{"the outbox removes a workspace", paneuser.OpWorkspace, func(t *testing.T, pane *paneuser.Deployment) error {
			located, err := workspace.Location(boundRowState(t), acmeWidgets, "DEMO-1")
			if err != nil {
				t.Fatal(err)
			}
			return newPaneActs(pane, nil, "").Remove(ctx, located, &sync.Mutex{}, paneuser.Lines{})
		}},
		{"the outbox removes an issue and its task copies", paneuser.OpWorkspace, func(t *testing.T, pane *paneuser.Deployment) error {
			located, err := workspace.Location(boundRowState(t), acmeWidgets, "DEMO-1")
			if err != nil {
				t.Fatal(err)
			}
			return newPaneActs(pane, nil, "").RemoveIssue(ctx, located, &sync.Mutex{}, paneuser.Lines{})
		}},
		{"the outbox reads why a workspace needs provisioning", paneuser.OpWorkspace, func(t *testing.T, pane *paneuser.Deployment) error {
			located, err := workspace.Location(boundRowState(t), acmeWidgets, "DEMO-1")
			if err != nil {
				t.Fatal(err)
			}
			_, err = newPaneActs(pane, nil, "").Unprovisioned(ctx, located)
			return err
		}},
		{"the outbox warms the workspace's codegraph index", paneuser.OpWarmCodegraph, func(t *testing.T, pane *paneuser.Deployment) error {
			state := boundRowState(t)
			return newPaneActs(pane, nil, "").WarmCodegraphIndex(ctx, state, filepath.Join(workspace.WorkspaceRoot(state), "acme", "widgets", "demo-1"))
		}},
		// The act itself, which the fix-up under a pane user logs the failure of and goes on past
		// (paneUserActs.ConfigureCloneCredential, TestABootGoesOnWhenItsCredentialFixUpAsThePaneUserFails).
		{"boot brings each shared clone to the credential helper", paneuser.OpConfigureCredential, func(t *testing.T, pane *paneuser.Deployment) error {
			return paneUserActs{pane: pane}.credentialFixUp(ctx, boundRowState(t), paneuser.Entries{}, paneuser.Entries{})
		}},
		{"the boot gate verifies the plugins", paneuser.OpGate, func(t *testing.T, pane *paneuser.Deployment) error {
			gate := pluginGate{
				env: map[string]string{"PATH": "/usr/bin:/bin"}, workDir: t.TempDir(),
				invocation: "omp", contract: 1, timeout: time.Minute, log: quietLogger(), pane: pane,
			}
			return gate.verify(ctx)
		}},
		{"boot proves the sudo rule with the self-test", paneuser.OpSelfTest, func(t *testing.T, pane *paneuser.Deployment) error {
			probe := paneUserProbe{host: pane.Switch(), account: pane.Account(), readProc: os.ReadFile, groups: daemonGroups}
			return probe.run(ctx)
		}},
		{"boot asks which files the pane user reads", paneuser.OpCanRead, func(t *testing.T, pane *paneuser.Deployment) error {
			overlay := filepath.Join(t.TempDir(), "overlay.yml")
			if err := os.WriteFile(overlay, []byte("{}\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			cfg := config.Config{Runtime: config.Runtime{Tmux: &config.Tmux{PiConfigFiles: []string{overlay}}}}
			probe := paneUserProbe{host: pane.Switch(), account: pane.Account(), cfg: cfg, lookup: func(string) (string, bool) { return "", false }}
			return probe.keys(ctx)
		}},
		// The probe each launch runs again where the boot's ended before it answered or finished,
		// or could not read its self-test helper's /proc entry, until a run answers with no fault,
		// finishes and reads that entry (launchProbe): the first of its two acts, the self-test,
		// which a stopped helper holds.
		{"a launch runs the boot probe again", paneuser.OpSelfTest, func(t *testing.T, pane *paneuser.Deployment) error {
			probe := paneUserProbe{host: pane.Switch(), account: pane.Account(), readProc: os.ReadFile, groups: daemonGroups}
			return newLaunchProbe(probe, errors.New("the boot's own run of the probe ended before it answered")).beforeLaunch(ctx)
		}},
	}
	bounded := map[string]bool{}
	for _, act := range acts {
		if !bounded[act.op] {
			bounded[act.op] = true
			paneusertest.Bound(t, act.op, paneusertest.RowBound)
		}
	}
	for _, act := range acts {
		for _, helper := range []struct{ name, body string }{
			{"a helper that stopped itself", paneusertest.Stops()},
			{"a helper that writes an endless line", paneusertest.WritesAnEndlessLine()},
		} {
			t.Run(act.name+"/"+helper.name, func(t *testing.T) {
				t.Parallel()
				stood := paneusertest.StandIn(t, boundRowAccount(t), helper.body)
				pane, err := paneuser.NewDeployment(boundRowAccount(t), stood.Switch, "")
				if err != nil {
					t.Fatal(err)
				}
				err = paneusertest.Ended(t, act.op, func() error { return act.act(t, pane) })
				paneusertest.NamesTheBound(t, err, act.op)
				stood.Gone(t)
			})
		}
	}
}

// heldStore is a repository's store lock as a row hands it to an act: a mutex, a signal on each
// Lock once it is held, and a read of whether it is free. It has no TryLock, so every act's wait
// for it is the one that waits on its context (lockWithin).
type heldStore struct {
	mu    sync.Mutex
	taken chan struct{}
}

func newHeldStore() *heldStore { return &heldStore{taken: make(chan struct{}, 8)} }

func (s *heldStore) Lock() {
	s.mu.Lock()
	s.taken <- struct{}{}
}

func (s *heldStore) Unlock() { s.mu.Unlock() }

// free is whether nothing holds the lock, read by taking it and letting it go at once.
func (s *heldStore) free() bool {
	if !s.mu.TryLock() {
		return false
	}
	s.mu.Unlock()
	return true
}

// asksForTheLockAndWaits is a helper that reads its request, asks for the store lock and waits
// for the answer, then lets the lock go and answers: a provision's own exchange with the daemon,
// cut to the lock. It ends where its input ends, as the real helper does.
const asksForTheLockAndWaits = `read request || exit 1
printf '%s\n' '{"kind":"lock"}'
read reply || exit 1
printf '%s\n' '{"kind":"unlock"}'
read reply || exit 1
printf '%s\n' '{"kind":"done"}'
`

// A helper the pane user stopped with SIGSTOP once it held a repository's store lock holds that
// lock, its act and a second provision of the same repository only to its op's bound: the stopped
// act then fails naming the op and the bound, its helper is gone, the lock is free again, and the
// second provision, which waited for the lock, takes it and finishes.
func TestAStoppedHelperHoldsTheStoreLockOnlyToItsBound(t *testing.T) {
	// Not parallel: the stopped act's op has a bound of its own (paneusertest.Bound), and the
	// second act, started once the first holds the lock, has the product's.
	product := *paneuser.Bounds[paneuser.OpWorkspace]
	paneusertest.Bound(t, paneuser.OpWorkspace, paneusertest.RowBound)
	account := boundRowAccount(t)
	store := newHeldStore()
	request := paneuser.WorkspaceRequest{Act: paneuser.ActRemove, Workspace: paneuser.WorkspaceAt{Dir: "/state/workspaces/acme/widgets/demo-1"}}

	stopped := paneusertest.StandIn(t, account, paneusertest.Stops(`{"kind":"lock"}`))
	first := make(chan error, 1)
	go func() {
		_, err := PaneAct(context.Background(), stopped.Switch, paneuser.OpWorkspace, request, PaneAnswers{Store: store})
		first <- err
	}()
	testwait.Receive(t, "the stopped helper's act to take the store lock", store.taken)

	*paneuser.Bounds[paneuser.OpWorkspace] = product
	second := paneusertest.StandIn(t, account, asksForTheLockAndWaits)
	finished := make(chan error, 1)
	go func() {
		_, err := PaneAct(context.Background(), second.Switch, paneuser.OpWorkspace, request, PaneAnswers{Store: store})
		finished <- err
	}()

	// An act that holds the store lock past its op's bound holds it for ever: its helper is
	// stopped. testwait.Receive catches that, at the end of testwait.DefaultSpan or at the test
	// binary's deadline less testwait's margin, whichever is sooner.
	err := testwait.Receive(t, "the stopped helper's act's answer", first)
	var bound *paneuser.BoundError
	if !errors.As(err, &bound) || bound.Op != paneuser.OpWorkspace || bound.Bound != paneusertest.RowBound {
		t.Fatalf("the stopped helper's act answered %v, want the end of its bound of %s", err, paneusertest.RowBound)
	}
	stopped.Gone(t)
	// A second provision whose lock the stopped act never let go waits the workspace op's four
	// hours, past testwait.Receive's bound (testwait.DefaultSpan, or the test binary's deadline less
	// testwait's margin when that is sooner), which catches it.
	if err := testwait.Receive(t, "the second provision's answer", finished); err != nil {
		t.Fatalf("the second provision of the repository failed: %v", err)
	}
	if !store.free() {
		t.Error("the store lock is still held once both acts have answered")
	}
}

// An act whose helper asks for a store lock that another act holds waits for it only until its
// own context ends: it then fails, its helper is told to stop, and the lock it never took is not
// taken from the act that holds it. Once that act lets go, the lock is free.
func TestAWaitForTheStoreLockEndsAtTheActsContext(t *testing.T) {
	t.Parallel()
	store := newHeldStore()
	store.Lock()
	<-store.taken
	waiting := paneusertest.StandIn(t, boundRowAccount(t), asksForTheLockAndWaits)
	ctx, stop := context.WithTimeout(context.Background(), paneusertest.RowBound)
	defer stop()
	// An act that waits for the store lock past its context's end waits for ever: the row holds
	// the lock until the act has answered. Ended catches that, at the end of testwait.DefaultSpan or
	// at the test binary's deadline less testwait's margin, whichever is sooner (testwait.Receive).
	err := paneusertest.Ended(t, paneuser.OpWorkspace, func() error {
		_, err := PaneAct(ctx, waiting.Switch, paneuser.OpWorkspace, paneuser.WorkspaceRequest{Act: paneuser.ActRemove}, PaneAnswers{Store: store})
		return err
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("the act answered %v, want the end of its context", err)
	}
	if store.free() {
		t.Error("the store lock was let go while the act that holds it still held it")
	}
	store.Unlock()
	testwait.Eventually(t, "the store lock to be free once its holder let it go", store.free)
}
