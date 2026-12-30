package workspace

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

func issuePodPushedThenLost(t *testing.T, format string) lostWorkspace {
	t.Helper()
	origin := newFormatOrigin(t, format)
	run := origin.runner()
	req := provisionRequest(t)
	req.Source = ForIssuePod(staticToken(testInstallationToken), t.TempDir(), "", "", newTestClock(), 0, procgroup.NoReaper, req.Log)
	first, err := Provision(context.Background(), run, req)
	if err != nil {
		t.Fatalf("an issue pod's provision from a %s origin: %v", format, err)
	}
	origin.requireCloneOf(first.Clone)
	if err := os.WriteFile(filepath.Join(first.Dir, "pushed.txt"), []byte("pushed work\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runSetup(t, first.Dir, "jj", "describe", "-m", "pushed work")
	runSetup(t, first.Dir, "jj", "bookmark", "create", first.Bookmark, "-r", "@")
	pushed := commitOf(t, first.Dir, first.Bookmark)
	fromOrigin(t, run, first.Clone, "jj", "git", "push", "--remote", "origin", "--bookmark", first.Bookmark)
	runSetup(t, first.Clone, "jj", "workspace", "forget", filepath.Base(first.Dir), "-R", first.Clone)
	if err := os.RemoveAll(first.Dir); err != nil {
		t.Fatal(err)
	}
	return lostWorkspace{run: run, req: req, first: first, clone: first.Clone, pushed: pushed}
}

func TestAnIssuePodStartsAtMainWhenAMergedBranchWasMovedOntoNothingDescribedInEitherFormat(t *testing.T) {
	t.Parallel()
	for _, format := range objectFormats {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				name      string
				described []bool
				setAside  bool
			}{
				{"an undescribed child", []bool{false}, true},
				{"two undescribed children", []bool{false, false}, true},
				{"an undescribed child on a described one", []bool{true, false}, false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					l := issuePodPushedThenLost(t, format)
					var logged []string
					l.req.Log = func(line string) { logged = append(logged, line) }
					var moved []string
					for _, described := range tc.described {
						parent := l.first.Bookmark
						if len(moved) > 0 {
							parent = byCommitID(moved[len(moved)-1])
						}
						runSetup(t, l.clone, "jj", "new", parent, "-R", l.clone)
						if described {
							runSetup(t, l.clone, "jj", "describe", "-m", "implement: record handoff", "-R", l.clone)
						}
						moved = append(moved, commitOf(t, l.clone, "@"))
					}
					runSetup(t, l.clone, "jj", "bookmark", "set", l.first.Bookmark, "-r", "@", "-R", l.clone)
					added := commitOf(t, l.clone, l.first.Bookmark)
					runSetup(t, l.clone, "jj", "new", "main", "-R", l.clone)
					runSetup(t, l.run.remote, "git", "update-ref", "-d", "refs/heads/"+l.first.Bookmark)

					if !tc.setAside {
						before := len(l.run.Calls())
						_, err := Provision(context.Background(), l.run, l.req)
						if err == nil || !strings.HasPrefix(err.Error(), "Bookmark "+l.first.Bookmark+" is conflicted (adds "+added+"; removes "+l.pushed+"), one side a deletion") {
							t.Fatalf("provision of a move holding a described commit: %v, want the conflict's refusal", err)
						}
						nothingProvisioned(t, l.run, before, l.first, "the refused provision", "jj", "bookmark", "track", originRow(l.first.Bookmark))
						if len(logged) != 0 {
							t.Errorf("logged %q", logged)
						}
						return
					}
					working, err := Provision(context.Background(), l.run, l.req)
					if err != nil {
						t.Fatalf("provision: %v", err)
					}
					if at, main := commitOf(t, working.Dir, "@-"), commitOf(t, l.clone, "main"); at != main {
						t.Errorf("the workspace starts at %s, want main's %s", at, main)
					}
					if bookmark := commitOf(t, l.clone, "present("+jjString(l.first.Bookmark)+")"); bookmark != "" {
						t.Errorf("the issue bookmark is on %s, want no bookmark while origin has no issue branch", bookmark)
					}
					want := "Bookmark " + l.first.Bookmark + " was moved after its last push onto commits nobody described (" + strings.Join(moved, ", ") + "), and GitHub deleted its branch: workspace " + working.Dir + " starts at main. Those commits stay visible in the shared clone " + l.clone + " (git.abandon-unreachable-commits is false), recoverable by id"
					if !slices.Equal(logged, []string{want}) {
						t.Errorf("logged %q, want %q", logged, want)
					}
					for _, commit := range moved {
						if visible := commitOf(t, l.clone, "::visible_heads() & "+byCommitID(commit)); visible != commit {
							t.Errorf("the set-aside commit %s is not visible in the shared clone", commit)
						}
					}

					before := len(l.run.Calls())
					again, err := Provision(context.Background(), l.run, l.req)
					if err != nil || again != working {
						t.Fatalf("second provision = %+v, %v; want %+v", again, err, working)
					}
					for _, call := range l.run.Calls()[before:] {
						touched := commandWith(call.Argv, "jj", "bookmark") && !commandWith(call.Argv, "jj", "bookmark", "track", originRow("main"))
						if touched || commandWith(call.Argv, "jj", "workspace", "add") {
							t.Errorf("the second provision ran %q", call.Argv)
						}
					}
					if len(logged) != 1 {
						t.Errorf("the second provision logged again: %q", logged)
					}
				})
			}
		})
	}
}

func TestStartAtBranchMovesAnIssuePodsWorkingCopyToTheMovedBranchInEitherFormat(t *testing.T) {
	t.Parallel()
	const branch = "legion/WIDGETS-42"
	for _, format := range objectFormats {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			origin := newFormatOrigin(t, format)
			setup := fixturegit.Runner{TB: t, Env: setupEnvironment()}
			setup.Run(origin.work, "git", "switch", "--quiet", "-c", branch)
			if err := os.WriteFile(filepath.Join(origin.work, "feature.txt"), []byte("the change\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			setup.Run(origin.work, "git", "add", "--", "feature.txt")
			setup.Run(origin.work, "git", "commit", "--quiet", "-m", "feat: the change")
			setup.Run(origin.work, "git", "push", "--quiet", "origin", branch)
			mergedHead := setup.Run(origin.work, "git", "rev-parse", "HEAD")
			setup.Run(origin.work, "git", "switch", "--quiet", "main")

			run := origin.runner()
			req := provisionRequest(t)
			req.Source = ForIssuePod(staticToken(testInstallationToken), t.TempDir(), "", "", newTestClock(), 0, procgroup.NoReaper, req.Log)
			working, err := Provision(context.Background(), run, req)
			if err != nil {
				t.Fatalf("an issue pod's provision from a %s origin: %v", format, err)
			}
			origin.requireCloneOf(working.Clone)
			if at := commitOf(t, working.Dir, "@-"); at != mergedHead {
				t.Fatalf("the workspace starts at %s, want the issue's pushed commit %s", at, mergedHead)
			}
			old := strings.TrimSpace(runSetup(t, working.Dir, "jj", "log", "-r", "@", "--no-graph", "-T", "commit_id"))
			merged := origin.commit("feature.txt", "the change\n")
			setup.Run(origin.work, "git", "push", "--quiet", "--force", "origin", "main:refs/heads/"+branch)

			env := slices.Concat(setupEnvironment(), []string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=url." + origin.remote + ".insteadOf", "GIT_CONFIG_VALUE_0=" + GitHubURL(req.Repo)})
			clock := newTestClock()
			prepare := WorkingCopyStart{Branch: branch, Base: "main", MergedHead: mergedHead, Clock: clock, Log: func(string) {}, Deadline: clock.Now().Add(time.Minute)}
			exec := func(args ...string) (string, error) {
				return RunCommand(t.Context(), procgroup.NoReaper, time.Minute, time.Now(), env, working.Dir, nil, args)
			}
			create := func(_, ref, _ string) (bool, error) {
				t.Fatalf("Prepare tried to create existing ref %s", ref)
				return false, nil
			}
			started, err := prepare.Prepare(t.Context(), exec, create, run.tools["git"], run.tools["jj"], working.Dir)
			if err != nil {
				t.Fatalf("Prepare: %v", err)
			}
			if want := (StartedAt{Moved: true, From: old, At: merged, Base: "main"}); started != want {
				t.Fatalf("Prepare = %+v, want %+v", started, want)
			}
			if got := commitOf(t, working.Dir, "parents(@)"); got != merged {
				t.Fatalf("the working copy's parents are %q, want main's head %s", got, merged)
			}
			if got := commitOf(t, working.Dir, branch); got != merged {
				t.Fatalf("the local bookmark %s is at %q, want origin's %s: the fetch moves a tracked bookmark that did not move", branch, got, merged)
			}
			if got := commitOf(t, working.Dir, "visible_heads() & "+byCommitID(old)); got != "" {
				t.Fatalf("the old working copy %s, which held nothing, is still a visible head: jj did not abandon it", old)
			}
		})
	}
}
