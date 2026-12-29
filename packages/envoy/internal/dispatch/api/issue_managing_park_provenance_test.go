package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken"
)

func TestManagingParentCannotResumePersonStopFromTheSameSession(t *testing.T) {
	t.Parallel()
	rig := provenSessionsRigOn(t, testServerOptions{})
	parent := rig.issue(t, []string{"legion"}, "", "in_progress")
	rig.publishRoles(t, parent, architectOf(childStatusArchitect))
	credential := func(personPod bool) legionCredential {
		return rig.brokerCredential(t, "the same session", func(answer *ciphertoken.Introspection) {
			answer.Session = childStatusArchitect
			answer.ProjectScope = ciphertoken.ProjectScopePerson
			answer.Projects = nil
			answer.PersonPod = personPod
		})
	}
	person, architect := credential(false), credential(true)
	patch := childStatusRoutes[1]
	personStopped := rig.issue(t, nil, parent, "in_progress")
	parentParked := rig.issue(t, nil, parent, "in_progress")
	requireTaken(t, "the person parks using the session", patch.write(t, rig, person, personStopped, "backlog", false), http.StatusOK)
	requireTaken(t, "the architect parks using the same session", patch.write(t, rig, architect, parentParked, "backlog", false), http.StatusOK)
	actorOf := func(child string) string {
		t.Helper()
		var actor string
		if err := rig.database.Pool.QueryRow(t.Context(), `select actor::text from events
			where issue_key = $1 and type = 'issue.updated' and payload->>'status' = 'backlog'
			and payload->'changed' @> '["status"]' and actor->>'id' = $2 and actor->'proven' = 'true'::jsonb`,
			child, childStatusArchitect).Scan(&actor); err != nil {
			t.Fatalf("read the confirmed session that parked %s: %v", child, err)
		}
		return actor
	}
	if actorOf(personStopped) != actorOf(parentParked) {
		t.Fatal("the two committed actors differ despite using the same proven session")
	}
	before := childStatusSnapshotOf(t, rig, personStopped)
	requireChildStatusRefusal(t, patch.write(t, rig, architect, personStopped, "todo", false), "STATUS_WRITE_NOT_PERMITTED", "a person stopped")
	requireChildStatusUnchanged(t, rig, before, personStopped)
	requireTaken(t, "the architect can resume the park it made", patch.write(t, rig, architect, parentParked, "todo", false), http.StatusOK)
}

func TestManagingParentRepeatingBacklogCannotTakeOverAPersonsPark(t *testing.T) {
	t.Parallel()
	rig := provenSessionsRigOn(t, testServerOptions{})
	parent := rig.issue(t, []string{"legion"}, "", "in_progress")
	rig.publishRoles(t, parent, architectOf(childStatusArchitect))
	child := rig.issue(t, nil, parent, "in_progress")
	setChildStatusAsPerson(t, rig, child, "backlog")
	before := childStatusSnapshotOf(t, rig, child, parent)
	architect := rig.provenSession(t, childStatusArchitect)
	patch := childStatusRoutes[0]
	requireTaken(t, "a repeat of backlog by the parent", patch.write(t, rig, architect, child, "backlog", false), http.StatusOK)
	requireChildStatusRefusal(t, patch.write(t, rig, architect, child, "todo", false), "STATUS_WRITE_NOT_PERMITTED", "a person stopped")
	requireChildStatusUnchanged(t, rig, before, child, parent)
}
