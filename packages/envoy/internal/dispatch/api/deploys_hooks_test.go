//go:build testhooks

package api

import (
	"fmt"
	"net/http"
	"testing"
	"time"
)

func TestAGraphCheckReadsTheCurrentDeployAsProductionDoes(t *testing.T) {
	// Not parallel: it swaps pmdoc's schema manifest for the whole process (useTheNextReleasesManifest, pmdoc.UseManifestForTest).
	for _, subject := range []string{"production", "graph"} {
		t.Run(subject, func(t *testing.T) {
			rig := newAfterMergeRig(t)
			restore := useTheNextReleasesManifest(t)
			issue := rig.issue(t, "A running program", fmt.Sprintf(":::check{#live when=\"after_merge\" subject=%q program=\"renderer\"}\nThe running program answers.\n:::\n", subject))
			restore()
			writeKnownMergeOnBase(t, rig.database, "acme/widgets", 101, headCommit, issue, "main", afterMergeM)
			rig.github.carry("main", afterMergeM, afterMergeC0, afterMergeC1, afterMergeC2)
			rig.github.hold(afterMergeM, afterMergeC1, afterMergeC2)
			before := rig.record(t, issue, "live", "tester", "pass", afterMergeC1)
			requireLiveDecision(t, "without a recorded deploy", readLiveCheck(t, rig.handler, issue, ""), "unknown", "no_deploy", "", nil)
			first := postDeploy(t, rig.handler, deployBody("renderer", afterMergeC1), http.StatusCreated)
			read := readLiveCheck(t, rig.handler, issue, "")
			requireLiveDecision(t, "a result predating the deploy", read, "unknown", "no_result_from_deploy", "", &first)
			requireNotCounted(t, read, before, "it was recorded before the current deploy of the program this check reads")
			pass := rig.record(t, issue, "live", "tester", "pass", afterMergeC1)
			requireLiveDecision(t, "a result after the deploy", readLiveCheck(t, rig.handler, issue, ""), "yes", "", afterMergeC1, &first)
			later := deployBody("renderer", afterMergeC1)
			later["deployed_at"] = first.DeployedAt.Add(time.Minute)
			same := postDeploy(t, rig.handler, later, http.StatusOK)
			if !same.DeployedAt.Equal(first.DeployedAt) {
				t.Fatalf("an unchanged commit moved deployed_at from %s to %s", first.DeployedAt, same.DeployedAt)
			}
			requireLiveDecision(t, "the same deploy still counts its result", readLiveCheck(t, rig.handler, issue, ""), "yes", "", afterMergeC1, &first)
			second := postDeploy(t, rig.handler, deployBody("renderer", afterMergeC2), http.StatusCreated)
			read = readLiveCheck(t, rig.handler, issue, "")
			requireLiveDecision(t, "a new commit excludes the old deploy", read, "unknown", "no_result_from_deploy", "", &second)
			requireNotCounted(t, read, pass, "it names a commit that the current deploy of the program this check reads does not run")
			rig.record(t, issue, "live", "tester", "pass", afterMergeC2)
			requireLiveDecision(t, "the new deploy has its own result", readLiveCheck(t, rig.handler, issue, ""), "yes", "", afterMergeC2, &second)
			historical := readLiveCheck(t, rig.handler, issue, "?at="+afterMergeC1)
			requireLiveDecision(t, "a named historical read ignores the current deploy", historical, "yes", "", afterMergeC1, nil)
			if historical.PassStands.Deploy != nil {
				t.Fatalf("a named historical read serves a current deploy: %+v", historical.PassStands.Deploy)
			}
			rollback := postDeploy(t, rig.handler, deployBody("renderer", afterMergeC1), http.StatusCreated)
			read = readLiveCheck(t, rig.handler, issue, "")
			requireLiveDecision(t, "a rollback starts a new observation interval", read, "unknown", "no_result_from_deploy", "", &rollback)
			requireNotCounted(t, read, pass, "it was recorded before the current deploy of the program this check reads")
			rig.record(t, issue, "live", "tester", "pass", afterMergeC1)
			requireLiveDecision(t, "the rollback has its own result", readLiveCheck(t, rig.handler, issue, ""), "yes", "", afterMergeC1, &rollback)
		})
	}
}
