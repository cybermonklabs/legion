//go:build e2e

package main

import (
	"encoding/json"
	"maps"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// A newer observation of the same run is delivery lag, not a parity mismatch.
// Drive the real reader with revisions and read the running server through dispatch results.
func TestCIParityCountsSameRunProgressAsCopyBehindOnTheServer(t *testing.T) {
	t.Parallel()
	head := revisionHead(41)
	queued, running, completed := rebindRevisions(head)
	run := completed.Record.CheckRuns[0]
	raw, err := json.Marshal(map[string]any{
		"id": run.ID, "name": run.Name, "status": string(run.Status), "conclusion": string(run.Conclusion),
		"started_at": run.StartedAt, "completed_at": run.CompletedAt, "html_url": run.URL,
		"app":    map[string]any{"id": run.AppID, "slug": run.AppSlug},
		"output": map[string]string{"title": run.Output.Title, "summary": run.Output.Summary},
	})
	if err != nil {
		t.Fatal(err)
	}
	heads := []*ciParityHead{{
		head: head, names: []string{run.Name},
		runs:        []githubCheckRun{{raw: raw, id: run.ID, name: run.Name, status: string(run.Status), conclusion: string(run.Conclusion)}},
		rawStatuses: []byte("[]"),
	}}
	rig := startRevisionsRig(t)
	rig.addDurable(t, cievidence.DispatchDurable, 0)
	github := newCIParityGitHub(heads)
	_, pem := githubapptest.Key(t)
	settings := maps.Clone(ciParityStill)
	settings["DISPATCH_APP_CLIENT_ID"] = "Iv1.ciparityprogress"
	settings["DISPATCH_APP_PEM_B64"] = pem
	settings["DISPATCH_GITHUB_API_BASE"] = githubtest.Server(t, githubtest.Spec{Handle: github.handler(t)})
	rig.startDispatch(t, cievidence.DispatchDurable, settings)
	awaitStill(t, rig.process)
	now := time.Now().UTC().Truncate(time.Second)
	issue := seedCIParity(t, rig.process, rig.database, heads, -1, now, now)[0]
	for _, row := range []struct {
		name     string
		revision cievidence.Revision
		outcome  string
	}{
		{"queued copy, completed GitHub run", queued, "copy_behind"},
		{"running copy, completed GitHub run", running, "copy_behind"},
		{"completed revision catches up", completed, "match"},
	} {
		rig.publish(t, row.revision)
		rig.awaitHeadAt(t, head, int64(row.revision.Seq))
		rig.awaitDurable(t, cievidence.DispatchDurable, "to acknowledge the observation", settled)
		before := ciParityCounts(t, rig.process)
		ciParityResults(t, rig.process, issue)
		after := ciParityCounts(t, rig.process)
		counted := map[string]int64{}
		for outcome, count := range after {
			if delta := count - before[outcome]; delta != 0 {
				counted[outcome] = delta
			}
		}
		if !maps.Equal(counted, map[string]int64{row.outcome: 1}) {
			t.Errorf("%s: dispatch results counted %v, want one %s", row.name, counted, row.outcome)
		}
	}
}
