package daemon

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

// TestAPersonsTodoThroughAPersonScopedTokenReentersAStartedChild: a person who writes with a
// personal token holding the person scope gets an event whose actor is a session, and Dispatch
// marks the child's todo authorized as it marks the managing architect's. The daemon takes it as a
// person's todo all the same, by the event's by_person, and re-enters the started child at
// its next generation rather than keeping its run as it keeps the architect's start signal.
func TestAPersonsTodoThroughAPersonScopedTokenReentersAStartedChild(t *testing.T) {
	// Not parallel: t.Setenv routes the real broker fixture to the test PostgreSQL server.
	t.Setenv("BROKER_TEST_DATABASE_URL", testdb.ServerDSN(t))
	r := newChildStartOnceRig(t)
	child := r.create(asPerson, "Grind the eyepiece lens", map[string]any{"parent": r.parent.Key})
	r.approve(r.parent.PrimaryArtifactID)
	settled(t, r.d, "observe the root's approval", func(s api.State) bool {
		gate := s.Issues[r.parent.Key].DesignGate
		return gate != nil && gate.ApprovedVersion != nil
	})
	start := r.checkStartAcrossBoot(child.Key, 1, r.todo(child))

	token := r.mintPersonalToken("child-todo-person", "person")
	session := "ses-person-agent-" + strings.ToLower(randomSuffix(t))
	status, answer := dispatchAnswerWith(t, r.baseURL, http.MethodPatch, "/api/v1/issues/"+child.Key,
		map[string]any{"status": "todo", "actor": scratchActor{Kind: "session", ID: session}}, bearing(token))
	var moved scratchIssue
	if status != http.StatusOK || json.Unmarshal(answer, &moved) != nil || moved.Status != "todo" {
		t.Fatalf("the person's todo on started child %s through a personal token = HTTP %d %s; want a committed todo", child.Key, status, answer)
	}
	event := r.newestEvent(child.Key, "issue.updated", func(e scratchEvent) bool { return e.Seq == moved.LastSeq })
	var payload struct {
		StatusRights bool `json:"status_rights"`
		ByPerson     bool `json:"by_person"`
	}
	if json.Unmarshal(event.Payload, &payload) != nil || event.Actor != (scratchActor{Kind: "session", ID: session}) || !payload.StatusRights || !payload.ByPerson {
		t.Fatalf("the person's todo on %s is an event by %+v with payload %s; want session %s's actor, status_rights and by_person", child.Key, event.Actor, event.Payload, session)
	}
	r.applied(event)
	if got := r.d.state().Issues[child.Key]; got.Generation != start.generation+1 {
		t.Fatalf("the person's todo through a personal token left started child %s at generation %d in %s; want it re-entered at generation %d",
			child.Key, got.Generation, got.Phase, start.generation+1)
	}
}
