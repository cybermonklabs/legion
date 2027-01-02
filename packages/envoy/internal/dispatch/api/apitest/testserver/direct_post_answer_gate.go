//go:build testhooks

package testserver

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type GatedRoute struct {
	core.ApiRouteForTest
	Answers             bool
	Forbidden, NotFound string
}

func (route GatedRoute) Unknown() apitest.DirectAnswer {
	if route.Scope == core.ScopeProjectForTest {
		return apitest.DirectAnswer{Status: http.StatusForbidden, Code: "PROJECT_SCOPE"}
	}
	return apitest.DirectAnswer{Status: http.StatusNotFound, Code: route.NotFound}
}

func (route GatedRoute) Name() string {
	return route.Method + " " + strings.ReplaceAll(route.Pattern, "/", ".")
}

func (route GatedRoute) Path(post string, attempt int) string {
	return strings.NewReplacer("{id}", post, "{attempt}", strconv.Itoa(attempt)).Replace(route.Pattern)
}

func (route GatedRoute) BodyMethod(kind, text string, attempt int) map[string]any {
	if !route.Answers {
		return map[string]any{"state": "accepted"}
	}
	return map[string]any{"attempt": attempt, kind: text}
}

func (rig *DirectPostRig) GatedRoutes(t *testing.T) []GatedRoute {
	t.Helper()
	var gated []GatedRoute
	held := map[string]bool{}
	for _, route := range api.ServerRoutesForTest(rig.Served) {
		if !conversations.AnswersDeliveryForTest(route) {
			continue
		}
		held[route.Method+" "+route.Pattern] = true
		row := GatedRoute{ApiRouteForTest: route, Answers: true, Forbidden: "REPLY_FORBIDDEN", NotFound: "COMMENT_NOT_FOUND"}
		if !core.AnswersSideQuestionForTest(route) {
			row.Answers, row.Forbidden = false, "ACCEPT_FORBIDDEN"
		}
		if route.ProjectOf == core.ProjectPathMessageForTest {
			row.NotFound = "MESSAGE_NOT_FOUND"
		}
		gated = append(gated, row)
	}
	for _, name := range slices.Sorted(maps.Keys(apitest.DirectPostRoutes)) {
		rule := apitest.DirectPostRoutes[name].Rule
		if want := rule == apitest.RuleReply || rule == apitest.RuleTake; held[name] != want {
			t.Errorf("the gate holds %s: %t, want %t, as its rule is %s", name, held[name], want, rule)
		}
	}
	if len(gated) == 0 {
		t.Fatal("the gate holds no route")
	}
	return gated
}

func (rig *DirectPostRig) WrittenIn(t *testing.T, post string) {
	t.Helper()
	apitest.SeedExec(t, rig.Database, "write a post of W in S's conversation", `
		insert into comments (id, direct_session_id, reply_to, author, body)
		values ($1, $2, $3, jsonb_build_object('kind', 'session', 'id', $4::text), 'W wrote here.')`,
		uuid.NewString(), apitest.DirectSession, post, apitest.ConversationWriter)
}

func (rig *DirectPostRig) SendGated(t *testing.T, route GatedRoute, token, post string, attempt int, key string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	response := rig.SendUnderKey(t, token, route.Method, route.Path(post, attempt), key, body)
	declared := func(answer core.RouteAnswerForTest) bool { return answer.Status == response.Code }
	if response.Code < 300 && response.Code != route.Shape.Status && !slices.ContainsFunc(route.Shape.Also, declared) {
		t.Errorf("%s answers %d, which it does not declare: %s", route.Name(), response.Code, response.Body.String())
	}
	return response
}

func (rig *DirectPostRig) KeyRows(t *testing.T) int {
	t.Helper()
	var rows int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from request_keys`).Scan(&rows); err != nil {
		t.Fatalf("count the request keys: %v", err)
	}
	return rows
}

func (rig *DirectPostRig) RequireStopped(
	t *testing.T, what, post string, request func() *httptest.ResponseRecorder, status int, code string, secrets ...string,
) {
	t.Helper()
	before, keys := DirectPostState(t, rig, post), rig.KeyRows(t)
	response := request()
	apitest.RequireDirectRefusal(t, what, response, status, code, "")
	apitest.RequireNoneOf(t, what, response, secrets...)
	if apitest.Replayed(response) {
		t.Errorf("%s: the refusal is a key's: %s", what, response.Body.String())
	}
	if after := DirectPostState(t, rig, post); after != before {
		t.Errorf("%s: the refused request wrote:\nbefore %s\nafter  %s", what, before, after)
	}
	if after := rig.KeyRows(t); after != keys {
		t.Errorf("%s: the refused request left %d request keys, want the %d before it", what, after, keys)
	}
}

func (rig *DirectPostRig) IssueOf(t *testing.T, post string) string {
	t.Helper()
	var issue string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select issue_key from comments where id = $1`, post).Scan(&issue); err != nil {
		t.Fatalf("read the issue of comment %s: %v", post, err)
	}
	return issue
}
