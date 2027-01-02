package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testfifo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

type heldLock struct {
	mu   sync.Mutex
	held atomic.Bool
}

func (l *heldLock) Lock()   { l.mu.Lock(); l.held.Store(true) }
func (l *heldLock) Unlock() { l.held.Store(false); l.mu.Unlock() }

type lockReadingRunner struct {
	*recordingRunner
	lock *heldLock
	mu   sync.Mutex
	seen []string
}

func (r *lockReadingRunner) Run(ctx context.Context, command Command) (Result, error) {
	r.mu.Lock()
	r.seen = append(r.seen, fmt.Sprintf("%v %s", r.lock.held.Load(), strings.Join(command.Argv, " ")))
	r.mu.Unlock()
	return r.recordingRunner.Run(ctx, command)
}

func isCheckout(argv []string) bool {
	return len(argv) > 2 && argv[0] == "jj" && argv[1] == "sparse" && argv[2] == "reset"
}

func TestProvisionHoldsTheStoreLockForEverythingButTheCheckout(t *testing.T) {
	t.Parallel()
	lock := &heldLock{}
	run := &lockReadingRunner{recordingRunner: newLocalRunner(t), lock: lock}
	req := provisionRequest(t)
	req.StoreLock = lock
	for _, issue := range []string{"WIDGETS-42", "WIDGETS-43", "WIDGETS-42"} {
		req.Issue = issue
		if _, err := Provision(context.Background(), run, req); err != nil {
			t.Fatalf("Provision %s: %v", issue, err)
		}
		if lock.held.Load() || !lock.mu.TryLock() {
			t.Fatalf("Provision %s returned with the store lock held", issue)
		}
		lock.mu.Unlock()
	}
	adds, checkouts := 0, 0
	for _, line := range run.seen {
		held, argv, _ := strings.Cut(line, " ")
		words := strings.Fields(argv)
		checkout := isCheckout(words)
		if checkout {
			checkouts++
		}
		if commandWith(words, "jj", "workspace", "add") {
			adds++
			if !strings.Contains(argv, "--sparse-patterns empty") {
				t.Errorf("ran %q, want the workspace registered with no files (--sparse-patterns empty)", argv)
			}
		}
		if checkout == (held == "true") {
			t.Errorf("ran %q with the store lock held=%s; want it held for every command but the checkout", argv, held)
		}
	}
	if adds != 2 || checkouts != 2 {
		t.Errorf("ran jj workspace add %d times and the checkout %d, want each twice (the third provision found its workspace whole)", adds, checkouts)
	}
}

func TestProvisionFinishesACheckoutThatNeverRan(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	pushRemoteBranch(t, run.remote, "main", "kept.txt")
	req := provisionRequest(t)
	first, err := Provision(context.Background(), run, req)
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	runSetup(t, first.Dir, "jj", "sparse", "set", "--clear", "-R", first.Dir)
	if entries, _ := os.ReadDir(first.Dir); len(entries) > 2 {
		t.Fatalf("the emptied workspace still holds %d entries", len(entries))
	}
	if _, err := Provision(context.Background(), run, req); err != nil {
		t.Fatalf("Provision of the half-made workspace: %v", err)
	}
	if listed := strings.TrimSpace(runSetup(t, first.Dir, "jj", "sparse", "list", "-R", first.Dir)); listed != "." {
		t.Errorf("the workspace's sparse patterns are %q after the next provision, want the whole tree (.)", listed)
	}
	if _, err := os.Stat(filepath.Join(first.Dir, "kept.txt")); err != nil {
		t.Errorf("the workspace's files are not back: %v", err)
	}
}

type failingCheckoutRunner struct {
	*recordingRunner
	failed atomic.Bool
}

func (r *failingCheckoutRunner) Run(ctx context.Context, command Command) (Result, error) {
	if isCheckout(command.Argv) && r.failed.CompareAndSwap(false, true) {
		return Result{ExitCode: 1, Stderr: "Error: No space left on device (os error 28)"}, nil
	}
	return r.recordingRunner.Run(ctx, command)
}

func TestTheProvisionAfterAFailedCheckoutFinishesIt(t *testing.T) {
	t.Parallel()
	base := newLocalRunner(t)
	pushRemoteBranch(t, base.remote, "main", "kept.txt")
	run := &failingCheckoutRunner{recordingRunner: base}
	req := provisionRequest(t)
	if _, err := Provision(context.Background(), run, req); err == nil || !strings.Contains(err.Error(), "check out workspace") || !strings.Contains(err.Error(), "No space left on device") {
		t.Fatalf("Provision with a failing checkout = %v, want the checkout's failure", err)
	}
	working, err := Location(req.StateDir, req.Repo, req.Issue)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(working.Dir, "kept.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the workspace whose checkout failed holds the tree's files (%v), want none", err)
	}
	if whole, err := CheckedOut(context.Background(), run, working); err != nil || whole {
		t.Fatalf("CheckedOut of the workspace whose checkout failed = %t, %v; want false", whole, err)
	}
	if _, err := Provision(context.Background(), run, req); err != nil {
		t.Fatalf("Provision after the failed checkout: %v", err)
	}
	if whole, err := CheckedOut(context.Background(), run, working); err != nil || !whole {
		t.Errorf("CheckedOut after the next provision = %t, %v; want true", whole, err)
	}
	if _, err := os.Stat(filepath.Join(working.Dir, "kept.txt")); err != nil {
		t.Errorf("the workspace's files are not there after the next provision: %v", err)
	}
}

func TestCheckedOutNeverSnapshotsTheWorkingCopy(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	working, err := Provision(context.Background(), run, provisionRequest(t))
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if err := os.WriteFile(filepath.Join(working.Dir, "pane-edit.txt"), []byte("written by the pane\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	before := cloneSnapshots(t, working.Clone)
	if whole, err := CheckedOut(context.Background(), run, working); err != nil || !whole {
		t.Fatalf("CheckedOut of a provisioned workspace = %t, %v; want true", whole, err)
	}
	if after := cloneSnapshots(t, working.Clone); after != before {
		t.Errorf("CheckedOut snapshotted the working copy (%d snapshots, then %d)", before, after)
	}
}

func TestANarrowedWorkspaceIsCheckedOutAndKeepsItsPatterns(t *testing.T) {
	t.Parallel()
	base := newLocalRunner(t)
	pushRemoteBranch(t, base.remote, "main", "kept.txt")
	req := provisionRequest(t)
	working, err := Provision(context.Background(), base, req)
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	runSetup(t, working.Dir, "jj", "sparse", "set", "--clear", "--add", "docs", "-R", working.Dir)
	if whole, err := CheckedOut(context.Background(), base, working); err != nil || !whole {
		t.Fatalf("CheckedOut of a narrowed workspace = %t, %v; want true", whole, err)
	}
	if _, err := Provision(context.Background(), base, req); err != nil {
		t.Fatalf("Provision of the narrowed workspace: %v", err)
	}
	if listed := strings.TrimSpace(runSetup(t, working.Dir, "jj", "sparse", "list", "-R", working.Dir)); listed != "docs" {
		t.Errorf("the narrowed workspace's sparse patterns are %q after the next provision, want the agent's (docs)", listed)
	}
}

func TestProvisionAsksForItsTokenUnderTheStoreLock(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	lock := &heldLock{}
	var asked, heldWhenAsked bool
	req := provisionRequest(t)
	req.StoreLock = lock
	req.Source = FromGitHub(func() (string, error) {
		asked, heldWhenAsked = true, lock.held.Load()
		return "test-installation-token", nil
	}, req.StateDir)
	if _, err := Provision(context.Background(), run, req); err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if !asked || !heldWhenAsked {
		t.Errorf("the token was asked %t, under the store lock %t; want both", asked, heldWhenAsked)
	}
}

type placeReadingRunner struct {
	*recordingRunner
	lock  *heldLock
	place *atomic.Bool
	mu    sync.Mutex
	seen  []placeRead
}

type placeRead struct {
	argv         string
	store, place bool
}

func (r *placeReadingRunner) Run(ctx context.Context, command Command) (Result, error) {
	r.mu.Lock()
	r.seen = append(r.seen, placeRead{argv: strings.Join(command.Argv, " "), store: r.lock.held.Load(), place: r.place.Load()})
	r.mu.Unlock()
	return r.recordingRunner.Run(ctx, command)
}

func TestProvisionHoldsACheckoutPlaceAroundTheCheckoutAlone(t *testing.T) {
	t.Parallel()
	lock := &heldLock{}
	var place atomic.Bool
	places := 0
	run := &placeReadingRunner{recordingRunner: newLocalRunner(t), lock: lock, place: &place}
	req := provisionRequest(t)
	req.StoreLock = lock
	req.CheckoutSlot = func(context.Context) (func(), error) {
		if lock.held.Load() {
			t.Error("Provision waited for a checkout place holding the store lock")
		}
		if !place.CompareAndSwap(false, true) {
			t.Error("Provision took a second checkout place")
		}
		places++
		return func() { place.Store(false) }, nil
	}
	for _, issue := range []string{"WIDGETS-42", "WIDGETS-42"} {
		req.Issue = issue
		if _, err := Provision(context.Background(), run, req); err != nil {
			t.Fatalf("Provision %s: %v", issue, err)
		}
		if place.Load() {
			t.Fatalf("Provision %s returned holding its checkout place", issue)
		}
	}
	if places != 1 {
		t.Errorf("two provisions of one issue took %d checkout places, want one (the second found the workspace checked out)", places)
	}
	for _, read := range run.seen {
		checkout := isCheckout(strings.Fields(read.argv))
		if read.place != checkout || (checkout && read.store) {
			t.Errorf("ran %q holding the store lock=%t and a checkout place=%t; want the place for the checkout alone, without the lock", read.argv, read.store, read.place)
		}
	}

	req.Issue = "WIDGETS-43"
	req.CheckoutSlot = func(context.Context) (func(), error) { return nil, context.Canceled }
	if _, err := Provision(context.Background(), run, req); err == nil || !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "wait for a checkout's place") {
		t.Fatalf("Provision whose wait for a place ended = %v, want the wait's end named", err)
	}
	if lock.held.Load() {
		t.Fatal("Provision whose wait for a place ended returned with the store lock held")
	}
	working, err := Location(req.StateDir, req.Repo, req.Issue)
	if err != nil {
		t.Fatal(err)
	}
	if whole, err := CheckedOut(context.Background(), run, working); err != nil || whole {
		t.Fatalf("CheckedOut of the workspace that never had a place = %t, %v; want false", whole, err)
	}
	req.CheckoutSlot = nil
	if _, err := Provision(context.Background(), run, req); err != nil {
		t.Fatalf("Provision after the wait for a place ended: %v", err)
	}
	if whole, err := CheckedOut(context.Background(), run, working); err != nil || !whole {
		t.Errorf("CheckedOut after the next provision = %t, %v; want true", whole, err)
	}
}

type unlockWatch struct {
	heldLock
	onUnlock func()
}

func (l *unlockWatch) Unlock() { l.onUnlock(); l.heldLock.Unlock() }

func TestRemoveLetsTheStoreLockGoBeforeItDeletesTheWorkspace(t *testing.T) {
	t.Parallel()
	base := newLocalRunner(t)
	working, err := Provision(context.Background(), base, provisionRequest(t))
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	lock := &unlockWatch{}
	var asideAtUnlock []bool
	lock.onUnlock = func() {
		_, err := os.Stat(removingPath(working.Dir))
		asideAtUnlock = append(asideAtUnlock, err == nil)
	}
	run := &lockReadingRunner{recordingRunner: base, lock: &lock.heldLock}
	if err := Remove(context.Background(), run, working, lock); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if len(asideAtUnlock) != 1 || !asideAtUnlock[0] {
		t.Errorf("Remove let the store lock go %d times, the aside directory there each time: %v; want once, before the delete", len(asideAtUnlock), asideAtUnlock)
	}
	if len(run.seen) == 0 {
		t.Fatal("Remove ran no command on the shared clone")
	}
	for _, line := range run.seen {
		if held, argv, _ := strings.Cut(line, " "); held != "true" {
			t.Errorf("Remove ran %q with the store lock let go", argv)
		}
	}
	for _, dir := range []string{working.Dir, removingPath(working.Dir)} {
		if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s is still there after Remove: %v", dir, err)
		}
	}
	if lock.held.Load() || !lock.mu.TryLock() {
		t.Fatal("Remove returned with the store lock held")
	}
	lock.mu.Unlock()
}

type lockWatch struct {
	heldLock
	onLock, onUnlock func()
}

func (l *lockWatch) Lock()   { l.onLock(); l.heldLock.Lock() }
func (l *lockWatch) Unlock() { l.onUnlock(); l.heldLock.Unlock() }

func TestProvisionDeletesWhatIsRenamedAsideWithTheStoreLockLetGo(t *testing.T) {
	t.Parallel()
	type watched struct {
		working          Workspace
		atLock, atUnlock []bool
		steps            []string
	}
	provision := func(t *testing.T, base *recordingRunner, req Request) watched {
		t.Helper()
		location, err := Location(req.StateDir, req.Repo, req.Issue)
		if err != nil {
			t.Fatal(err)
		}
		aside := removingPath(location.Dir)
		there := func() bool {
			_, err := os.Lstat(aside)
			return err == nil
		}
		var w watched
		lock := &lockWatch{
			onLock:   func() { w.atLock = append(w.atLock, there()) },
			onUnlock: func() { w.atUnlock = append(w.atUnlock, there()) },
		}
		run := &lockReadingRunner{recordingRunner: base, lock: &lock.heldLock}
		req.StoreLock = lock
		req.Steps = NewSteps(newTestClock(), func(line string) { w.steps = append(w.steps, line) })
		w.working, err = Provision(context.Background(), run, req)
		if err != nil {
			t.Fatalf("Provision: %v", err)
		}
		for _, line := range run.seen {
			held, argv, _ := strings.Cut(line, " ")
			if isCheckout(strings.Fields(argv)) == (held == "true") {
				t.Errorf("ran %q with the store lock held=%s; want it held for every command but the checkout", argv, held)
			}
		}
		if _, err := os.Lstat(aside); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("after Provision, %s lstat = %v, want ErrNotExist", aside, err)
		}
		if lock.held.Load() || !lock.mu.TryLock() {
			t.Fatal("Provision returned with the store lock held")
		}
		lock.mu.Unlock()
		return w
	}

	t.Run("a workspace-reset's", func(t *testing.T) {
		t.Parallel()
		base := newLocalRunner(t)
		pushTreeFiles(t, base.remote, "main", markedCheckoutTree)
		req := provisionRequest(t)
		cutShortCheckout(t, base, req)
		w := provision(t, base, req)
		if !slices.Equal(w.atLock, []bool{false}) || !slices.Equal(w.atUnlock, []bool{true}) {
			t.Errorf("the directory renamed aside was there %v as the provision asked for the store lock and %v as it let it go; want [false], then [true]: renamed under the lock and deleted once it was let go", w.atLock, w.atUnlock)
		}
		want := []string{"checkout-check", "workspace-reset", "workspace-registration", "configuration", "workspace-delete"}
		if names := stepNames(w.steps); len(names) < len(want) || !slices.Equal(names[len(names)-len(want):], want) {
			t.Errorf("the provision logged the steps %q, want %q last, the checkout after them", names, want)
		}
		requireWholeTree(t, w.working, markedCheckoutTree)
	})

	for _, stale := range []struct {
		name  string
		leave func(t *testing.T, aside, outside string)
	}{
		{"a directory a stopped removal left", func(t *testing.T, aside, _ string) {
			if err := os.MkdirAll(filepath.Join(aside, ".jj"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(aside, "half.txt"), []byte("first half\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		{"a link to a directory outside", func(t *testing.T, aside, outside string) {
			if err := os.Symlink(outside, aside); err != nil {
				t.Fatal(err)
			}
		}},
		{"a link to nothing", func(t *testing.T, aside, outside string) {
			if err := os.Symlink(filepath.Join(outside, "gone"), aside); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run("a stale one, "+stale.name, func(t *testing.T) {
			t.Parallel()
			base := newLocalRunner(t)
			pushTreeFiles(t, base.remote, "main", markedCheckoutTree)
			req := provisionRequest(t)
			location, err := Location(req.StateDir, req.Repo, req.Issue)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(location.Dir), 0o700); err != nil {
				t.Fatal(err)
			}
			outside := t.TempDir()
			precious := filepath.Join(outside, "precious.txt")
			if err := os.WriteFile(precious, []byte("keep\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			stale.leave(t, removingPath(location.Dir), outside)
			w := provision(t, base, req)
			if !slices.Equal(w.atLock, []bool{false}) || !slices.Equal(w.atUnlock, []bool{false}) {
				t.Errorf("the stale %s was there %v as the provision asked for the store lock and %v as it let it go; want [false] both times: deleted before the lock", removingPath(location.Dir), w.atLock, w.atUnlock)
			}
			if names := stepNames(w.steps); len(names) < 2 || !slices.Equal(names[:2], []string{"inputs", "workspace-delete"}) || slices.Contains(names[2:], "workspace-delete") {
				t.Errorf("the provision logged the steps %q, want workspace-delete once, right after inputs", names)
			}
			requireWholeTree(t, w.working, markedCheckoutTree)
			if body, err := os.ReadFile(precious); err != nil || string(body) != "keep\n" {
				t.Errorf("after Provision, %s = %q, %v; want it kept", precious, body, err)
			}
		})
	}
}

//nolint:paralleltest // the fifo watch reads what every thread of this process is asleep in (testfifo.WatchBeside), so another test's open could read as this removal's.
func TestRemoveAsideAnswersAParentSwappedForAFifo(t *testing.T) {
	testfifo.RequireWatch(t)
	run := newLocalRunner(t)
	working, err := Provision(context.Background(), run, provisionRequest(t))
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	parent := filepath.Dir(working.Dir)
	swapped := make(chan struct{})
	var once sync.Once
	var swapErr error
	lock := &unlockWatch{onUnlock: func() {
		once.Do(func() {
			defer close(swapped)
			if err := os.Rename(parent, parent+".moved"); err != nil {
				swapErr = err
				return
			}
			swapErr = syscall.Mkfifo(parent, 0o644)
		})
	}}
	done := make(chan error, 1)
	go func() { done <- Remove(context.Background(), run, working, lock) }()
	stopWatch := testfifo.WatchBeside(swapped, parent)
	defer func() { _, _ = stopWatch() }()
	err = testwait.Receive(t, "Remove with its workspace's parent "+parent+" swapped for a fifo", done)
	if opened, watchErr := stopWatch(); watchErr != nil {
		t.Fatalf("cannot tell whether Remove waits in a plain open of %s: %v", parent, watchErr)
	} else if opened != "" {
		t.Fatalf("Remove opened %s, its workspace's parent swapped for a fifo, plainly and waited there for a writer: a workspace parent swapped for a fifo blocks the aside's removal", opened)
	}
	if swapErr != nil {
		t.Fatalf("swap %s for a fifo as the store lock was let go: %v", parent, swapErr)
	}
	if !errors.Is(err, syscall.ENOTDIR) || !strings.Contains(err.Error(), "remove workspace directory") {
		t.Fatalf("Remove with its workspace's parent swapped for a fifo answered %v, want the aside's removal refused with ENOTDIR", err)
	}
	if info, err := os.Lstat(parent); err != nil || info.Mode()&os.ModeNamedPipe == 0 {
		t.Fatalf("the fifo %s is no longer there as it was (%v, %v)", parent, info, err)
	}
}

type sharedStoreLock struct {
	mu     sync.Mutex
	holder atomic.Pointer[string]
}

type issueLock struct {
	shared *sharedStoreLock
	issue  string
}

func (l *issueLock) Lock()   { l.shared.mu.Lock(); l.shared.holder.Store(&l.issue) }
func (l *issueLock) Unlock() { l.shared.holder.Store(nil); l.shared.mu.Unlock() }

type overlapRunner struct {
	*recordingRunner
	lock                         *sharedStoreLock
	issueOf                      map[string]string
	returned                     chan string
	giveUpAt                     time.Time
	checkouts, store, worstStore atomic.Int32
	overlapped                   chan struct{}
	once                         sync.Once
}

func (r *overlapRunner) Run(ctx context.Context, command Command) (Result, error) {
	if !isCheckout(command.Argv) {
		now := r.store.Add(1)
		defer r.store.Add(-1)
		for worst := r.worstStore.Load(); now > worst && !r.worstStore.CompareAndSwap(worst, now); worst = r.worstStore.Load() {
		}
		return r.recordingRunner.Run(ctx, command)
	}
	issue, ok := r.issueOf[command.Dir]
	if !ok {
		return Result{}, fmt.Errorf("a checkout ran in %s, which is no workspace of this row's issues, so the runner cannot read whose store lock is held", command.Dir)
	}
	if holder := r.lock.holder.Load(); holder != nil && *holder == issue {
		return Result{}, fmt.Errorf("%s's checkout started with its own provision holding the store lock, which the other provision needs before its checkout, so the checkouts can never overlap", issue)
	}
	if r.checkouts.Add(1) == 2 {
		r.once.Do(func() { close(r.overlapped) })
	}
	giveUp := time.NewTimer(time.Until(r.giveUpAt))
	defer giveUp.Stop()
	select {
	case <-r.overlapped:
	case other := <-r.returned:
		select {
		case <-r.overlapped:
		default:
			return Result{}, fmt.Errorf("%s's provision returned while %s's checkout waited for another to start beside it", other, issue)
		}
	case <-giveUp.C:
		return Result{}, fmt.Errorf("the checkouts never overlapped: no other issue's checkout started beside %s's before its hold ended at %s", issue, r.giveUpAt.Format(time.RFC3339Nano))
	}
	return r.recordingRunner.Run(ctx, command)
}

func TestTwoIssuesProvisionedAtOnceOverlapOnlyInTheirCheckouts(t *testing.T) {
	t.Parallel()
	lock := &sharedStoreLock{}
	base := newLocalRunner(t)
	req := provisionRequest(t)
	req.Issue = "WIDGETS-41"
	req.StoreLock = &issueLock{shared: lock, issue: req.Issue}
	if _, err := Provision(context.Background(), base, req); err != nil {
		t.Fatalf("Provision of the first issue: %v", err)
	}
	issues := []string{"WIDGETS-42", "WIDGETS-43"}
	run := &overlapRunner{
		recordingRunner: base, lock: lock, issueOf: map[string]string{}, returned: make(chan string, len(issues)),
		giveUpAt: time.Now().Add(testwait.Remaining(t)), overlapped: make(chan struct{}),
	}
	for _, issue := range issues {
		working, err := Location(req.StateDir, req.Repo, issue)
		if err != nil {
			t.Fatal(err)
		}
		run.issueOf[working.Dir] = issue
	}

	var wg sync.WaitGroup
	results := make(map[string]Workspace)
	failures := make(map[string]error)
	var resultsMu sync.Mutex
	for _, issue := range issues {
		wg.Add(1)
		go func(issue string) {
			defer wg.Done()
			defer func() { run.returned <- issue }()
			mine := req
			mine.Issue = issue
			mine.StoreLock = &issueLock{shared: lock, issue: issue}
			working, err := Provision(context.Background(), run, mine)
			resultsMu.Lock()
			defer resultsMu.Unlock()
			if err != nil {
				failures[issue] = err
				return
			}
			results[issue] = working
		}(issue)
	}
	testwait.Returns(t, "the two concurrent Provisions to return", wg.Wait, testwait.Span(testwait.DefaultSpan+15*time.Second))
	for _, issue := range issues {
		if err := failures[issue]; err != nil {
			t.Errorf("Provision %s: %v", issue, err)
		}
	}
	if worst := run.worstStore.Load(); worst != 1 {
		t.Errorf("%d of the clone's commands ran at once, want one at a time", worst)
	}
	listed := runSetup(t, req.StateDir, "jj", "workspace", "list", "--ignore-working-copy", "-R", results["WIDGETS-42"].Clone)
	for issue, working := range results {
		if !strings.Contains(listed, strings.ToLower(issue)+":") {
			t.Errorf("the clone's workspaces %q do not list %s", listed, issue)
		}
		if bookmark := commitOf(t, working.Clone, "present("+jjString(working.Bookmark)+")"); bookmark != "" {
			t.Errorf("%s's bookmark is on %s, want no bookmark while origin has no issue branch", issue, bookmark)
		}
		runSetup(t, working.Dir, "jj", "status", "-R", working.Dir)
	}
}

func TestAHostProvisionFetchesOnlyTheBranchesItNeeds(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	req := provisionRequest(t)
	req.Issue = "WIDGETS-41"
	first, err := Provision(context.Background(), run, req)
	if err != nil {
		t.Fatalf("Provision of the first issue: %v", err)
	}
	own := pushRemoteBranch(t, run.remote, "legion/WIDGETS-42", "own.txt")
	pushRemoteBranch(t, run.remote, "legion/WIDGETS-99", "other.txt")
	before := len(run.Calls())
	req.Issue = "WIDGETS-42"
	working, err := Provision(context.Background(), run, req)
	if err != nil {
		t.Fatalf("Provision of WIDGETS-42: %v", err)
	}
	var fetch Command
	for _, call := range run.Calls()[before:] {
		if commandWith(call.Argv, "jj", "git", "fetch") {
			fetch = call
		}
	}
	for _, branch := range []string{"main", "legion/WIDGETS-42"} {
		if !slices.Contains(fetch.Argv, "exact:"+jjString(branch)) {
			t.Errorf("the fetch %q does not name %s exactly", fetch.Argv, branch)
		}
	}
	if parent := commitOf(t, working.Dir, "@-"); parent != own {
		t.Errorf("WIDGETS-42's workspace starts at %s, want its own branch's %s", parent, own)
	}
	if listed := runSetup(t, first.Clone, "jj", "bookmark", "list", "--all-remotes", "--ignore-working-copy", "-R", first.Clone); strings.Contains(listed, "WIDGETS-99") {
		t.Errorf("the fetch brought another issue's branch: %q", listed)
	}
}

func TestCheckedOutCloneRootDirectoriesAreRefused(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	req := provisionRequest(t)
	working, err := Provision(context.Background(), run, req)
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	beside := req
	beside.Repo = ghrepo.MustParse("acme/gadgets")
	beside.Issue = "GADGETS-7"
	otherRun := fetchesAtLocalRemote{recordingRunner: run, urls: []string{GitHubURL(beside.Repo)}}
	other, err := Provision(context.Background(), otherRun, beside)
	if err != nil {
		t.Fatalf("Provision of the second repository: %v", err)
	}
	if root := filepath.Dir(filepath.Dir(working.Clone)); root != CloneRoot(req.StateDir) || filepath.Dir(filepath.Dir(other.Clone)) != root {
		t.Fatalf("the two clones %s and %s do not share the clone root %s", working.Clone, other.Clone, CloneRoot(req.StateDir))
	}
	for _, refused := range []struct {
		what string
		ws   Workspace
	}{
		{"the shared clone itself", Workspace{Dir: working.Clone, Clone: working.Clone, Bookmark: working.Bookmark, Repo: working.Repo}},
		{"another repository's clone under the same clone root", Workspace{Dir: other.Clone, Clone: working.Clone, Bookmark: working.Bookmark, Repo: working.Repo}},
	} {
		t.Run(refused.what, func(t *testing.T) {
			before := len(run.Calls())
			whole, err := CheckedOut(context.Background(), run, refused.ws)
			if err == nil || whole {
				t.Fatalf("CheckedOut of %s = %t, %v; want false and a refusal", refused.ws.Dir, whole, err)
			}
			if !strings.Contains(err.Error(), refused.ws.Dir) {
				t.Errorf("the refusal %q does not name %s", err, refused.ws.Dir)
			}
			if !strings.Contains(err.Error(), "CheckedOut cannot answer for") {
				t.Errorf("the refusal is %q, want CheckedOut's own refusal to answer for a clone", err)
			}
			if ran := run.Calls()[before:]; len(ran) != 0 {
				t.Errorf("the refusal ran %d command(s), the first %q; want none", len(ran), ran[0].Argv)
			}
		})
	}
	t.Run("the issue's own workspace", func(t *testing.T) {
		if whole, err := CheckedOut(context.Background(), run, working); err != nil || !whole {
			t.Fatalf("CheckedOut of the provisioned workspace %s = %t, %v; want true", working.Dir, whole, err)
		}
	})
}
