//go:build testhooks

package closes_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/issuestatetest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/cipheroauth"
	"github.com/cybermonklabs/legion/packages/envoy/ciphertoken"
)

func TestManagingParentCannotResumePersonStopFromTheSameSession(t *testing.T) {
	t.Parallel()
	rig := testserver.ProvenSessionsRigOn(t, testserver.TestServerOptions{})
	parent := rig.Issue(t, []string{"legion"}, "", "in_progress")
	rig.PublishRoles(t, parent, testserver.ArchitectOf(apitest.ChildStatusArchitect))
	credential := func(personPod bool) apitest.LegionCredential {
		return rig.BrokerCredential(t, "the same session", func(answer *ciphertoken.Introspection) {
			answer.Session = apitest.ChildStatusArchitect
			answer.ProjectScope = cipheroauth.ProjectScopePerson
			answer.Projects = nil
			answer.PersonPod = personPod
		})
	}
	person, architect := credential(false), credential(true)
	patch := issuestatetest.ChildStatusRoutes[1]
	personStopped := rig.Issue(t, nil, parent, "in_progress")
	parentParked := rig.Issue(t, nil, parent, "in_progress")
	apitest.RequireTaken(t, "the person parks using the session", patch.Write(t, rig, person, personStopped, "backlog", false), http.StatusOK)
	apitest.RequireTaken(t, "the architect parks using the same session", patch.Write(t, rig, architect, parentParked, "backlog", false), http.StatusOK)
	actorOf := func(child string) string {
		t.Helper()
		var actor string
		if err := rig.Database.Pool.QueryRow(t.Context(), `select actor::text from events
			where issue_key = $1 and type = 'issue.updated' and payload->>'status' = 'backlog'
			and payload->'changed' @> '["status"]' and actor->>'id' = $2 and actor->'proven' = 'true'::jsonb`,
			child, apitest.ChildStatusArchitect).Scan(&actor); err != nil {
			t.Fatalf("read the confirmed session that parked %s: %v", child, err)
		}
		return actor
	}
	if actorOf(personStopped) != actorOf(parentParked) {
		t.Fatal("the two committed actors differ despite using the same proven session")
	}
	before := issuestatetest.ChildStatusSnapshotOf(t, rig, personStopped)
	issuestatetest.RequireChildStatusRefusal(t, patch.Write(t, rig, architect, personStopped, "todo", false), "STATUS_WRITE_NOT_PERMITTED", "a person stopped")
	issuestatetest.RequireChildStatusUnchanged(t, rig, before, personStopped)
	apitest.RequireTaken(t, "the architect can resume the park it made", patch.Write(t, rig, architect, parentParked, "todo", false), http.StatusOK)
}

func TestManagingParentRepeatingBacklogCannotTakeOverAPersonsPark(t *testing.T) {
	t.Parallel()
	rig := testserver.ProvenSessionsRigOn(t, testserver.TestServerOptions{})
	parent := rig.Issue(t, []string{"legion"}, "", "in_progress")
	rig.PublishRoles(t, parent, testserver.ArchitectOf(apitest.ChildStatusArchitect))
	child := rig.Issue(t, nil, parent, "in_progress")
	testserver.SetChildStatusAsPerson(t, rig, child, "backlog")
	before := issuestatetest.ChildStatusSnapshotOf(t, rig, child, parent)
	architect := rig.ProvenSession(t, apitest.ChildStatusArchitect)
	patch := issuestatetest.ChildStatusRoutes[0]
	apitest.RequireTaken(t, "a repeat of backlog by the parent", patch.Write(t, rig, architect, child, "backlog", false), http.StatusOK)
	issuestatetest.RequireChildStatusRefusal(t, patch.Write(t, rig, architect, child, "todo", false), "STATUS_WRITE_NOT_PERMITTED", "a person stopped")
	issuestatetest.RequireChildStatusUnchanged(t, rig, before, child, parent)
}
