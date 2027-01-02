//go:build testhooks

package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/readiness"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var repairBootListed = map[string]string{"DISPATCH_PARENT_STATUS_RULE_PROJECTS": "ACME"}

func TestTheServerServesOnlyAfterTheStepRepairedTheParentStatuses(t *testing.T) {
	t.Parallel()
	database := closeOverAnOpenIssue(t)
	env := stepEnvironment(t, database)
	maps.Copy(env, repairBootListed)
	holder := lockIssue(t, database, "ACME-1")
	step := startReleaseCommand(t, env, "migrate")
	awaitRepairBehind(t, database, holder)
	process := stepProcess(t, database, env)
	waitReadyz(t, process, "pass "+readiness.PassParentStatusRepair, "assets")
	requireStartingRoutes(t, process)

	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatalf("release ACME-1's owner lock: %v", err)
	}
	read := testwait.Until(t, "an answer other than 503 to GET ACME-1", func() (httpAnswer, bool) {
		answer := process.send(t, http.MethodGet, "/api/v1/issues/ACME-1", "", asUser(dispatchTestLogin))
		return answer, answer.status != http.StatusServiceUnavailable
	})
	var issue struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(read.body, &issue); err != nil || read.status != http.StatusOK || issue.Status != "in_progress" {
		t.Errorf("the first answer other than 503 to GET ACME-1 is %s (%v), want ACME-1 in_progress", read, err)
	}
	releaseProcessExit(t, step, 0)
	if output := step.Output.String(); !parentStatusRepairReopenedOne.in(output) {
		t.Errorf("the step logged no line of %s:\n%s", parentStatusRepairReopenedOne, output)
	}
	requireRepairBootIssues(t, database, repairBootRepaired())
	requireRepairBootComments(t, database, "ACME-1")
	requireRepairRule(t, process, true)
	waitForEveryOrderPublished(t, database)
	stopRepairBoot(t, process)

	before := repairBootIssueRecord(t, database)
	restarted := startRepairBoot(t, database, repairBootListed)
	restarted.waitHealthy(t)
	if after := repairBootIssueRecord(t, database); after != before {
		t.Errorf("the second step and boot changed the repaired tree:\nbefore %s\nafter  %s", before, after)
	}
	stopRepairBoot(t, restarted)
}

func TestAStopDuringTheParentStatusRepairOnceReadyExitsCleanly(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	env := stepEnvironment(t, database)
	listRepairProject(t, database, env)
	releaseResult(t, env, 0, "", "migrate")
	migrateSQL(t, database, repairPlant)
	holder := lockIssue(t, database, "REL-1")
	process := stepProcess(t, database, env)
	waitReadyz(t, process)
	awaitRepairBehind(t, database, holder)
	stopRepairBoot(t, process)
	requireReleaseIssues(t, database, map[string]string{"REL-1": "done -", "REL-2": "todo REL-1"})
}

func awaitRepairBehind(t *testing.T, database *store.Store, holder pgx.Tx) {
	t.Helper()
	testwait.Eventually(t, "the parent status repair to wait for the held owner lock", func() bool {
		waiting, err := storetest.SessionsBehind(t.Context(), database, holder, storetest.ConnOf(holder).Config().RuntimeParams["application_name"], store.OwnerLockStatement)
		if err != nil {
			t.Fatal(err)
		}
		return len(waiting) > 0
	})
}

func repairBootRepaired() map[string]string {
	repaired := repairBootLoaded()
	repaired["ACME-1"] = "in_progress -"
	return repaired
}
