//go:build testhooks

package api

import (
	"net/http"
	"testing"
)

// TestAConfigOnlyRollRecordsANewDeployAndOpensANewWindow: a roll of the same commit at a new
// generation, with a new config fingerprint, records a new deploy, and a live check no longer
// counts a pass recorded before it.
func TestAConfigOnlyRollRecordsANewDeployAndOpensANewWindow(t *testing.T) {
	// Not parallel: it swaps pmdoc's schema manifest for the whole process (useTheNextReleasesManifest, pmdoc.UseManifestForTest).
	for _, version := range deployVersions {
		t.Run(version, func(t *testing.T) {
			rig := newAfterMergeRig(t)
			restore := useTheNextReleasesManifest(t)
			issue := rig.issue(t, "A config roll", ":::check{#live when=\"after_merge\" subject=\"production\" program=\"renderer\"}\nThe renderer answers.\n:::\n")
			restore()
			writeKnownMergeOnBase(t, rig.database, "acme/widgets", 400, headCommit, issue, "main", afterMergeM)
			rig.github.carry("main", afterMergeM, afterMergeC1)
			rig.github.hold(afterMergeM, afterMergeC1)
			first, _ := postGenerationDeploy(t, rig.handler, version, generationBody("renderer", afterMergeC1, 1, "config-a"), http.StatusCreated)
			pass := rig.record(t, issue, "live", "tester", "pass", afterMergeC1)
			requireLiveDecision(t, "the pass of the first generation", readLiveCheck(t, rig.handler, issue, ""), "yes", "", afterMergeC1, &first.observedDeploy)

			roll, _ := postGenerationDeploy(t, rig.handler, version, generationBody("renderer", afterMergeC1, 2, "config-b"), http.StatusCreated)
			if roll.ID == first.ID || roll.Commit != first.Commit || roll.Generation == nil || *roll.Generation != 2 ||
				roll.ConfigFingerprint == nil || *roll.ConfigFingerprint != "config-b" {
				t.Fatalf("the config roll is %+v, want a new deploy of the same commit at generation 2 with config-b", roll)
			}
			read := readLiveCheck(t, rig.handler, issue, "")
			requireNotCounted(t, read, pass, "it was recorded before the current deploy of the program this check reads")
			if read.PassStands.Answer == "yes" {
				t.Fatalf("a pass recorded before the config roll still stands: %+v", read.PassStands)
			}
		})
	}
}
