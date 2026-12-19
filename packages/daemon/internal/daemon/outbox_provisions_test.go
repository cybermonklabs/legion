package daemon

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testkernel"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// Under tmux the daemon provisions every issue's workspace on its own host, each a jj workspace of
// its repository's one shared clone, and a project of one repository may have hundreds to
// provision at once — every claim a daemon taking over a store relaunches. Provisions of
// different issues run side by side; each is handed its repository's one store lock
// (workspace.Request.StoreLock), which workspace.Provision holds for every command on the clone,
// so those never overlap, and lets go for the checkout, and the wait for one of the
// provisionConcurrency checkout places (workspace.Request.CheckoutSlot), which it holds for the
// checkout alone.

// storeSteps counts the store steps of two provisions of one repository (storeStep): how many run
// at once, and the most that ever did. came holds each issue's arrivals at a store step, made
// before its provision takes the store lock.
type storeSteps struct {
	inStore, worst atomic.Int32
	came           map[string]chan struct{}
}

// newStoreSteps is the store steps of the provisions of issues, each of which comes to a store
// step twice.
func newStoreSteps(issues ...string) *storeSteps {
	steps := &storeSteps{came: map[string]chan struct{}{}}
	for _, issue := range issues {
		steps.came[issue] = make(chan struct{}, 2)
	}
	return steps
}

// storeStep is a stand-in for the commands a provision runs on the shared clone: under the
// request's store lock, counting how many run at once. It holds the lock until the other
// provision has come to its own store step of the same turn, so a lock that let both in would
// have the two steps run at once.
func storeStep(t *testing.T, request workspace.Request, steps *storeSteps) {
	t.Helper()
	if request.StoreLock == nil {
		t.Errorf("the provision of %s was handed no store lock", request.Issue)
		return
	}
	steps.came[request.Issue] <- struct{}{}
	request.StoreLock.Lock()
	defer request.StoreLock.Unlock()
	now := steps.inStore.Add(1)
	defer steps.inStore.Add(-1)
	for seen := steps.worst.Load(); now > seen && !steps.worst.CompareAndSwap(seen, now); seen = steps.worst.Load() {
	}
	for issue, came := range steps.came {
		if issue == request.Issue {
			continue
		}
		select {
		case <-came:
		case <-time.After(20 * time.Second):
			t.Errorf("the store step of %s waited 20s for the provision of %s to come to its own", request.Issue, issue)
		}
	}
}

// Two issues of one repository provision at the same time: the second starts while the first is
// still provisioning (each checkout waits for the other's to begin), and their store steps never
// overlap, since both are handed the repository's one lock.
func TestProvisionsOfTwoIssuesOverlapAndTheirStoreStepsDoNot(t *testing.T) {
	t.Parallel()
	steps := newStoreSteps("WIDGETS-1", "WIDGETS-2")
	var checkouts atomic.Int32
	overlapped := make(chan struct{})
	var once sync.Once
	locks := map[string]sync.Locker{}
	var locksMu sync.Mutex
	r := &outbox{
		stateDir: t.TempDir(), tokens: outboxTokens{}, log: quietLogger(),
		acts: outboxActs{provision: func(_ context.Context, request workspace.Request) (workspace.Workspace, error) {
			locksMu.Lock()
			locks[request.Issue] = request.StoreLock
			locksMu.Unlock()
			storeStep(t, request, steps)
			if checkouts.Add(1) == 2 {
				once.Do(func() { close(overlapped) })
			}
			select {
			case <-overlapped:
			case <-time.After(20 * time.Second):
				return workspace.Workspace{}, fmt.Errorf("the provision of %s never overlapped another's", request.Issue)
			}
			storeStep(t, request, steps)
			return workspace.Workspace{}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		now: time.Now,
	}
	repo := ghrepo.MustParse("acme/widgets")
	var wg sync.WaitGroup
	for _, key := range []string{"WIDGETS-1", "WIDGETS-2"} {
		wg.Add(1)
		go func(key string) {
			defer wg.Done()
			if err := r.provisionIn(context.Background(), key, repo, "main", false); err != nil {
				t.Errorf("provision %s: %v", key, err)
			}
		}(key)
	}
	wg.Wait()
	if got := steps.worst.Load(); got != 1 {
		t.Errorf("%d store steps ran at once, want one at a time", got)
	}
	if locks["WIDGETS-1"] == nil || locks["WIDGETS-1"] != locks["WIDGETS-2"] {
		t.Errorf("the two issues of one repository were handed store locks %p and %p, want the repository's one", locks["WIDGETS-1"], locks["WIDGETS-2"])
	}

	// Another repository's clone is another store: its provision is handed another lock.
	var other sync.Locker
	r.acts = outboxActs{provision: func(_ context.Context, request workspace.Request) (workspace.Workspace, error) {
		other = request.StoreLock
		return workspace.Workspace{}, nil
	}}
	if err := r.provisionIn(context.Background(), "GADGETS-1", ghrepo.MustParse("acme/gadgets"), "main", false); err != nil {
		t.Fatal(err)
	}
	if other == nil || other == locks["WIDGETS-1"] {
		t.Errorf("another repository's provision was handed store lock %p, want one of its own (widgets' is %p)", other, locks["WIDGETS-1"])
	}
}

// At most provisionConcurrency checkouts run at once: one more waits for a running one to end. Each
// provision is handed the wait for a place, which it takes around its checkout.
func TestCheckoutsAreBoundedByTheirConcurrency(t *testing.T) {
	t.Parallel()
	// The stand-in checkouts take no store lock and nothing here reads a clock or holds a
	// connection, so every goroutine of the bubble comes to block on a channel: each running
	// checkout on release, the one more on a place (provisionLocks.slot). synctest.Wait returns only
	// then, so the count it reads can no longer change.
	synctest.Test(t, func(t *testing.T) {
		var running, most atomic.Int32
		release := make(chan struct{})
		r := &outbox{
			stateDir: t.TempDir(), tokens: outboxTokens{}, log: quietLogger(),
			acts: outboxActs{provision: func(ctx context.Context, request workspace.Request) (workspace.Workspace, error) {
				if request.CheckoutSlot == nil {
					return workspace.Workspace{}, fmt.Errorf("the provision of %s was handed no checkout place to wait for", request.Issue)
				}
				done, err := request.CheckoutSlot(ctx)
				if err != nil {
					return workspace.Workspace{}, err
				}
				defer done()
				now := running.Add(1)
				defer running.Add(-1)
				for seen := most.Load(); now > seen && !most.CompareAndSwap(seen, now); seen = most.Load() {
				}
				<-release
				return workspace.Workspace{}, nil
			}},
			owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
			now: time.Now,
		}
		repo := ghrepo.MustParse("acme/widgets")
		var wg sync.WaitGroup
		for i := range provisionConcurrency + 1 {
			wg.Add(1)
			go func(key string) {
				defer wg.Done()
				if err := r.provisionIn(context.Background(), key, repo, "main", false); err != nil {
					t.Errorf("provision %s: %v", key, err)
				}
			}(fmt.Sprintf("WIDGETS-%d", i+1))
		}
		synctest.Wait()
		if got := running.Load(); got != provisionConcurrency {
			t.Errorf("%d checkouts run at once with %d asked for, want %d", got, provisionConcurrency+1, provisionConcurrency)
		}
		close(release)
		wg.Wait()
		if got := most.Load(); got != provisionConcurrency {
			t.Errorf("at most %d checkouts ran at once, want %d", got, provisionConcurrency)
		}
	})
}

// A provision waiting on its repository's store lock holds no checkout place: with one provision
// of a repository holding its store lock and provisionConcurrency more waiting on it, a provision of
// another repository still takes a place, checks out and finishes.
func TestAProvisionOfAnotherRepositoryIsNotBlockedByProvisionsWaitingOnOneStoreLock(t *testing.T) {
	t.Parallel()
	widgets, gadgets := ghrepo.MustParse("acme/widgets"), ghrepo.MustParse("acme/gadgets")
	var waiting atomic.Int32
	hold := make(chan struct{})
	r := &outbox{
		stateDir: t.TempDir(), tokens: outboxTokens{}, log: quietLogger(),
		acts: outboxActs{provision: func(ctx context.Context, request workspace.Request) (workspace.Workspace, error) {
			if request.StoreLock == nil || request.CheckoutSlot == nil {
				return workspace.Workspace{}, fmt.Errorf("the provision of %s was handed store lock %v and a checkout place %t, want both", request.Issue, request.StoreLock, request.CheckoutSlot != nil)
			}
			// The commands on the shared clone, under its store lock, which the first provision of
			// acme/widgets holds until the test lets it go.
			if request.Repo == widgets {
				waiting.Add(1)
			}
			request.StoreLock.Lock()
			if request.Repo == widgets {
				<-hold
			}
			request.StoreLock.Unlock()
			// The checkout, in a place.
			done, err := request.CheckoutSlot(ctx)
			if err != nil {
				return workspace.Workspace{}, err
			}
			done()
			return workspace.Workspace{}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		now: time.Now,
	}
	var wg sync.WaitGroup
	for i := range provisionConcurrency + 1 {
		wg.Add(1)
		go func(key string) {
			defer wg.Done()
			if err := r.provisionIn(context.Background(), key, widgets, "main", false); err != nil {
				t.Errorf("provision %s: %v", key, err)
			}
		}(fmt.Sprintf("WIDGETS-%d", i+1))
	}
	testwait.Eventually(t, "every provision of acme/widgets to come to its store lock", func() bool {
		return waiting.Load() == provisionConcurrency+1
	})
	other := make(chan error, 1)
	go func() { other <- r.provisionIn(context.Background(), "GADGETS-1", gadgets, "main", false) }()
	select {
	case err := <-other:
		if err != nil {
			t.Errorf("provision of acme/gadgets: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Errorf("a provision of acme/gadgets waited 10s behind %d provisions of acme/widgets (%d of them waiting on its store lock), want it to check out at once", provisionConcurrency+1, waiting.Load()-1)
	}
	close(hold)
	wg.Wait()
}

// Two launches of one issue that both found its workspace missing (ensureWorkspace) provision it
// once: provisions of one issue take turns, and the second finds the first's workspace there.
func TestTwoLaunchesThatFindOneWorkspaceMissingProvisionItOnce(t *testing.T) {
	t.Parallel()
	var provisions atomic.Int32
	proceed := make(chan struct{})
	stateDir := t.TempDir()
	repo := ghrepo.MustParse("acme/widgets")
	located, err := workspace.Location(stateDir, repo, "WIDGETS-7")
	if err != nil {
		t.Fatal(err)
	}
	r := &outbox{
		stateDir: stateDir, tokens: outboxTokens{}, log: quietLogger(),
		acts: outboxActs{
			provision: func(_ context.Context, request workspace.Request) (workspace.Workspace, error) {
				provisions.Add(1)
				<-proceed
				located, err := workspace.Location(request.StateDir, request.Repo, request.Issue)
				if err != nil {
					return workspace.Workspace{}, err
				}
				// The stand-in leaves the workspace's .jj, as a registration does, with no checkout
				// marker in it.
				return located, os.MkdirAll(filepath.Join(located.Dir, ".jj"), 0o700)
			},
			// The stand-in provision leaves the workspace there and checked out, so the second
			// launch's state read finds nothing to provision.
			unprovisioned: func(_ context.Context, working workspace.Workspace) (string, error) {
				if _, err := os.Stat(working.Dir); errors.Is(err, os.ErrNotExist) {
					return "missing", nil
				} else if err != nil {
					return "", err
				}
				return "", nil
			},
		},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		now: time.Now,
	}
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := r.provisionIn(context.Background(), "WIDGETS-7", repo, "main", true); err != nil {
				t.Errorf("provision of a missing workspace: %v", err)
			}
		}()
	}
	// The first provision leaves the workspace only once the second launch has taken its place in
	// the issue's turn (provisionLocks.issues, by the workspace's directory) or has begun a
	// provision of its own, so a launch that read the workspace's state outside its turn reads it
	// missing.
	testwait.Eventually(t, "the second launch to wait for WIDGETS-7's turn, or to provision it too", func() bool {
		r.provisions.issues.mu.Lock()
		defer r.provisions.issues.mu.Unlock()
		turn := r.provisions.issues.locks[located.Dir]
		return (turn != nil && turn.users == 2 && provisions.Load() == 1) || provisions.Load() == 2
	})
	close(proceed)
	wg.Wait()
	if got := provisions.Load(); got != 1 {
		t.Errorf("two launches provisioned the missing workspace %d times, want once", got)
	}
}

// A provision whose checkout failed leaves the issue's workspace directory registered with no files
// (workspace.Provision registers it, then checks it out). The next launch of a claim of the issue —
// the machine's relaunch after the charged failure, a resume, a retry — reads, under the issue's
// turn, that the checkout never finished and provisions again, which finishes it, rather than
// start the pane in an empty working copy. A launch that then finds the workspace whole provisions
// nothing.
func TestALaunchProvisionsAWorkspaceWhoseCheckoutFailed(t *testing.T) {
	t.Parallel()
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatalf("compose the shipped prompts: %v", err)
	}
	stateDir := t.TempDir()
	repo := ghrepo.MustParse("acme/widgets")
	located, err := workspace.Location(stateDir, repo, "S1-2")
	if err != nil {
		t.Fatal(err)
	}
	checkoutFailed := errors.New("command failed (exit 1): jj sparse reset: No space left on device")
	provisions, checkedOut := 0, false
	var turnTaken <-chan struct{}
	var r *outbox
	r = &outbox{
		stateDir: stateDir, tokens: outboxTokens{}, log: quietLogger(),
		supervisor: &supervisor{deps: supervise.Deps{Runtime: fake.NewRuntime(), RefreshGate: supervise.NewRefreshGate(0)}},
		acts: outboxActs{
			provision: func(_ context.Context, request workspace.Request) (workspace.Workspace, error) {
				provisions++
				// The registration makes the workspace's directory and its .jj, with no checkout marker
				// in it; the checkout writes its files.
				if err := os.MkdirAll(filepath.Join(located.Dir, ".jj"), 0o700); err != nil {
					return workspace.Workspace{}, err
				}
				if provisions == 1 {
					return workspace.Workspace{}, fmt.Errorf("check out workspace %s: %w", located.Dir, checkoutFailed)
				}
				checkedOut = true
				return located, nil
			},
			unprovisioned: func(_ context.Context, working workspace.Workspace) (string, error) {
				if working != located {
					t.Errorf("read the state of %#v, want the issue's workspace %#v", working, located)
				}
				turn, release := r.provisions.issues.take(located.Dir)
				turnTaken = lockBeside(turn, release)
				if !stillHeld(turnTaken) {
					t.Error("the launch read the workspace's state outside its issue's turn")
				}
				if !checkedOut {
					return "not checked out", nil
				}
				return "", nil
			},
		},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		now: time.Now,
	}
	// The issue's first provision, a new claim's, registers the workspace and fails to check it out.
	if err := r.provisionIn(context.Background(), "S1-2", repo, "main", false); !errors.Is(err, checkoutFailed) {
		t.Fatalf("the first provision = %v, want its checkout's failure", err)
	}
	s := specs{
		stateDir: t.TempDir(), project: "s1", prompts: composer, appOwners: noAppOwners,
		repository: func(context.Context, string) (launchRepository, error) {
			return launchRepository{Repo: repo, DefaultBranch: "main"}, nil
		},
		hostWorkspaces:  true,
		ensureWorkspace: r.ensureWorkspace,
	}
	token, err := claim.NewToken("s1", "S1-2", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	relaunched := supervise.Claim{Token: token, Issue: "S1-2", Tree: "S1-1", Role: claim.RoleImplementer, Session: "ses-1"}
	if _, err := s.SpawnSpec(context.Background(), relaunched); err != nil {
		t.Fatalf("SpawnSpec after the failed checkout: %v", err)
	}
	testwait.Receive(t, "the issue's turn after SpawnSpec finished the failed checkout", turnTaken)
	if provisions != 2 || !checkedOut {
		t.Fatalf("the launch after the failed checkout left %d provisions in all and the checkout finished=%t, want a second provision that finished it", provisions, checkedOut)
	}
	if _, err := s.SpawnSpec(context.Background(), relaunched); err != nil {
		t.Fatalf("SpawnSpec into the whole workspace: %v", err)
	}
	testwait.Receive(t, "the issue's turn after SpawnSpec into the whole workspace", turnTaken)
	if provisions != 2 {
		t.Errorf("a launch into the whole workspace provisioned it again (%d provisions in all), want none", provisions)
	}
}

// A provision stopped after its checkout ended and before it removed the workspace's checkout
// marker — a daemon killed there — leaves .jj/legion-checkout on a whole workspace. The next launch
// sends that workspace through workspace.Provision rather than start its pane beside the marker
// (unprovisioned), and the provision removes the marker and nothing else: the workspace keeps its
// creation record and a file a role wrote, and nothing resets it. So when an agent later clears the
// workspace's sparse patterns and leaves a file the tree does not hold, the launch after that finds
// a workspace that is not checked out and carries no marker, and its provision checks the tree out
// where the workspace stands, keeping the agent's file, rather than reset the workspace as one whose
// checkout never finished. Every provision is the real one, against a local bare remote standing in
// for GitHub (localGitHubRunner).
func TestALaunchSendsAWholeWorkspaceWithALeftoverCheckoutMarkerThroughProvision(t *testing.T) {
	t.Parallel()
	home, stateDir := t.TempDir(), t.TempDir()
	repo := ghrepo.MustParse("acme/widgets")
	run := newLocalGitHubRunner(t, home, repo, "tracked.txt", "tracked\n")
	provisions := 0
	r := &outbox{
		stateDir: stateDir, tokens: outboxTokens{}, log: quietLogger(),
		supervisor: &supervisor{deps: supervise.Deps{Runtime: fake.NewRuntime(), RefreshGate: supervise.NewRefreshGate(0)}},
		acts: outboxActs{
			provision: func(ctx context.Context, request workspace.Request) (workspace.Workspace, error) {
				provisions++
				return workspace.Provision(ctx, run, request)
			},
			unprovisioned: func(ctx context.Context, working workspace.Workspace) (string, error) {
				return workspace.Unprovisioned(ctx, run, working)
			},
		},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		now: time.Now,
	}
	ctx := context.Background()
	located, err := workspace.Location(stateDir, repo, "WIDGETS-7")
	if err != nil {
		t.Fatal(err)
	}
	jj := func(args ...string) string {
		t.Helper()
		return fixturegit.Isolated(t, home).Run(located.Dir, append([]string{"jj"}, args...)...)
	}
	marker := filepath.Join(located.Dir, ".jj", "legion-checkout")
	requireFile := func(when, path, want string) {
		t.Helper()
		if body, err := os.ReadFile(path); err != nil || string(body) != want {
			t.Errorf("%s, %s = %q, %v; want %q", when, path, body, err, want)
		}
	}
	requireWhole := func(when string) {
		t.Helper()
		if listed := jj("sparse", "list", "--ignore-working-copy", "-R", located.Dir); listed != "." {
			t.Errorf("%s, the workspace's sparse patterns are %q, want the whole tree (.)", when, listed)
		}
		requireFile(when, filepath.Join(located.Dir, "tracked.txt"), "tracked\n")
		if _, err := os.Lstat(marker); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s, %s lstat = %v, want ErrNotExist", when, marker, err)
		}
	}

	// The issue's first provision, a new claim's, checks the workspace out whole.
	if err := r.provisionIn(ctx, "WIDGETS-7", repo, "main", false); err != nil {
		t.Fatalf("the issue's first provision: %v", err)
	}
	requireWhole("after the issue's first provision")
	created, ok, err := workspace.Created(located.Dir)
	if err != nil || !ok {
		t.Fatalf("the first provision's creation record = %s, %t, %v; want one", created, ok, err)
	}
	// What a role wrote, and the marker a daemon killed between the checkout's end and the
	// marker's removal leaves.
	work := filepath.Join(located.Dir, "work.txt")
	const wantWork = "a role's work\n"
	if err := os.WriteFile(work, []byte(wantWork), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	if err := r.ensureWorkspace(ctx, "WIDGETS-7", repo, "main"); err != nil {
		t.Fatalf("the launch into the whole workspace that kept its marker: %v", err)
	}
	if provisions != 2 {
		t.Fatalf("the launch into the whole workspace that kept its marker left %d provisions in all, want a second that removes the marker", provisions)
	}
	requireWhole("after the launch into the whole workspace that kept its marker")
	requireFile("after the launch into the whole workspace that kept its marker", work, wantWork)
	if at, ok, err := workspace.Created(located.Dir); err != nil || !ok || !at.Equal(created) {
		t.Errorf("the creation record after the launch's provision = %s, %t, %v; want the first provision's %s, as no reset rewrote it", at, ok, err, created)
	}

	// An agent clears the workspace's sparse patterns and leaves a file the tree does not hold.
	jj("sparse", "set", "--clear", "-R", located.Dir)
	notes := filepath.Join(located.Dir, "notes.txt")
	const wantNotes = "agent notes\n"
	if err := os.WriteFile(notes, []byte(wantNotes), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := r.ensureWorkspace(ctx, "WIDGETS-7", repo, "main"); err != nil {
		t.Fatalf("the launch after the agent's sparse clear: %v", err)
	}
	if provisions != 3 {
		t.Fatalf("the launch after the agent's sparse clear left %d provisions in all, want a third that checks the workspace out", provisions)
	}
	requireWhole("after the launch that followed the agent's sparse clear")
	requireFile("after the launch that followed the agent's sparse clear", notes, wantNotes)
	requireFile("after the launch that followed the agent's sparse clear", work, wantWork)
	if at, ok, err := workspace.Created(located.Dir); err != nil || !ok || !at.Equal(created) {
		t.Errorf("the creation record after the agent's sparse clear and the next launch = %s, %t, %v; want the first provision's %s, as no reset rewrote it", at, ok, err, created)
	}
}

// localGitHubRunner is a workspace.Runner for a real workspace.Provision on the daemon's host that
// reaches a local bare remote wherever the provision names GitHub: the production runner
// (workspace.NewRunnerIn) under fixtureenv.Isolated of a home of the test's, so neither the
// provision's jj nor its git reads the configuration of the user who runs the tests, with the real
// git and jj each wrapped to add git's file transport to the https-only allow-list the runner sets,
// and the repository's GitHub URL in a command's argv (the shared clone's `jj git clone`) replaced
// by the remote's path, which the clone's origin then names.
type localGitHubRunner struct {
	workspace.Runner
	gitHub, remote string
}

func (r localGitHubRunner) Run(ctx context.Context, command workspace.Command) (workspace.Result, error) {
	actual := command
	actual.Argv = slices.Clone(command.Argv)
	for i, arg := range actual.Argv {
		if arg == r.gitHub {
			actual.Argv[i] = r.remote
		}
	}
	return r.Runner.Run(ctx, actual)
}

// newLocalGitHubRunner is a localGitHubRunner for repo under home, whose remote holds one commit on
// main, its default branch, adding file with body.
func newLocalGitHubRunner(t *testing.T, home string, repo ghrepo.Repository, file, body string) localGitHubRunner {
	t.Helper()
	root := t.TempDir()
	fixture := fixturegit.Isolated(t, home)
	remote, seed := filepath.Join(root, "remote.git"), filepath.Join(root, "seed")
	fixture.Run(root, fixturegit.InitBare(remote, "main")...)
	fixture.Run(root, fixturegit.InitWorkTree(seed, "main")...)
	if err := os.WriteFile(filepath.Join(seed, file), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	fixture.Run(seed, "git", "add", file)
	fixture.Run(seed, "git", "commit", "--quiet", "-m", "add "+file)
	fixture.Run(seed, "git", "push", "--quiet", remote, "main")
	tools := map[string]string{}
	for name, path := range map[string]string{"git": fixturegit.CompiledGit(t), "jj": fixturegit.CompiledJJ(t)} {
		wrapper := filepath.Join(root, name)
		script := "#!/bin/sh\n[ -z \"${GIT_ALLOW_PROTOCOL+set}\" ] || export GIT_ALLOW_PROTOCOL=\"$GIT_ALLOW_PROTOCOL:file\"\nexec '" + path + "' \"$@\"\n"
		if err := execfile.Write(wrapper, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		tools[name] = wrapper
	}
	return localGitHubRunner{
		Runner: workspace.NewRunnerIn(procgroup.NoReaper, fixtureenv.Isolated(home), workspace.CommandTimeout, tools),
		gitHub: workspace.GitHubURL(repo), remote: remote,
	}
}

// hostWorkspace makes issue's workspace under stateDir as a provision leaves it: a jj workspace of
// the repository's shared clone, checked out whole (workspace.CheckedOut). A launch under a runtime
// that leaves workspaces to the daemon's host (the fake runtime's default, as tmux) then finds it
// whole and provisions nothing (specs.ensureWorkspace), so a test about something else never
// reaches GitHub. The jj it runs reads none of the configuration of the user who runs the tests.
func hostWorkspace(t *testing.T, stateDir, repo, issue string) {
	t.Helper()
	located, err := workspace.Location(stateDir, ghrepo.MustParse(repo), issue)
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	jj := func(args ...string) {
		t.Helper()
		fixturegit.Isolated(t, home).Run(stateDir, append([]string{"jj"}, args...)...)
	}
	for _, dir := range []string{filepath.Dir(located.Clone), filepath.Dir(located.Dir)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(located.Clone, ".jj")); errors.Is(err, os.ErrNotExist) {
		jj(fixturegit.JJInit(located.Clone, false)[1:]...)
	} else if err != nil {
		t.Fatal(err)
	}
	jj("workspace", "add", "--name", filepath.Base(located.Dir), located.Dir, "-R", located.Clone)
}

// With no pane user the store lock of a repository's shared clone is also the clone's lock across
// processes (workspace.CloneLock, ownActs.CloneLockAcross), which a pane's shim holds while it adds
// a task's working copy to the clone: the daemon's provisions and removals of the repository wait
// for it. The holder here is a CloneLock of this process, which a flock excludes as another
// process's would; the store lock is seen waiting on it in the kernel's own list of locks, and is
// taken once it lets go. A kernel with no such list (gVisor's) cannot run the row: it skips there
// outside CI and fails under CI, before it takes any lock (testkernel.RequireFlockList).
func TestTheStoreLockOfACloneWaitsForTheClonesLockAcrossProcesses(t *testing.T) {
	t.Parallel()
	testkernel.RequireFlockList(t)
	clone := filepath.Join(t.TempDir(), "repos", "github.com", "acme", "widgets")
	if err := os.MkdirAll(filepath.Join(clone, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	shim := workspace.CloneLock(clone)
	shim.Lock()
	held := true
	defer func() {
		if held {
			shim.Unlock()
		}
	}()
	var locks provisionLocks
	store, release := locks.stores.take(clone, ownActs{}.CloneLockAcross)
	defer release()
	taken := make(chan struct{})
	go func() {
		store.Lock()
		close(taken)
	}()
	testwait.Eventually(t, "the store lock to wait on the clone's flock", func() bool {
		select {
		case <-taken:
			store.Unlock()
			t.Fatal("the store lock was taken while the clone's lock across processes was held")
		default:
		}
		return testwait.WaitsOnAFlock(t, os.Getpid())
	})
	shim.Unlock()
	held = false
	testwait.Receive(t, "the store lock once the clone's lock was let go", taken)
	store.Unlock()
}

// heldLockWait is how long stillHeld waits to see whether a Lock on a goroutine of its own returns
// while the holder is still inside its critical section.
const heldLockWait = 250 * time.Millisecond

// freeLockWait is how long takenFree waits for a Lock on a goroutine of its own to return when the
// lock is supposed to be free.
const freeLockWait = 10 * time.Second

// lockBeside takes lock on a goroutine of its own, unlocks it at once, releases the caller's entry
// through release, and closes the channel it returned. A test that runs inside a holder's critical
// section uses it to prove through Lock that the lock is held (stillHeld while inside, then
// testwait.Receive once the holder returns) or free (takenFree).
func lockBeside(lock sync.Locker, release func()) <-chan struct{} {
	taken := make(chan struct{})
	go func() {
		defer release()
		lock.Lock()
		lock.Unlock()
		close(taken)
	}()
	return taken
}

// stillHeld reports whether lockBeside's Lock has not returned within heldLockWait.
func stillHeld(taken <-chan struct{}) bool {
	return !closedWithin(taken, heldLockWait)
}

// takenFree reports whether lockBeside's Lock returned within freeLockWait.
func takenFree(taken <-chan struct{}) bool {
	return closedWithin(taken, freeLockWait)
}

// closedWithin reports whether taken closes within bound.
func closedWithin(taken <-chan struct{}, bound time.Duration) bool {
	timer := time.NewTimer(bound)
	defer timer.Stop()
	select {
	case <-taken:
		return true
	case <-timer.C:
		return false
	}
}
