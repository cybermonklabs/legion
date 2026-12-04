//go:build e2e

package main

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// A red test of INFRA-7388's tester, of R3 of dispatch://INFRA-7388/spec: the branch an
// architecture source imports moves back to a commit Dispatch imported before, whose
// .dispatch/ci-checks.yaml differs from the file Dispatch imported last. The spec's import step 3
// reads the file where its blob differs from the newest version Dispatch keeps, and "where two
// sources of two branches import one repository, the newer import applies": the import of the
// commit the branch moved back to is the newer import, so its file is the map the results read
// resolves through. Here the old job maps to two jobs at commit A and to one of them at commit C,
// and the job only A's file names fails at the head, so A's file reads the check a fail and C's
// file reads it a pass.
func TestResultsRulesResolveThroughTheMapOfTheCommitTheBranchMovesBackTo(t *testing.T) {
	t.Parallel()
	server := startRulesServer(t)
	const (
		oldJob  = "test / test"
		unitJob = "go / unit"
		raceJob = "go / race"
		commitA = "7388000000000000000000000000000000000e01"
		commitC = "7388000000000000000000000000000000000e03"
		head    = "7388000000000000000000000000000000000051"
	)
	both := fmt.Sprintf("app_id: 15368\nchecks:\n  %s:\n    - %s\n    - %s\n", oldJob, unitJob, raceJob)
	unitOnly := fmt.Sprintf("app_id: 15368\nchecks:\n  %s:\n    - %s\n", oldJob, unitJob)
	server.github.setMain(commitA, both)
	server.project(t, "RRB", rulesRepo)
	server.process.call(t, http.MethodPut, "/api/v1/projects/RRB/architecture-sources/"+rulesRepo, `{"branch":"main"}`, http.StatusOK)
	key := server.issue(t, "RRB", "The branch moves back to a commit imported before", "",
		rulesCheckBlock("c-test", fmt.Sprintf("ci_check=%q ", oldJob), "The test job passes at the head."))
	server.github.setRuns(head, rulesCheckRun(5101, unitJob, "success", rulesActionsApp, rulesActionsAppSlug),
		rulesCheckRun(5102, raceJob, "failure", rulesActionsApp, rulesActionsAppSlug))
	server.openPullRequest(t, key, 51, head)
	sync := func(t *testing.T, commit string) {
		t.Helper()
		run := server.dispatch(t, "architecture-sync", "--project", "RRB")
		if want := fmt.Sprintf("Synced RRB architecture from %s@main: commit %s", rulesRepo, commit); run.code != 0 || !strings.Contains(run.stdout, want) {
			t.Fatalf("dispatch architecture-sync exited %d, want 0 and %q:\n%s", run.code, want, run.said())
		}
	}

	t.Run("at commit A, whose file maps the old job to both jobs, the check reads the fail of go / race", func(t *testing.T) {
		sync(t, commitA)
		requireCI(t, server.results(t, key, "c-test", ""), "fail", "failure", head, "ci-run:5101+5102")
	})

	t.Run("at commit C, whose file maps the old job to go / unit alone, the check reads the pass of go / unit", func(t *testing.T) {
		server.github.setMain(commitC, unitOnly)
		sync(t, commitC)
		requireCI(t, server.results(t, key, "c-test", ""), "pass", "success", head, "ci-run:5101")
	})

	t.Run("after the branch moves back to commit A, the check reads the fail of go / race again", func(t *testing.T) {
		server.github.setMain(commitA, both)
		sync(t, commitA)
		requireCI(t, server.results(t, key, "c-test", ""), "fail", "failure", head, "ci-run:5101+5102")
	})
}
