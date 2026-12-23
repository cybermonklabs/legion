//go:build !race && testhooks

package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/xidwindowtest"
)

func init() {
	routeXidWindowTable = append(routeXidWindowTable, routeXidWindowCase{
		name: "the design gates route replacing a stored set", route: "PUT /api/v1/issues/{key}/design-gates (putIssueDesignGates)",
		ready: readyDesignGatesReplacingASet, window: xidwindowtest.XidWindowOf(3,
			"the delete of the stored gate the publish no longer names, the insert of the publication that upserts the gate it names and appends the design-gate change, and the COMMIT ending them"),
	})
}

// readyDesignGatesReplacingASet drives PUT /api/v1/issues/{key}/design-gates on an issue whose
// stored set names a step the publish leaves out, so the delete writes and the transaction holds
// its id from the delete on. The table's own design-gates row publishes on an issue with no set,
// whose delete writes nothing, so its window opens at the insert and one more statement after it
// goes unseen there. The publish changes the record, so writeDesignGates appends a change, which
// it writes inside its insert of the publication; a change written as a statement of its own makes
// this window four statements.
func readyDesignGatesReplacingASet(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	fixture := base.issue(t, "Design gates replacing a set")
	publish := func(handler http.Handler, gates []issueDesignGate) *httptest.ResponseRecorder {
		return publishDesignGatesResponse(t, handler, fixture.issueKey, map[string]any{"gates": gates, "actor": sessionActor()})
	}
	seeded := publish(fixture.handler, []issueDesignGate{
		{Step: model.GatedStepCriteria, ArtifactID: fixture.artifactID},
		{Step: model.GatedStepSpec, ArtifactID: fixture.artifactID},
	})
	if seeded.Code != http.StatusOK {
		t.Fatalf("seed the stored set: status=%d body=%s", seeded.Code, seeded.Body.String())
	}
	return fixture.routeWrite(t, "the issue's design gates and their change",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return publish(handler, []issueDesignGate{{Step: model.GatedStepSpec, ArtifactID: fixture.artifactID}})
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK {
				t.Fatalf("publish the gates: status=%d body=%s", answer.Code, answer.Body.String())
			}
			if gates := fixture.rowCount(t, `select count(*) from design_gates where issue = $1`, fixture.issueKey); gates != 1 {
				t.Fatalf("the issue holds %d design gates, want the one the route published", gates)
			}
			if changes := fixture.rowCount(t, `select count(*) from design_gate_changes where issue = $1`, fixture.issueKey); changes != 2 {
				t.Fatalf("the issue holds %d design-gate changes, want two: the seed's and the route's", changes)
			}
		})
}
