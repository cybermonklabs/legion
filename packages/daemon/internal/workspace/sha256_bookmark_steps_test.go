package workspace

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fixturegit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/procgroup"
)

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
