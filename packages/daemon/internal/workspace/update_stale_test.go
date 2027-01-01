package workspace

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/procgroup"
)

type answeringRunner struct {
	Runner
	answer func(Command) (Result, bool)
}

func (r answeringRunner) Run(ctx context.Context, command Command) (Result, error) {
	if result, ok := r.answer(command); ok {
		return result, nil
	}
	return r.Runner.Run(ctx, command)
}

func loseACommitOfMain(t *testing.T, run *recordingRunner, clone string) (lost string) {
	t.Helper()
	lost = pushRemoteBranch(t, run.remote, "main", "lost.txt")
	pushRemoteBranch(t, run.remote, "main", "after.txt")
	fromOrigin(t, run, clone, "git", "fetch", "--quiet", "--no-tags", GitHubURL(provisionRequest(t).Repo), "+refs/heads/main:refs/remotes/origin/main")
	for _, name := range []string{lost + ":lost.txt", lost + "^{tree}", lost} {
		object := strings.TrimSpace(runSetup(t, clone, "git", "rev-parse", name))
		if err := os.Remove(filepath.Join(clone, ".git", "objects", object[:2], object[2:])); err != nil {
			t.Fatalf("take %s out of the clone: %v", name, err)
		}
	}
	return lost
}

func TestProvisionRepairsACloneThatLacksACommitOfMain(t *testing.T) {
	t.Parallel()
	repaired := []string{"inputs", "update-stale", "jj-configuration", "github-delta", "ref-pruning", "jj-import", "jj-track", "update-stale", "checkout-check", "workspace-registration"}
	for _, tc := range []struct {
		name                  string
		whole, moved, partial bool
		stale                 int
		refetched             bool
		steps                 []string
	}{
		{name: "main as the clone's ref names it", stale: 2, refetched: true, steps: repaired},
		{name: "main moved on", moved: true, stale: 2, refetched: true, steps: repaired},
		{name: "a partial clone", partial: true, stale: 2, refetched: true, steps: repaired},
		{name: "control: a whole clone", whole: true, moved: true, stale: 1, steps: slices.Delete(slices.Clone(repaired), 7, 8)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run := newLocalRunner(t)
			req := provisionRequest(t)
			var logged []string
			req.Log = func(line string) { logged = append(logged, line) }
			req.Source = ForIssuePod(staticToken(testInstallationToken), req.StateDir, "", "", newTestClock(), 0, procgroup.NoReaper, req.Log)
			first, err := Provision(t.Context(), run, req)
			if err != nil {
				t.Fatalf("first provision: %v", err)
			}
			writeFiles(t, first.Dir, map[string]string{"unpushed.txt": "committed, not pushed\n"})
			runSetup(t, first.Dir, "jj", "commit", "-m", "work not pushed")
			unpushed := commitOf(t, first.Dir, "@-")
			writeFiles(t, first.Dir, map[string]string{"unrecorded.txt": "no jj command has read this\n"})
			if tc.partial {
				runSetup(t, run.remote, "git", "config", "uploadpack.allowFilter", "true")
				runSetup(t, first.Clone, "git", "config", "remote.origin.promisor", "true")
				runSetup(t, first.Clone, "git", "config", "remote.origin.partialclonefilter", "blob:none")
			}
			lost := ""
			if !tc.whole {
				lost = loseACommitOfMain(t, run, first.Clone)
			}
			if tc.moved {
				pushRemoteBranch(t, run.remote, "main", "moved.txt")
			}

			logged = nil
			req.Steps = NewSteps(newTestClock(), req.Log)
			before := len(run.Calls())
			probe := &tokenProbe{Runner: run, dir: req.StateDir}
			second, err := Provision(t.Context(), probe, req)
			if err != nil {
				t.Fatalf("second provision: %v\nit logged:\n%s", err, strings.Join(logged, "\n"))
			}

			if !tc.whole {
				if said := "Ancestor of Git ref main@origin is missing"; !slices.ContainsFunc(logged, func(line string) bool {
					return strings.HasPrefix(line, "update-stale failed; ") && strings.Contains(line, said) && strings.Contains(line, "Object "+lost+" of type commit not found")
				}) {
					t.Errorf("the provision logged %q, want the first update-stale's failure on %s", logged, lost)
				}
				runSetup(t, second.Clone, "git", "fsck", "--connectivity-only")
				if held := commitOf(t, second.Clone, lost+" & ::main@origin"); held != lost {
					t.Errorf("jj finds %q for the lost commit under main@origin, want %s", held, lost)
				}
			}
			head := strings.TrimSpace(runSetup(t, run.remote, "git", "rev-parse", "refs/heads/main"))
			if at := commitOf(t, second.Clone, "main@origin"); at != head {
				t.Errorf("main@origin is at %s after the provision, want origin's %s", at, head)
			}
			if at := commitOf(t, second.Dir, "@-"); at != unpushed {
				t.Errorf("the working copy's parent is %s, want the unpushed commit %s", at, unpushed)
			}
			if files := strings.Fields(runSetup(t, second.Dir, "jj", "diff", "--name-only", "-r", "@", "--ignore-working-copy")); !slices.Equal(files, []string{"unrecorded.txt"}) {
				t.Errorf("the working copy's change holds %q, want the unrecorded file alone", files)
			}

			var stale, fetches, refetches int
			for _, call := range run.Calls()[before:] {
				switch {
				case commandWith(call.Argv, "jj", "workspace", "update-stale"):
					stale++
				case commandWith(call.Argv, "git") && slices.Contains(call.Argv, "fetch"):
					fetches++
					if slices.Contains(call.Argv, "--refetch") {
						refetches++
					}
					if call.Timeout > FetchTimeout {
						t.Errorf("the fetch was given %s, want at most FetchTimeout %s", call.Timeout, FetchTimeout)
					}
				}
			}
			if stale != tc.stale || fetches != 1 || (refetches == 1) != tc.refetched {
				t.Errorf("the provision ran update-stale %d times and %d fetches, %d of them whole; want %d, one, whole=%t", stale, fetches, refetches, tc.stale, tc.refetched)
			}
			for _, ran := range probe.ran {
				if strings.HasPrefix(ran, "jj workspace update-stale ") && !strings.HasSuffix(ran, "token=false") {
					t.Errorf("%s: the provisioning token's file was there", ran)
				}
			}
			if steps := stepNames(logged); !slices.Equal(steps, tc.steps) {
				t.Errorf("the provision ran the steps %q, want %q", steps, tc.steps)
			}
		})
	}
}

func TestProvisionNamesBothFailuresWhenItsSecondUpdateStaleIsNoBetter(t *testing.T) {
	t.Parallel()
	const (
		lacked       = "Object 78cbc203fcf97a365733b4404838bb8e7a9d976c of type commit not found"
		lackedSHA256 = "Object 9f2c4e6a8b0d1f3e5a7c9b1d3f5e7a9c0b2d4f6e8a1c3e5b7d9f0a2c4e6b8d0f of type commit not found"
		lackedPrefix = "Object 78cbc203fcf9 of type commit not found"
	)
	for _, tc := range []struct {
		name      string
		answers   []string
		fetch     string
		want      []string
		refetched bool
		outside   bool
	}{
		{
			name:    "the second try fails",
			answers: []string{"Error: the first cause", "Error: the second cause"},
			want:    []string{"Error: the first cause", "the second try, with the clone up to date, failed", "Error: the second cause"},
		},
		{
			name:      "the fetch fails outside the volume",
			answers:   []string{lacked},
			fetch:     "fatal: Authentication failed for 'https://github.com/acme/widgets/'",
			want:      []string{lacked, "bringing the clone up to date for a second try failed", "fatal: Authentication failed"},
			refetched: true,
			outside:   true,
		},
		{
			name:      "a SHA-256 clone lacks a commit",
			answers:   []string{lackedSHA256},
			fetch:     "fatal: Authentication failed for 'https://github.com/acme/widgets/'",
			want:      []string{lackedSHA256, "bringing the clone up to date for a second try failed", "fatal: Authentication failed"},
			refetched: true,
			outside:   true,
		},
		{
			name:    "control: the id is not whole",
			answers: []string{lackedPrefix},
			fetch:   "fatal: Authentication failed for 'https://github.com/acme/widgets/'",
			want:    []string{lackedPrefix, "bringing the clone up to date for a second try failed", "fatal: Authentication failed"},
			outside: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run := newLocalRunner(t)
			req := provisionRequest(t)
			req.Source = ForIssuePod(staticToken(testInstallationToken), t.TempDir(), "", "", newTestClock(), 0, procgroup.NoReaper, req.Log)
			if _, err := Provision(t.Context(), run, req); err != nil {
				t.Fatalf("first provision: %v", err)
			}
			tries, refetched := 0, false
			_, err := Provision(t.Context(), answeringRunner{Runner: run, answer: func(command Command) (Result, bool) {
				switch {
				case commandWith(command.Argv, "jj", "workspace", "update-stale") && tries < len(tc.answers):
					tries++
					return Result{ExitCode: 1, Stderr: tc.answers[tries-1]}, true
				case commandWith(command.Argv, "git") && slices.Contains(command.Argv, "fetch"):
					refetched = slices.Contains(command.Argv, "--refetch")
					return Result{ExitCode: 128, Stderr: tc.fetch}, tc.fetch != ""
				}
				return Result{}, false
			}}, req)
			if err == nil {
				t.Fatal("the second provision succeeded")
			}
			said, from := err.Error(), 0
			for _, want := range tc.want {
				at := strings.Index(said[from:], want)
				if at < 0 {
					t.Fatalf("the second provision = %q, want %q in that order", said, tc.want)
				}
				from += at + len(want)
			}
			if tries != len(tc.answers) {
				t.Errorf("the provision ran update-stale %d times, want %d", tries, len(tc.answers))
			}
			if refetched != tc.refetched {
				t.Errorf("the provision fetched the whole history again: %t, want %t", refetched, tc.refetched)
			}
			if outside := errors.Is(err, ErrOutsideVolume); outside != tc.outside {
				t.Errorf("the failure is outside the volume: %t, want %t", outside, tc.outside)
			}
		})
	}
}

func TestProvisionMakesNoNewCloneForACopyWhoseCloneIsGone(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	req := provisionRequest(t)
	first, err := Provision(t.Context(), run, req)
	if err != nil {
		t.Fatalf("first provision: %v", err)
	}
	if err := os.Rename(first.Clone, first.Clone+".gone"); err != nil {
		t.Fatal(err)
	}
	before := len(run.Calls())
	if _, err := Provision(t.Context(), run, req); err == nil || !strings.Contains(err.Error(), "is not the shared clone's own .jj directory") {
		t.Fatalf("the second provision = %v, want the refusal of a copy with no clone", err)
	}
	if calls := run.Calls()[before:]; len(calls) != 1 || !commandWith(calls[0].Argv, "jj", "workspace", "update-stale") {
		t.Errorf("the second provision ran %#v, want the one refused update-stale", calls)
	}
	if _, err := os.Lstat(first.Clone); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the second provision made %s (%v), want no new clone", first.Clone, err)
	}
}
