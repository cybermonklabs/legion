package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

func TestExactCheckoutWorkspace(t *testing.T) {
	for _, name := range []string{"new", "confirmed-revision", "relaunch", "provision-relaunch", "materialized-marked", "unopenable"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run := newLocalRunner(t)
			base := strings.TrimSpace(runSetup(t, run.remote, "git", "rev-parse", "refs/heads/main"))
			seed := pushRemoteBranch(t, run.remote, "requested", "seed.txt")
			next := pushRemoteBranch(t, run.remote, "requested", "next.txt")
			if seed == next || seed == base || next == base {
				t.Fatal("fixture needs three different commits")
			}
			origin := ReviewOrigin{URL: run.remote, credential: func() (remote, error) { return remote{}, nil }}
			req := provisionRequest(t)
			issue, err := Provision(t.Context(), run, req)
			if err != nil {
				t.Fatal(err)
			}
			initial := Checkout{Ref: "requested", Commit: seed, Base: "main", CopyKey: "review:1", RequestID: "r44-first"}
			if name == "confirmed-revision" {
				initial.Ref, initial.Base = "", base
			}
			first, err := PrepareCheckout(t.Context(), run, issue, origin, CloneLock(issue.Clone), initial, req.Log)
			if err != nil {
				t.Fatalf("open a new copy: %v", err)
			}
			if first.Dir == issue.Dir {
				t.Fatal("new launch opened the issue's shared directory")
			}
			if got := commitOf(t, first.Dir, "@-"); got != seed {
				t.Fatalf("new copy revision = %s, want %s", got, seed)
			}
			if got, err := os.ReadFile(filepath.Join(first.Dir, "seed.txt")); err != nil || string(got) != "pushed from another clone\n" {
				t.Fatalf("the new copy's seed file = %q, %v", got, err)
			}
			if first.Head != seed || first.Base != base || first.TargetRef != "refs/legion/target/r44-first" {
				t.Errorf("new copy pins = %s at %s against %s, want target r44-first at %s against %s", first.TargetRef, first.Head, first.Base, seed, base)
			}
			for ref, want := range map[string]string{"refs/legion/target/r44-first": seed, "refs/legion/base/r44-first": base} {
				if got := strings.TrimSpace(runSetup(t, first.Clone, "git", "rev-parse", "--verify", ref)); got != want {
					t.Errorf("%s = %s, want %s", ref, got, want)
				}
			}
			if _, err := os.Stat(filepath.Join(first.Dir, "next.txt")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the later revision's file in the new copy: %v", err)
			}
			if name == "new" || name == "confirmed-revision" {
				return
			}

			later := Checkout{Ref: "requested", Commit: next, Base: "main", CopyKey: "review:1", RequestID: "r44-next"}
			var fetches int
			unavailable := ReviewOrigin{URL: run.remote, credential: func() (remote, error) {
				fetches++
				return remote{}, errors.New("the requested revision's remote is unavailable")
			}}
			if name == "unopenable" {
				if err := os.Rename(first.Dir, first.Dir+"-held"); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(first.Dir, []byte("not a directory"), 0o600); err != nil {
					t.Fatal(err)
				}
				_, err := PrepareCheckout(t.Context(), run, issue, unavailable, CloneLock(issue.Clone), later, req.Log)
				if err == nil || !strings.Contains(err.Error(), first.Dir) {
					t.Errorf("opening a file in place of the workspace returned %v, want a workspace-open error naming %s", err, first.Dir)
				}
				if fetches != 0 {
					t.Errorf("trying to open the unopenable workspace contacted the remote %d times", fetches)
				}
				return
			}

			draft := filepath.Join(first.Dir, "draft.txt")
			if err := os.WriteFile(filepath.Join(first.Dir, "committed.txt"), []byte("only in the local commit\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			runSetup(t, first.Dir, "jj", "commit", "-m", "unpushed work")
			unpushed := commitOf(t, first.Dir, "@-")
			if unpushed == seed || unpushed == next || unpushed == "" {
				t.Fatalf("fixture has no distinct unpushed commit: %s", unpushed)
			}
			if err := os.WriteFile(draft, []byte("a draft beside the unpushed commit\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if name == "materialized-marked" {
				if err := writeCheckoutMarker(first.Dir); err != nil {
					t.Fatal(err)
				}
			}
			before := commitOf(t, first.Dir, "@")
			var again Copy
			if name == "provision-relaunch" {
				req.Source = FromGitHub(func() (string, error) {
					fetches++
					return "", errors.New("the issue's remote is unavailable")
				}, req.StateDir)
				again, err = ProvisionCheckout(t.Context(), run, req, later)
			} else {
				again, err = PrepareCheckout(t.Context(), run, issue, unavailable, CloneLock(issue.Clone), later, req.Log)
			}
			switch os.Getenv("LEGION_TEST_EXACT_CHECKOUT_FAULT") {
			case "move":
				runSetup(t, first.Clone, "git", "fetch", "--quiet", run.remote, "refs/heads/requested:refs/remotes/origin/r44-next")
				runSetup(t, first.Clone, "jj", "git", "import")
				runSetup(t, first.Dir, "jj", "new", next)
			case "refuse":
				err = fmt.Errorf("fault control: refuse a relaunch at %s", next)
			}
			if err != nil {
				t.Errorf("relaunch must succeed: %v", err)
			} else if again.Dir != first.Dir {
				t.Errorf("relaunch opened %s, want %s", again.Dir, first.Dir)
			}
			if got := commitOf(t, first.Dir, "@"); got != before {
				t.Errorf("existing copy revision = %s, want %s", got, before)
			}
			if got := commitOf(t, first.Dir, "@-"); got != unpushed {
				t.Errorf("existing copy unpushed commit = %s, want %s", got, unpushed)
			}
			if got, err := os.ReadFile(draft); err != nil || string(got) != "a draft beside the unpushed commit\n" {
				t.Errorf("existing copy draft = %q, %v, want to keep its bytes", got, err)
			}
			if name == "materialized-marked" {
				if marked, err := HasCheckoutMarker(first.Dir); err != nil || marked {
					t.Errorf("completed copy retained its checkout marker: %t, %v", marked, err)
				}
			}
			if fetches != 0 {
				t.Errorf("relaunch contacted the newly requested revision's remote %d times", fetches)
			}
		})
	}
}

func TestExactCheckoutReportsTheMissingConfirmedRevision(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	req := provisionRequest(t)
	issue, err := Provision(t.Context(), run, req)
	if err != nil {
		t.Fatal(err)
	}
	target := Checkout{Commit: strings.Repeat("a", 40), CopyKey: "missing-review", RequestID: "missing-review"}
	origin := ReviewOrigin{URL: run.remote, credential: func() (remote, error) { return remote{}, nil }}
	_, err = PrepareCheckout(t.Context(), run, issue, origin, CloneLock(issue.Clone), target, req.Log)
	var missing *MissingReviewHead
	if !errors.As(err, &missing) || missing.CheckoutMismatchRevision() != target.Commit {
		t.Fatalf("the unknown confirmed commit returned %T %v, want checkout mismatch for %s", err, err, target.Commit)
	}
	unavailable := errors.New("the origin credential server did not answer")
	origin.credential = func() (remote, error) { return remote{}, unavailable }
	_, err = PrepareCheckout(t.Context(), run, issue, origin, CloneLock(issue.Clone), target, req.Log)
	if !errors.Is(err, unavailable) || errors.As(err, &missing) {
		t.Fatalf("an unavailable origin returned %T %v, want the credential error", err, err)
	}
}

func TestExactCheckoutWaitsForTheOtherLaunchToCreateTheCopy(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	seed := pushRemoteBranch(t, run.remote, "main", "seed.txt")
	req := provisionRequest(t)
	issue, err := Provision(t.Context(), run, req)
	if err != nil {
		t.Fatal(err)
	}
	target := Checkout{Commit: seed, CopyKey: "competing", RequestID: "second"}
	at, err := KeyedCopy(issue, target.CopyKey)
	if err != nil {
		t.Fatal(err)
	}
	release, err := lockTaskCopy(t.Context(), at.Dir, req.Log)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if release != nil {
			release()
		}
	}()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	waiting := make(chan struct{}, 1)
	req.Log = func(line string) {
		if strings.Contains(line, "waits for the lock of its working copy") {
			waiting <- struct{}{}
		}
	}
	req.Source = FromGitHub(func() (string, error) {
		return "", errors.New("the second launch cannot reach the remote")
	}, req.StateDir)
	type result struct {
		copy Copy
		err  error
	}
	done := make(chan result, 1)
	go func() {
		copy, err := ProvisionCheckout(ctx, run, req, target)
		done <- result{copy, err}
	}()
	select {
	case <-waiting:
	case got := <-done:
		t.Fatalf("the second launch ended before the first released the copy lock: %v", got.err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := registerWorkspace(ctx, run, at, seed, nil); err != nil {
		t.Fatal(err)
	}
	if err := finishCheckout(ctx, run, at, CheckoutTimeout, nil); err != nil {
		t.Fatal(err)
	}
	release()
	release = nil
	select {
	case got := <-done:
		if got.err != nil || got.copy.Dir != at.Dir {
			t.Fatalf("second launch after the copy appeared = %s, %v, want %s", got.copy.Dir, got.err, at.Dir)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func TestExactCheckoutFinishesACopyInterruptedBeforeItsMarker(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	seed := pushRemoteBranch(t, run.remote, "main", "seed.txt")
	next := pushRemoteBranch(t, run.remote, "main", "next.txt")
	req := provisionRequest(t)
	issue, err := Provision(t.Context(), run, req)
	if err != nil {
		t.Fatal(err)
	}
	target := Checkout{Commit: next, CopyKey: "interrupted", RequestID: "resume"}
	at, err := KeyedCopy(issue, target.CopyKey)
	if err != nil {
		t.Fatal(err)
	}
	initial := target
	initial.Commit = seed
	fault := exactCheckoutFault{Runner: run, dir: at.Dir, afterRegister: true}
	if _, err := reopenCrashCase(t.Context(), fault, req, issue, initial); !errors.Is(err, errInterruptedExactCheckout) {
		t.Fatalf("failed to interrupt after workspace registration: %v", err)
	}
	if marked, err := HasCheckoutMarker(at.Dir); marked || err != nil {
		t.Fatalf("the usual checkout marker was already written: %t, %v", marked, err)
	}
	if _, err := os.Stat(filepath.Join(at.Dir, "seed.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the interrupted copy already has its seed file: %v", err)
	}
	copy, err := PrepareCheckout(t.Context(), run, issue, ReviewOrigin{}, CloneLock(issue.Clone), target, req.Log)
	if err != nil {
		t.Fatalf("reopen the interrupted workspace: %v", err)
	}
	if copy.Dir != at.Dir || commitOf(t, copy.Dir, "@-") != seed {
		t.Fatalf("the interrupted workspace did not reopen at %s in %s", seed, at.Dir)
	}
	if got, err := os.ReadFile(filepath.Join(copy.Dir, "seed.txt")); err != nil || string(got) != "pushed from another clone\n" {
		t.Errorf("the recovered copy's seed file = %q, %v", got, err)
	}
	if pending, err := exactCreationPending(at.Dir); pending || err != nil {
		t.Errorf("completed copy kept the creation intent: %t, %v", pending, err)
	}
}

func TestExactCheckoutPinsRunNoRepositoryHooks(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	req := provisionRequest(t)
	issue, err := Provision(t.Context(), run, req)
	if err != nil {
		t.Fatal(err)
	}
	sink := filepath.Join(t.TempDir(), "hook-ran")
	hooks := filepath.Join(t.TempDir(), "hooks")
	plantHooks(t, hooks, sink)
	runSetup(t, issue.Clone, "git", "config", "core.hooksPath", hooks)
	head := commitOf(t, issue.Dir, "@-")
	runSetup(t, issue.Clone, "git", "update-ref", "refs/legion/control", head)
	if err := os.Remove(sink); err != nil {
		t.Fatalf("the control ref write did not run the hook: %v", err)
	}
	target := Checkout{Commit: head, RequestID: "hooks"}
	if _, err := PrepareCheckout(t.Context(), run, issue, ReviewOrigin{}, CloneLock(issue.Clone), target, req.Log); err != nil {
		t.Fatalf("pin installed commit %s: %v", head, err)
	}
	requireAbsent(t, sink, "a hook from the shared clone while pinning")
}

func TestExactCheckoutUsesTheClonesObjectFormat(t *testing.T) {
	t.Parallel()
	origin := newFormatOrigin(t, "sha256")
	base := origin.head
	head := origin.commit("seed.txt", "exact checkout\n")
	origin.commit("next.txt", "later revision\n")
	req := provisionRequest(t)
	req.Source = ForIssuePod(staticToken(testInstallationToken), t.TempDir(), "", "", newTestClock(), 0, procgroup.NoReaper, req.Log)
	target := Checkout{Ref: "main", Commit: head, Base: base, CopyKey: "review", RequestID: "sha256"}
	copy, err := ProvisionCheckout(t.Context(), origin.runner(), req, target)
	if err != nil {
		t.Fatalf("open a copy at the SHA-256 commit: %v", err)
	}
	if got := commitOf(t, copy.Dir, "@-"); got != head || copy.Head != head || copy.Base != base {
		t.Fatalf("SHA-256 checkout at %s with head %s and base %s, want %s and %s", got, copy.Head, copy.Base, head, base)
	}
	if got, err := os.ReadFile(filepath.Join(copy.Dir, "seed.txt")); err != nil || string(got) != "exact checkout\n" {
		t.Errorf("the SHA-256 copy's seed file = %q, %v", got, err)
	}
}
