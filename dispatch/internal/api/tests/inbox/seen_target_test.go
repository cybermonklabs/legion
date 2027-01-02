//go:build testhooks

package inbox_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/access"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/asks"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/conversationkit"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/requestkit"
	"github.com/cybermonklabs/legion/dispatch/internal/apptest"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

// TestARouteWhoseIDsNameAnAskIsHeldToWhatItsCallerSees: a made-up row whose IDs name an ask is held
// by the hidden-target layer as an ask's route, and its hidden answer for an id that names no stored
// ask is the missing ask its IDs answer.
func TestARouteWhoseIDsNameAnAskIsHeldToWhatItsCallerSees(t *testing.T) {
	t.Parallel()
	route := requestkit.MountRowForTest(core.RouteRowForTest{Method: http.MethodGet, Pattern: "/widgets/{id}", Caller: core.CallerRuleForTest{Kind: core.CallerSignedInForTest},
		IDs: asks.V2AskIDsForTest(), Versions: core.OnlyV2ForTest})[0]
	ran := false
	seen, hidden := api.ServerSeenTargetOfForTest((&api.ServerForTest{Server: &core.Server{}}), route, func(http.ResponseWriter, *http.Request) { ran = true })
	if seen == nil {
		t.Fatalf("%s %s, whose IDs name an ask, is not held to what its caller sees", route.Method, route.Pattern)
	}
	request := httptest.NewRequest(http.MethodGet, "/api/v2/widgets/not-a-uuid", nil)
	request.SetPathValue("id", "not-a-uuid")
	response := httptest.NewRecorder()
	api.WithMountedRouteForTest(route, core.LoneCRWarnerForTest{}, hidden)(response, request)
	if ran || response.Code != http.StatusNotFound || !strings.Contains(response.Body.String(), "ASK_NOT_FOUND") {
		t.Errorf("the hidden answer ran the handler (%t) and answered %d %s, want 404 ASK_NOT_FOUND", ran, response.Code, response.Body.String())
	}
}

// TestARouteWhosePathHoldsAMarkIsHeldToWhatItsCallerSees: a made-up row whose path holds
// /marks/{kind}/{id} is held by the hidden-target layer as a mark's route, and its hidden answer for
// an ask's id that names no stored ask is 404 ASK_NOT_FOUND.
func TestARouteWhosePathHoldsAMarkIsHeldToWhatItsCallerSees(t *testing.T) {
	t.Parallel()
	route := requestkit.MountRowForTest(core.RouteRowForTest{Method: http.MethodGet, Pattern: "/me/marks/{kind}/{id}/widget", Caller: core.CallerRuleForTest{Kind: core.CallerSignedInForTest},
		Refusals: []apicode.Refusal{core.AskMissingRefusal}, Versions: core.OnlyV2ForTest})[0]
	ran := false
	seen, hidden := api.ServerSeenTargetOfForTest((&api.ServerForTest{Server: &core.Server{}}), route, func(http.ResponseWriter, *http.Request) { ran = true })
	if seen == nil {
		t.Fatalf("%s %s, whose path holds a mark, is not held to what its caller sees", route.Method, route.Pattern)
	}
	request := httptest.NewRequest(http.MethodGet, "/api/v2/me/marks/ask/not-a-uuid/widget", nil)
	request.SetPathValue("kind", "ask")
	request.SetPathValue("id", "not-a-uuid")
	response := httptest.NewRecorder()
	api.WithMountedRouteForTest(route, core.LoneCRWarnerForTest{}, hidden)(response, request)
	if ran || response.Code != http.StatusNotFound || !strings.Contains(response.Body.String(), "ASK_NOT_FOUND") {
		t.Errorf("the hidden answer ran the handler (%t) and answered %d %s, want 404 ASK_NOT_FOUND", ran, response.Code, response.Body.String())
	}
}

// TestARouteWhosePathHoldsAThreadIsHeldToWhatItsCallerSees: a made-up row whose path holds
// /me/threads/{id} is held by the hidden-target layer as a thread's route, and its hidden answer for
// an id that names no stored thread is 204, which writes nothing.
func TestARouteWhosePathHoldsAThreadIsHeldToWhatItsCallerSees(t *testing.T) {
	t.Parallel()
	route := requestkit.MountRowForTest(core.RouteRowForTest{Method: http.MethodPut, Pattern: "/me/threads/{id}/widget", Caller: core.CallerRuleForTest{Kind: core.CallerSignedInForTest},
		Versions: core.OnlyV2ForTest})[0]
	ran := false
	seen, hidden := api.ServerSeenTargetOfForTest((&api.ServerForTest{Server: &core.Server{}}), route, func(http.ResponseWriter, *http.Request) { ran = true })
	if seen == nil {
		t.Fatalf("%s %s, whose path holds a thread, is not held to what its caller sees", route.Method, route.Pattern)
	}
	request := httptest.NewRequest(http.MethodPut, "/api/v2/me/threads/not-a-uuid/widget", nil)
	request.SetPathValue("id", "not-a-uuid")
	response := httptest.NewRecorder()
	api.WithMountedRouteForTest(route, core.LoneCRWarnerForTest{}, hidden)(response, request)
	if ran || response.Code != http.StatusNoContent {
		t.Errorf("the hidden answer ran the handler (%t) and answered %d %s, want 204", ran, response.Code, response.Body.String())
	}
}

// TestAStatedIssueTargetLeavesADerivedOneHeld: a made-up row that states TargetsPathIssue and whose
// path or IDs name an ask, a thread or a mark is refused at start, and is still held to that one: the
// hidden answer for an id that names nothing stored does not run the handler, as the answer for a
// hidden issue does.
func TestAStatedIssueTargetLeavesADerivedOneHeld(t *testing.T) {
	t.Parallel()
	for _, row := range []core.RouteRowForTest{
		{Method: http.MethodGet, Pattern: "/widgets/{id}", IDs: asks.V2AskIDsForTest()},
		{Method: http.MethodPut, Pattern: "/me/threads/{id}/widget"},
		{Method: http.MethodGet, Pattern: "/me/marks/{kind}/{id}/widget", Refusals: []apicode.Refusal{core.AskMissingRefusal}},
		{Method: http.MethodPost, Pattern: "/issues/{key}/asks/{id}/widget", IDs: asks.V2AskIDsForTest()},
	} {
		row.Caller, row.Versions, row.TargetsPathIssue = core.CallerRuleForTest{Kind: core.CallerSignedInForTest}, core.OnlyV2ForTest, true
		route := requestkit.MountRowForTest(row)[0]
		ran := false
		_, hidden := api.ServerSeenTargetOfForTest((&api.ServerForTest{Server: &core.Server{}}), route, func(http.ResponseWriter, *http.Request) { ran = true })
		request := httptest.NewRequest(route.Method, "/", nil)
		request.SetPathValue("kind", "ask")
		request.SetPathValue("id", "not-a-uuid")
		api.WithMountedRouteForTest(route, core.LoneCRWarnerForTest{}, hidden)(httptest.NewRecorder(), request)
		if ran {
			t.Errorf("%s %s, which states TargetsPathIssue, is held to an issue and not to what its path or IDs name", route.Method, route.Pattern)
		}
		if refused := requestkit.MisplacedIssueTargetsForTest([]core.ApiRouteForTest{route}); len(refused) != 1 {
			t.Errorf("%s %s, which states TargetsPathIssue beside a target its path or IDs name, is refused at start as %q, want one refusal", route.Method, route.Pattern, refused)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestAHiddenAskWhoseIDPostgresDoesNotReadAnswersAsAMissingOne(t *testing.T) {
	t.Parallel()
	s := &api.ServerForTest{Server: &core.Server{}}
	walked := 0
	visits := apptest.VisitsOfEntries(t, false, func(route core.ApiRouteForTest) bool {
		resolve, _ := api.ServerSeenTargetOfForTest(s, route, func(http.ResponseWriter, *http.Request) {})
		return resolve != nil && strings.Contains(route.Pattern, "{id}")
	})
	for _, route := range core.RoutesAndEntries(apptest.Table(false)) {
		ran := 0
		resolve, hidden := api.ServerSeenTargetOfForTest(s, route, func(w http.ResponseWriter, _ *http.Request) {
			ran++
			w.WriteHeader(http.StatusTeapot)
		})
		if resolve == nil || !strings.Contains(route.Pattern, "{id}") {
			continue
		}
		want := http.StatusNotFound
		if access.HoldsSegmentsForTest(route.Pattern, "/me/threads/{id}") {
			want = http.StatusNoContent
		}
		kinds := []string{""}
		if access.HoldsSegmentsForTest(route.Pattern, "/marks/{kind}/{id}") {
			kinds = []string{"ask", "thread"}
		}
		for _, kind := range kinds {
			walked++
			ran = 0
			request := httptest.NewRequest(route.Method, "/", nil)
			request.SetPathValue("id", "no-ask-id")
			request.SetPathValue("kind", kind)
			response := httptest.NewRecorder()
			api.WithMountedRouteForTest(route, core.LoneCRWarnerForTest{}, hidden)(response, request)
			visits.Add(route)
			if ran != 0 || response.Code != want {
				t.Errorf("%s %s (kind %q): an {id} Postgres reads as no uuid ran the handler %d times and answered %d %s, want no run and %d",
					route.Method, route.Pattern, kind, ran, response.Code, strings.TrimSpace(response.Body.String()), want)
			}
		}
	}
	if walked == 0 {
		t.Fatal("walked no route the hidden-target layer holds by an ask's id")
	}
	t.Logf("sent %d requests of routes the hidden-target layer holds by an ask's id an {id} Postgres reads as no uuid", walked)
}

type issueCheckKey struct{}

type afterTheIssueCheck struct {
	act atomic.Pointer[func()]
}

func (h *afterTheIssueCheck) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == access.SeenIssueStatementForTest {
		return context.WithValue(ctx, issueCheckKey{}, true)
	}
	return ctx
}

func (h *afterTheIssueCheck) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if checked, _ := ctx.Value(issueCheckKey{}).(bool); !checked {
		return
	}
	if act := h.act.Swap(nil); act != nil {
		(*act)()
	}
}

func TestACommentOnAnIssueMadeAfterItsCheckAnswersAsForAMissingOne(t *testing.T) {
	t.Parallel()
	const outsider, unlistedDaemon, listedDaemon = "outsider@example.com", "a-daemon-of-an-outsider", "a-daemon-of-the-owner"
	hook := &afterTheIssueCheck{}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: hook})
	testserver.SeedMember(t, rig.Database, rig.Deps, outsider, "full", "")
	rig.MakePrivate(t)
	rig.Broker.Says(listedDaemon, testserver.LiveDaemonTokenOf(rig.Caller.Jkt, apitest.PrivateTestProject))
	unlisted := testserver.LiveDaemonTokenOf(rig.Caller.Jkt, apitest.PrivateTestProject)
	unlisted.Person, unlisted.Scope = outsider, ""
	rig.Broker.Says(unlistedDaemon, unlisted)
	comment := map[string]any{"body": "a guess"}
	notice := map[string]any{"body": "A notice.\n\n<!-- legion-outbox:7 -->", "actor": model.Actor{Kind: "session", ID: "legion-daemon:" + apitest.PrivateTestProject}}
	comments := []string{"/api/v1/issues/%s/comments", "/api/v2/issues/%s/comments"}
	type sender func(t *testing.T, path string) *httptest.ResponseRecorder
	with := func(token string, body any) sender {
		return func(t *testing.T, path string) *httptest.ResponseRecorder {
			return rig.Send(t, token, http.MethodPost, path, body)
		}
	}
	owner := func(t *testing.T, path string) *httptest.ResponseRecorder {
		return rig.AsPerson(t, http.MethodPost, path, comment)
	}
	issues := 0
	for _, caller := range []struct {
		name       string
		paths      []string
		status     int
		send, sees sender
	}{
		{"a person who does not see the project", comments, http.StatusNotFound, func(t *testing.T, path string) *httptest.ResponseRecorder {
			return rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPost, path, comment, "", ""), outsider))
		}, owner},
		{"a credential naming the project, of a person who does not see it", comments, http.StatusForbidden, with(apitest.NamingToken, comment), owner},
		{"the project's daemon, of a person who does not see it", []string{"/api/v2/issues/%s/notice-comments"}, http.StatusForbidden,
			with(unlistedDaemon, notice), with(listedDaemon, notice)},
	} {
		for _, route := range caller.paths {
			t.Run(caller.name+", "+strings.ReplaceAll(route, "%s", "{key}"), func(t *testing.T) {
				issues++
				key := fmt.Sprintf("%s-%d", apitest.PrivateTestProject, issues)
				path := fmt.Sprintf(route, key)
				missing := caller.send(t, path)
				apitest.RequireTaken(t, "a comment on an issue that does not exist", missing, caller.status)
				made := ""
				act := func() { made = rig.Issue(t, apitest.PrivateTestProject, "Made after the check of "+key, nil) }
				hook.act.Store(&act)
				raced := caller.send(t, path)
				if made != key {
					t.Fatalf("the check of the issue was followed by the creation of %q, want %q", made, key)
				}
				if raced.Code != missing.Code || raced.Body.String() != missing.Body.String() {
					t.Errorf("a comment on an issue made after its check answers %d %s, and one on a missing issue %d %s, want one answer",
						raced.Code, raced.Body.String(), missing.Code, missing.Body.String())
				}
				var held int
				if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from comments where issue_key = $1`, key).Scan(&held); err != nil {
					t.Fatalf("count the comments of %s: %v", key, err)
				}
				if held != 0 {
					t.Errorf("%s holds %d comments of a caller who does not see it, want none", key, held)
				}
				apitest.RequireTaken(t, "a comment of a caller who sees the issue", caller.sees(t, path), http.StatusCreated)
			})
		}
	}
}

func TestEveryRouteThatCreatesACommentOnAnIssueChecksWhoSeesIt(t *testing.T) {
	t.Parallel()
	s := &api.ServerForTest{Server: &core.Server{}}
	walked := 0
	createsIssueComment := func(route core.ApiRouteForTest) bool {
		_, comment := route.Shape.Response.(conversationkit.CommentWriteResponseForTest)
		return route.Method == http.MethodPost && strings.Contains(route.Pattern, "/issues/{key}/") && comment
	}
	visits := apptest.VisitsOfEntries(t, false, createsIssueComment)
	for _, route := range core.RoutesAndEntries(apptest.Table(false)) {
		if !createsIssueComment(route) {
			continue
		}
		walked++
		if !api.ServerHeldByTheHiddenTargetCheckForTest(s, route) {
			t.Errorf("%s %s creates an issue comment without the hidden-target check", route.Method, route.Pattern)
		}
		visits.Add(route)
	}
	if walked < 3 {
		t.Fatalf("walked %d issue comment create routes, want at least the three existing routes", walked)
	}
	t.Logf("checked the hidden-target gate of %d issue comment create routes", walked)
}
