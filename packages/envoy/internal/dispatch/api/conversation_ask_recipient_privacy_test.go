package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func TestAnAskCanOnlyBeAddressedToAPersonWhoReadsItsProject(t *testing.T) {
	rig := newPrivateProjectRig(t, testServerOptions{})
	issue := rig.issue(t, privateTestProject, "Ask recipient access", nil)
	rig.makePrivate(t)
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	seedMember(t, rig.database, rig.deps, "carol@example.com", "restricted", privateTestProject)
	count := func() int {
		t.Helper()
		var asks int
		if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from asks where issue_key = $1`, issue).Scan(&asks); err != nil {
			t.Fatal(err)
		}
		return asks
	}
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/issues/" + issue + "/asks"
		before := count()
		refused := rig.asPerson(t, http.MethodPost, path, map[string]any{"question": "Can this recipient read the question?", "asked_of": "bob"})
		requireTaken(t, "refuse a recipient outside the private project", refused, http.StatusBadRequest)
		if code := decodeBody[refusalAnswer](t, refused).Code; code != apicode.AssigneeNotAllowed.V1Name() {
			t.Fatalf("%s refused the recipient with %s, want ASSIGNEE_NOT_ALLOWED", path, code)
		}
		if after := count(); after != before {
			t.Fatalf("%s stored %d asks after refusing the recipient, want %d", path, after, before)
		}
		accepted := rig.asPerson(t, http.MethodPost, path, map[string]any{"question": "Can the listed recipient read this question?", "asked_of": "carol@example.com"})
		requireTaken(t, "address the ask to a person who reads its project", accepted, http.StatusCreated)
		if after := count(); after != before+1 {
			t.Fatalf("%s stored %d asks after the authorized recipient, want %d", path, after, before+1)
		}
	}
}
