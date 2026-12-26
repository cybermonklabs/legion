//go:build e2e

package main

import (
	"fmt"
	"testing"
)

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
	server.importFrom(t, "RRB")
	key := server.issue(t, "RRB", "The branch moves back to a commit imported before", "",
		rulesCheckBlock("c-test", fmt.Sprintf("ci_check=%q ", oldJob), "The test job passes at the head."))
	server.openPullRequest(t, key, rulesRepo, 51, head)
	server.serveHead(t, rulesRepo, head, 51, rulesCheckRun(5101, unitJob, "success", rulesActionsApp, rulesActionsAppSlug),
		rulesCheckRun(5102, raceJob, "failure", rulesActionsApp, rulesActionsAppSlug))

	t.Run("at commit A, whose file maps the old job to both jobs, the check reads the fail of go / race", func(t *testing.T) {
		server.sync(t, "RRB", commitA)
		requireCI(t, server.results(t, key, "c-test", ""), "fail", "failure", head, "ci-run:5101+5102")
	})

	t.Run("at commit C, whose file maps the old job to go / unit alone, the check reads the pass of go / unit", func(t *testing.T) {
		server.github.setMain(commitC, unitOnly)
		server.sync(t, "RRB", commitC)
		requireCI(t, server.results(t, key, "c-test", ""), "pass", "success", head, "ci-run:5101")
	})

	t.Run("after the branch moves back to commit A, the check reads the fail of go / race again", func(t *testing.T) {
		server.github.setMain(commitA, both)
		server.sync(t, "RRB", commitA)
		requireCI(t, server.results(t, key, "c-test", ""), "fail", "failure", head, "ci-run:5101+5102")
	})

	t.Run("ci_check_maps holds the two versions, and ci_check_map_heads names A's at commit A", func(t *testing.T) {
		versions := server.mapVersions(t)
		if len(versions) != 2 || versions[0].blob != rulesObjectID(both) || versions[0].commit != commitA ||
			versions[1].blob != rulesObjectID(unitOnly) || versions[1].commit != commitC {
			t.Errorf("ci_check_maps holds %+v, want A's version at %s, then C's at %s", versions, commitA, commitC)
		}
		mapID, commit := server.mapHead(t)
		if len(versions) == 0 || mapID != versions[0].id || commit != commitA {
			t.Errorf("ci_check_map_heads names version %d at %s, want A's version (%+v) at %s", mapID, commit, versions, commitA)
		}
	})

	t.Run("GitHub was asked nothing for CI: dispatch results and the check states settler read Dispatch's record alone", func(t *testing.T) {
		server.github.requireAskedNothingForCI(t)
	})
}
