package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/paneuser/paneusertest"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func boundRowAccount(t *testing.T) paneuser.Account {
	return paneuser.Account{Name: "legion-pane", UID: os.Getuid(), GID: os.Getgid(), Home: t.TempDir()}
}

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

//nolint:paralleltest // it gives each op a bound of its own (paneusertest.Bound), which its rows, run beside each other, share.
func TestEveryActAsThePaneUserEndsAtItsBound(t *testing.T) {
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

type heldStore struct {
	mu                 sync.Mutex
	taken              chan struct{}
	trace              string
	acquired, released atomic.Int64
}

func newHeldStore() *heldStore { return &heldStore{taken: make(chan struct{}, 8)} }

func (s *heldStore) Lock() {
	s.mu.Lock()
	s.record("store_lock_taken", s.acquired.Add(1))
	s.taken <- struct{}{}
}

func (s *heldStore) Unlock() {
	s.record("store_lock_released", s.released.Add(1))
	s.mu.Unlock()
}

func (s *heldStore) record(event string, n int64) {
	if s.trace != "" {
		stoppedHelperRecord(s.trace, event, paneusertest.Monotonic(), map[string]any{"n": n})
	}
}

func (s *heldStore) missedAtCutoff(helper *stoppedHelperChild) {
	acquired, released := s.acquired.Load(), s.released.Load()
	if acquired >= 2 {
		return
	}
	with := map[string]any{
		"store_lock_held": acquired > released, "takes": acquired, "releases": released,
		"helper_exited": helper.exited.Load(), "helper_reaped": helper.reaped.Load(),
	}
	if run, wait, err := paneusertest.SchedStat(); err == nil {
		with["run_ns"], with["wait_ns"] = run, wait
	}
	stoppedHelperRecord(s.trace, "missed_at_cutoff", paneusertest.Monotonic(), with)
}

func (s *heldStore) free() bool {
	if !s.mu.TryLock() {
		return false
	}
	s.mu.Unlock()
	return true
}

const asksForTheLockAndWaits = `read request || exit 1
printf '%s\n' '{"kind":"lock"}'
read reply || exit 1
printf '%s\n' '{"kind":"unlock"}'
read reply || exit 1
printf '%s\n' '{"kind":"done"}'
`

//nolint:paralleltest // the stopped act's op has a bound of its own (paneusertest.Bound), and the second act, started once the first holds the lock, has the product's.
func TestAStoppedHelperHoldsTheStoreLockOnlyToItsBound(t *testing.T) {
	clock := startStoppedHelperClock(t)
	clock.hold(t)
	product := *paneuser.Bounds[paneuser.OpWorkspace]
	paneusertest.Bound(t, paneuser.OpWorkspace, paneusertest.RowBound)
	account := boundRowAccount(t)
	store := newHeldStore()
	store.trace = clock.trace
	request := paneuser.WorkspaceRequest{Act: paneuser.ActRemoveIssue, Workspace: paneuser.WorkspaceAt{Dir: "/state/workspaces/acme/widgets/demo-1"}}

	stopped := paneusertest.StandInTraced(t, account, paneusertest.Stops(`{"kind":"lock"}`), clock.trace)
	first := make(chan error, 1)
	go func() {
		_, err := PaneAct(context.Background(), stoppedHelperSwitch{clock.trace, "first", stopped.Switch}, paneuser.OpWorkspace, request, PaneAnswers{Store: store})
		clock.record("first_act_answered", paneusertest.Monotonic(), map[string]any{"error": fmt.Sprint(err)})
		first <- err
	}()
	testwait.Receive(t, "the stopped helper's act to take the store lock", store.taken)
	pid, ok := stopped.PID()
	if !ok {
		t.Fatal("the stopped helper took the store lock and wrote no pid")
	}
	helper := watchStoppedHelperChild(t, clock.trace, "stopped_helper", pid)
	missed := time.AfterFunc(time.Duration(clock.cutoff-paneusertest.Monotonic()), func() { store.missedAtCutoff(helper) })
	t.Cleanup(func() {
		if missed.Stop() && paneusertest.Monotonic() >= clock.cutoff {
			store.missedAtCutoff(helper)
		}
	})

	*paneuser.Bounds[paneuser.OpWorkspace] = product
	second := paneusertest.StandIn(t, account, asksForTheLockAndWaits)
	finished := make(chan error, 1)
	go func() {
		_, err := PaneAct(context.Background(), stoppedHelperSwitch{clock.trace, "second", second.Switch}, paneuser.OpWorkspace, request, PaneAnswers{Store: store})
		clock.record("second_act_answered", paneusertest.Monotonic(), map[string]any{"error": fmt.Sprint(err)})
		finished <- err
	}()

	err := testwait.Receive(t, "the stopped helper's act's answer", first)
	var bound *paneuser.BoundError
	if !errors.As(err, &bound) || bound.Op != paneuser.OpWorkspace || bound.Bound != paneusertest.RowBound {
		t.Fatalf("the stopped helper's act answered %v, want the end of its bound of %s", err, paneusertest.RowBound)
	}
	stopped.Reaped(t)
	if err := testwait.ReceiveWithin(t, time.Until(clock.deadlineAt)-stoppedHelperAnswerSpare, "the second act's answer",
		"the wait runs past the cutoff so that a late take of the store lock is recorded and checked against it", finished); err != nil {
		t.Fatalf("the second act on the store lock failed: %v", err)
	}
	clock.recordNamespace("namespace_at_end")
	clock.check(t)
	if !store.free() {
		t.Error("the store lock is still held once both acts have answered")
	}
	clock.recordProcPasses()
}

func TestAWaitForTheStoreLockEndsAtTheActsContext(t *testing.T) {
	t.Parallel()
	store := newHeldStore()
	store.Lock()
	<-store.taken
	waiting := paneusertest.StandIn(t, boundRowAccount(t), asksForTheLockAndWaits)
	ctx, stop := context.WithTimeout(context.Background(), paneusertest.RowBound)
	defer stop()
	err := paneusertest.Ended(t, paneuser.OpWorkspace, func() error {
		_, err := PaneAct(ctx, waiting.Switch, paneuser.OpWorkspace, paneuser.WorkspaceRequest{Act: paneuser.ActRemoveIssue}, PaneAnswers{Store: store})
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
