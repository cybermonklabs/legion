package workspace

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/procgroup"
)

type noRecordedGitHead struct{ *recordingRunner }

func (r noRecordedGitHead) Run(ctx context.Context, command Command) (Result, error) {
	if slices.Contains(command.Argv, "debug") && slices.Contains(command.Argv, "view") {
		return Result{Stdout: "View {\n    git_heads: {},\n}\n"}, nil
	}
	return r.recordingRunner.Run(ctx, command)
}

func TestARestoreWithNoRecordedGitHeadTakesTheParentInEitherFormat(t *testing.T) {
	t.Parallel()
	for _, format := range objectFormats {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			origin := newFormatOrigin(t, format)
			run := origin.runner()
			req := provisionRequest(t)
			req.Source = ForIssuePod(staticToken(testInstallationToken), t.TempDir(), "", "", newTestClock(), 0, procgroup.NoReaper, req.Log)
			workspace, err := Provision(context.Background(), run, req)
			if err != nil {
				t.Fatalf("an issue pod's provision from a %s origin: %v", format, err)
			}
			head, err := restoredHead(context.Background(), noRecordedGitHead{run}, workspace)
			if err != nil {
				t.Fatalf("restoredHead with no recorded git head: %v", err)
			}
			if parent := commitOf(t, workspace.Dir, "@-"); head != parent {
				t.Errorf("restoredHead = %s, want the working copy's first parent %s", head, parent)
			}
		})
	}
}

func TestAnIssuePodsKeptCloneTakesGitHubsDeltaInEitherFormat(t *testing.T) {
	t.Parallel()
	for _, format := range objectFormats {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			origin := newFormatOrigin(t, format)
			run := origin.runner()
			req := provisionRequest(t)
			var logged []string
			req.Log = func(line string) { logged = append(logged, line) }
			req.Source = ForIssuePod(staticToken(testInstallationToken), t.TempDir(), "", "", newTestClock(), 0, procgroup.NoReaper, req.Log)
			if _, err := Provision(context.Background(), run, req); err != nil {
				t.Fatalf("an issue pod's provision from a %s origin: %v", format, err)
			}
			origin.head = origin.commit("delta.txt", "the origin's second file\n")

			working, err := Provision(context.Background(), run, req)
			if err != nil {
				t.Fatalf("an issue pod's provision on its kept %s clone: %v", format, err)
			}
			origin.requireCloneOf(working.Clone)
			if !slices.ContainsFunc(logged, func(line string) bool {
				return strings.HasPrefix(line, "the clone holds "+req.Repo.String()+" already: ") && strings.Contains(line, "from GitHub for the delta")
			}) {
				t.Errorf("provisioning logged no delta into the kept clone: %q", logged)
			}
		})
	}
}
