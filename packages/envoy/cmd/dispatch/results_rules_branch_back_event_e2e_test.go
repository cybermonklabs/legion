package main

import (
	"fmt"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// The check c-map-head: the branch an architecture source imports moves back to a commit Dispatch
// imported before, whose .dispatch/ci-checks.yaml differs from the file Dispatch imported last.
// The newest read of the file names the version the results read resolves through, so after the
// move the version of the commit the branch stands at applies again, and the move stores no
// version. Here the old job maps to two jobs at commit A and to one of them at commit C, and the
// job only A's file names fails at the head, so A's file reads the check a fail and C's file reads
// it a pass. The head's runs reach Dispatch's CI record whole, through the listener's CI copies
// (serveHead), and the loopback GitHub is given none: the last step fails where a results read or
// a settle reads CI at GitHub. The same events must leave a webhook projection sample from the
// delivery intake and from the CI intake, since only a whole server hands each its timer.
func TestResultsRulesResolveThroughTheMapOfTheCommitTheBranchMovesBackToInEventMode(t *testing.T) {
	t.Parallel()
	server := startRulesServerEvent(t)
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
	server.project(t, "RRB", rulesRepoEvent)
	server.importFrom(t, "RRB")
	key := server.issue(t, "RRB", "The branch moves back to a commit imported before", "",
		rulesCheckBlockEvent("c-test", fmt.Sprintf("ci_check=%q ", oldJob), "The test job passes at the head."))
	server.openPullRequest(t, key, rulesRepoEvent, 51, head)
	server.serveHead(t, rulesRepoEvent, head, 51, rulesCheckRunEvent(5101, unitJob, "success", rulesActionsAppEvent, rulesActionsAppSlugEvent),
		rulesCheckRunEvent(5102, raceJob, "failure", rulesActionsAppEvent, rulesActionsAppSlugEvent))
	for _, write := range []struct{ intake, event, projection string }{
		{"delivery", "pr", "head"},
		{"CI", "ci", "check_states_owed"},
	} {
		t.Run("the server times a write of its "+write.intake+" intake", func(t *testing.T) {
			sample := fmt.Sprintf(`%s_count{event=%q,projection=%q}`, delivery.WebhookProjectionMetric, write.event, write.projection)
			testwait.Eventually(t, "/metrics to serve "+sample, func() bool {
				return metricSample(t, scrapeMetrics(t, server.process), sample) >= 1
			})
		})
	}

	t.Run("at commit A, whose file maps the old job to both jobs, the check reads the fail of go / race", func(t *testing.T) {
		server.sync(t, "RRB", commitA)
		requireCIEvent(t, server.results(t, key, "c-test", ""), "fail", "failure", head, "ci-run:5101+5102")
	})

	t.Run("at commit C, whose file maps the old job to go / unit alone, the check reads the pass of go / unit", func(t *testing.T) {
		server.github.setMain(commitC, unitOnly)
		server.sync(t, "RRB", commitC)
		requireCIEvent(t, server.results(t, key, "c-test", ""), "pass", "success", head, "ci-run:5101")
	})

	t.Run("after the branch moves back to commit A, the check reads the fail of go / race again", func(t *testing.T) {
		server.github.setMain(commitA, both)
		server.sync(t, "RRB", commitA)
		requireCIEvent(t, server.results(t, key, "c-test", ""), "fail", "failure", head, "ci-run:5101+5102")
	})

	t.Run("ci_check_maps holds the two versions, and ci_check_map_heads names A's at commit A", func(t *testing.T) {
		versions := server.mapVersions(t)
		if len(versions) != 2 || versions[0].blob != rulesObjectIDEvent(both) || versions[0].commit != commitA ||
			versions[1].blob != rulesObjectIDEvent(unitOnly) || versions[1].commit != commitC {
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
