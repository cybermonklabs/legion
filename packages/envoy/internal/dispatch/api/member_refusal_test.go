package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestTheMemberRouteTellsAnAdministratorNothingOfHiddenProjects(t *testing.T) {
	t.Parallel()
	const hidden = "one or more projects you do not see"
	_, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	seedExec(t, database, "the projects of the member", `insert into projects (key, name, default_assignee, visibility)
		values ('HIDDEN', 'Hidden', 'bob', 'private'), ('SECRET', 'Secret', 'bob', 'private'), ('OPEN', 'Open', 'bob', 'public')`)
	answer := func(projects ...string) string {
		t.Helper()
		alice := model.BrowserActor("alice")
		request := httptest.NewRequest(http.MethodPut, "/api/v2/members/bob@example.com", nil)
		request = admitCaller(request.WithContext(served.requestContext(withRequestViewer(t.Context(), alice))),
			resolvedCaller{actor: alice, human: true})
		response := httptest.NewRecorder()
		served.writeMemberOwns(response, request, &access.MemberOwns{Projects: projects})
		if response.Code != http.StatusConflict || responseCode(t, response) != "MEMBER_OWNS" {
			t.Fatalf("the refusal of a member who owns %v: status=%d body=%s", projects, response.Code, response.Body)
		}
		return response.Body.String()
	}
	one, two, beside := answer("HIDDEN"), answer("HIDDEN", "SECRET"), answer("HIDDEN", "OPEN")
	if one != two || !strings.Contains(one, hidden) {
		t.Errorf("the answer tells one hidden project from two:\n%s\n%s", one, two)
	}
	if !strings.Contains(beside, hidden) || !strings.Contains(beside, "OPEN") || strings.Contains(beside, "HIDDEN") {
		t.Errorf("the answer must name the project that the administrator sees and say of the other only that there is one: %s", beside)
	}
}
