package workspace

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func provisionShared(t *testing.T, run Runner, req Request) Workspace {
	t.Helper()
	issue, err := Provision(t.Context(), run, req)
	if err != nil {
		t.Fatalf("provision the issue's shared copy: %v", err)
	}
	return issue
}

func checkoutFrom(t *testing.T, run *recordingRunner, issue Workspace, target Checkout) (Copy, error) {
	t.Helper()
	origin := ReviewOrigin{URL: run.remote, credential: func() (remote, error) { return remote{}, nil }}
	return PrepareCheckout(t.Context(), run, issue, origin, CloneLock(issue.Clone), target, func(line string) { t.Logf("checkout logged: %s", line) })
}

func TestSessionCheckoutPinsACommitInEitherFormat(t *testing.T) {
	t.Parallel()
	for _, format := range objectFormats {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			origin := newFormatOrigin(t, format)
			pinned := origin.head
			tip := origin.commit("later.txt", "the remote tip\n")
			req := provisionRequest(t)
			req.Source = ForIssuePod(staticToken(testInstallationToken), t.TempDir(), "", "", newTestClock(), 0, procgroup.NoReaper, req.Log)
			run := origin.runner()
			issue := provisionShared(t, run, req)

			shared, err := checkoutFrom(t, run, issue, Checkout{Ref: "main", RequestID: "shared"})
			if err != nil {
				t.Fatalf("a %s shared checkout of main: %v", format, err)
			}
			if shared.Head != tip {
				t.Errorf("the %s shared checkout pinned %s, want main's tip %s", format, shared.Head, tip)
			}
			keyed, err := checkoutFrom(t, run, issue, Checkout{Ref: "main", Commit: pinned, CopyKey: "review", RequestID: "keyed"})
			if err != nil {
				t.Fatalf("a %s keyed checkout of %s: %v", format, pinned, err)
			}
			if keyed.Head != pinned {
				t.Errorf("the %s keyed checkout pinned %s, want %s", format, keyed.Head, pinned)
			}
			if got := strings.TrimSpace(runSetup(t, keyed.Clone, "git", "rev-parse", keyed.TargetRef)); got != pinned {
				t.Errorf("%s in the %s clone = %s, want %s", keyed.TargetRef, format, got, pinned)
			}
			if _, err := os.Stat(filepath.Join(keyed.Dir, "later.txt")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the %s keyed copy holds a file of a later commit: %v", format, err)
			}
		})
	}
}

func TestAKeyedCopyIsATaskCopyOfTheIssue(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	issue := provisionShared(t, run, provisionRequest(t))
	keyed, err := checkoutFrom(t, run, issue, Checkout{Ref: "main", CopyKey: "Review:1", RequestID: "keyed"})
	if err != nil {
		t.Fatal(err)
	}
	copies, err := TaskCopies(issue)
	if err != nil {
		t.Fatal(err)
	}
	if len(copies) != 1 || copies[0].Dir != keyed.Dir {
		t.Fatalf("the issue's task copies are %+v, want the keyed copy %s alone", copies, keyed.Dir)
	}
	if located, err := KeyedCopy(issue, "Review:1"); err != nil || located != copies[0] {
		t.Errorf("KeyedCopy = %+v, %v; want the task copy %+v", located, err, copies[0])
	}
}

func TestRemoveIssueRemovesKeyedCopies(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	issue := provisionShared(t, run, provisionRequest(t))
	shared, err := checkoutFrom(t, run, issue, Checkout{Ref: "main", RequestID: "shared"})
	if err != nil {
		t.Fatal(err)
	}
	keyed, err := checkoutFrom(t, run, issue, Checkout{Ref: "main", CopyKey: "test", RequestID: "keyed"})
	if err != nil {
		t.Fatal(err)
	}
	if shared.Dir == keyed.Dir {
		t.Fatal("fixture did not make a separate copy")
	}
	if err := os.WriteFile(filepath.Join(keyed.Dir, "local-work.txt"), []byte("not pushed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	name := filepath.Base(keyed.Dir)
	if registered, err := workspaceRegistered(t.Context(), run, keyed.Clone, name); err != nil || !registered {
		t.Fatalf("the test copy was not registered before removal: %t, %v", registered, err)
	}
	if err := RemoveIssue(t.Context(), run, shared.Workspace, CloneLock(shared.Clone)); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{shared.Dir, keyed.Dir, filepath.Join(keyed.Clone, ".git", "worktrees", filepath.Base(keyed.Dir))} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("issue removal left %s behind: %v", path, err)
		}
	}
	if registered, err := workspaceRegistered(t.Context(), run, keyed.Clone, name); err != nil || registered {
		t.Fatalf("issue removal left the Jujutsu registration: %t, %v", registered, err)
	}
}

func TestAKeyedCopyRecoversAnInterruptedCheckout(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	issue := provisionShared(t, run, provisionRequest(t))
	target := Checkout{Ref: "main", CopyKey: "review", RequestID: "interrupted"}
	copy, err := checkoutFrom(t, run, issue, target)
	if err != nil {
		t.Fatal(err)
	}
	bookmark := commitOf(t, copy.Clone, "present("+jjString(issue.Bookmark)+")")
	runSetup(t, copy.Dir, "jj", "sparse", "set", "--clear")
	if err := writeCheckoutMarker(copy.Dir); err != nil {
		t.Fatal(err)
	}
	if whole, err := CheckedOut(t.Context(), run, copy.Workspace); err != nil || whole {
		t.Fatalf("control: the copy still reads as checked out (%t, %v), so the case proves nothing", whole, err)
	}
	again, err := checkoutFrom(t, run, issue, target)
	if err != nil {
		t.Fatalf("provision of a keyed copy left mid-checkout: %v", err)
	}
	if whole, err := CheckedOut(t.Context(), run, again.Workspace); err != nil || !whole || again.Dir != copy.Dir || again.Head != copy.Head {
		t.Fatalf("the recovered copy %s at %s is checked out %t (%v); want %s at %s", again.Dir, again.Head, whole, err, copy.Dir, copy.Head)
	}
	if marked, err := HasCheckoutMarker(again.Dir); err != nil || marked {
		t.Errorf("the recovered copy kept its checkout marker: %t, %v", marked, err)
	}
	if got := commitOf(t, copy.Clone, "present("+jjString(issue.Bookmark)+")"); got != bookmark {
		t.Errorf("recovering the keyed copy moved the issue's bookmark from %q to %q", bookmark, got)
	}
}

func TestACheckoutFetchSendsOnlyWhatTheCloneLacks(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	scratch := t.TempDir()
	runSetup(t, scratch, "git", "clone", "--quiet", run.remote, "history")
	history := filepath.Join(scratch, "history")
	for i := range 60 {
		name := fmt.Sprintf("history-%02d.txt", i)
		if err := os.WriteFile(filepath.Join(history, name), []byte(name+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runSetup(t, history, "git", "add", name)
		runSetup(t, history, "git", "commit", "--quiet", "-m", name)
	}
	runSetup(t, history, "git", "push", "--quiet", "origin", "HEAD:main")
	issue := provisionShared(t, run, provisionRequest(t))
	shared, err := checkoutFrom(t, run, issue, Checkout{Ref: "main", RequestID: "first"})
	if err != nil {
		t.Fatal(err)
	}
	objects := func() int {
		t.Helper()
		total := 0
		for _, line := range strings.Split(runSetup(t, shared.Clone, "git", "count-objects", "-v"), "\n") {
			for _, field := range []string{"count: ", "in-pack: "} {
				if value, ok := strings.CutPrefix(line, field); ok {
					n, err := strconv.Atoi(strings.TrimSpace(value))
					if err != nil {
						t.Fatal(err)
					}
					total += n
				}
			}
		}
		return total
	}
	before := objects()
	tip := pushRemoteBranch(t, run.remote, "main", "later.txt")
	next, err := checkoutFrom(t, run, issue, Checkout{Ref: "main", RequestID: "behind"})
	if err != nil {
		t.Fatal(err)
	}
	if next.Head != tip {
		t.Fatalf("the checkout pinned %s, want main's new tip %s", next.Head, tip)
	}
	if added := objects() - before; added > 10 {
		t.Errorf("a clone one commit behind took %d objects for one new commit, want only the commit, its tree and its file", added)
	}
}

func TestACheckoutOfARefTheRemoteLacksIsAMismatch(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	issue := provisionShared(t, run, provisionRequest(t))
	if _, err := checkoutFrom(t, run, issue, Checkout{Ref: "refs/heads/absent", RequestID: "absent"}); !errors.Is(err, runtime.ErrCheckoutMismatch) {
		t.Fatalf("a checkout of a ref the remote lacks = %v, want checkout_mismatch", err)
	}
	if _, err := checkoutFrom(t, run, issue, Checkout{Ref: "main", RequestID: "present"}); err != nil {
		t.Fatalf("a checkout of the remote's main = %v, want it pinned", err)
	}
}

func TestTesterAndReviewerStartDuringImplementerTurn(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	implementer := provisionShared(t, run, provisionRequest(t))
	reviewed := commitOf(t, implementer.Clone, "main@origin")
	tip := pushRemoteBranch(t, run.remote, "main", "tested.txt")
	draft := filepath.Join(implementer.Dir, "draft.txt")
	if err := os.WriteFile(draft, []byte("the implementer's turn\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	parent := commitOf(t, implementer.Dir, "@-")
	targets := []Checkout{
		{Ref: "main", Commit: reviewed, RequestID: "reviewer"},
		{Ref: "main", RequestID: "tester"},
	}
	copies := make([]Copy, len(targets))
	errs := make([]error, len(targets))
	var wg sync.WaitGroup
	for i, target := range targets {
		wg.Go(func() { copies[i], errs[i] = checkoutFrom(t, run, implementer, target) })
	}
	wg.Wait()
	for i, target := range targets {
		if errs[i] != nil || copies[i].Dir != implementer.Dir {
			t.Fatalf("%s in the shared copy: %s, %v", target.RequestID, copies[i].Dir, errs[i])
		}
	}
	if copies[0].Head != reviewed || copies[1].Head != tip {
		t.Errorf("pinned %s and %s, want the reviewer's %s and the tester's %s", copies[0].Head, copies[1].Head, reviewed, tip)
	}
	if body, err := os.ReadFile(draft); err != nil || string(body) != "the implementer's turn\n" {
		t.Errorf("the implementer's file after both starts = %q, %v", body, err)
	}
	if got := commitOf(t, implementer.Dir, "@-"); got != parent {
		t.Errorf("the shared checkout moved from %s to %s", parent, got)
	}
}

func TestSessionsInOneCopyRunTogether(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	shared := provisionShared(t, run, provisionRequest(t))
	reviewed := commitOf(t, shared.Clone, "main@origin")
	pushRemoteBranch(t, run.remote, "main", "later.txt")
	targets := []Checkout{
		{Ref: "main", Commit: reviewed, CopyKey: "review", RequestID: "first"},
		{Ref: "main", Commit: reviewed, CopyKey: "review", RequestID: "second"},
	}
	copies := make([]Copy, len(targets))
	errs := make([]error, len(targets))
	var wg sync.WaitGroup
	for i, target := range targets {
		wg.Go(func() { copies[i], errs[i] = checkoutFrom(t, run, shared, target) })
	}
	wg.Wait()
	for i, target := range targets {
		if errs[i] != nil || copies[i].Head != reviewed {
			t.Fatalf("%s in the keyed copy: %s, %v; want %s", target.RequestID, copies[i].Head, errs[i], reviewed)
		}
	}
	if copies[0].Dir != copies[1].Dir || copies[0].Dir == shared.Dir {
		t.Fatalf("the two sessions run in %s and %s, want one keyed copy apart from %s", copies[0].Dir, copies[1].Dir, shared.Dir)
	}
	if whole, err := CheckedOut(t.Context(), run, copies[0].Workspace); err != nil || !whole {
		t.Errorf("the keyed copy is checked out %t, %v", whole, err)
	}
	if got := commitOf(t, copies[0].Dir, "@-"); got != reviewed {
		t.Errorf("the keyed copy stands at %s, want %s", got, reviewed)
	}
}

func TestAPinnedCopyNamesItsHeadAndGitAndItsBaseOnlyWhenNamed(t *testing.T) {
	t.Parallel()
	const head, base = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	for _, tc := range []struct {
		name string
		copy Copy
		git  string
		want [][2]string
	}{
		{"no target", Copy{Head: head}, "/usr/bin/git", nil},
		{"no review Git", Copy{TargetRef: "refs/legion/target/r", Head: head}, "", [][2]string{{CheckoutTargetEnv, "refs/legion/target/r"}}},
		{"a head alone", Copy{TargetRef: "refs/legion/target/r", Head: head}, "/usr/bin/git",
			[][2]string{{CheckoutTargetEnv, "refs/legion/target/r"}, {ReviewHeadEnv, head}, {ReviewGitExecEnv, "/usr/bin/git"}}},
		{"a head and a base", Copy{TargetRef: "refs/legion/target/r", Head: head, Base: base}, "/usr/bin/git",
			[][2]string{{CheckoutTargetEnv, "refs/legion/target/r"}, {ReviewHeadEnv, head}, {ReviewBaseEnv, base}, {ReviewGitExecEnv, "/usr/bin/git"}}},
	} {
		if got := tc.copy.Variables(tc.git); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}
