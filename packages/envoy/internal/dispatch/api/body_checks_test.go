package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type paintNote struct {
	Session string `json:"session"`
}

func (body *paintNote) SessionsAddressed(*http.Request) []string { return []string{body.Session} }

type namedPaint struct {
	Colour string `json:"colour"`
	Code   string `json:"code"`
}

func (body *namedPaint) ValidateJSONBody([]byte) error {
	if body.Colour != "" && body.Code != "" {
		return routing.Errorf(apicode.InvalidJSON, "give colour or code, not both")
	}
	return nil
}

type waitingPaint struct {
	BlockedBy json.RawMessage `json:"blocked_by"`
	Coats     int             `json:"coats"`
}

func (body *waitingPaint) DependencyMembers() routing.IssueDependencyMembers {
	return routing.IssueDependencyMembers{BlockedBy: body.BlockedBy, Owner: "waitingPaint"}
}

// writing is an operation of module scratch that writes noun to a project from a body of type B.
func writing[B any](noun string) routing.Binding {
	var body B
	operation := routing.Declare(routing.NewSet("scratch", routing.Policy{}), routing.Operation[routing.In[struct{}, B], paintOutput]{
		Huma: huma.Operation{Method: http.MethodPost, Path: "/projects/{key}/" + noun, Description: "Write one of the " + noun + "."},
		Policy: routing.Policy{
			Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightPath,
			Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathProject,
		},
		Body:    routing.RequestBody{Kind: routing.BodyJSON, Type: body},
		Answers: routing.AnswerSet{Status: http.StatusOK, Response: paint{}},
	})
	return routing.Bind(operation, func(context.Context, *routing.In[struct{}, B]) (*paintOutput, error) {
		return &paintOutput{Status: http.StatusOK}, nil
	}, routing.Hooks{Project: func(context.Context, *http.Request) (string, bool, error) { return "BRK", false, nil }})
}

// TestTheServerAsksAModulesBodyForItsChecks: a body declared outside package api is held to the
// sessions it names, to its own refusals and to the place of a fault in its dependency list, as a
// body of package api is.
func TestTheServerAsksAModulesBodyForItsChecks(t *testing.T) {
	t.Parallel()
	rig := api.NewOperationRig(t)
	server := served(t, rig.Deps(), writing[paintNote]("notes"), writing[namedPaint]("named"), writing[waitingPaint]("waiting"))
	for _, sent := range []struct {
		why, noun, body string
		status          int
		holds           string
	}{
		{"a write into another session", "notes", `{"session":"ses_of_somebody_else"}`, http.StatusForbidden, `"SESSION_SCOPE"`},
		{"a write into the caller's own session", "notes", `{"session":"` + api.OperationRigSession + `"}`, http.StatusOK, ""},
		{"a body that its own check refuses", "named", `{"colour":"red","code":"F00"}`, http.StatusBadRequest, "give colour or code, not both"},
		{"a body that its own check admits", "named", `{"colour":"red"}`, http.StatusOK, ""},
		{"a dependency list at fault before another member", "waiting", `{"blocked_by":[7],"coats":"two"}`, http.StatusBadRequest, "waitingPaint.blocked_by"},
		{"a dependency list at fault after another member", "waiting", `{"coats":"two","blocked_by":[7]}`, http.StatusBadRequest, "waitingPaint.coats"},
	} {
		response := httptest.NewRecorder()
		server.ServeHTTP(response, rig.Request(t, http.MethodPost, "/api/v2/projects/BRK/"+sent.noun, json.RawMessage(sent.body)))
		if response.Code != sent.status || !strings.Contains(response.Body.String(), sent.holds) {
			t.Errorf("%s, %s: answered %d %s, want %d holding %q", sent.why, sent.body, response.Code, response.Body.String(), sent.status, sent.holds)
		}
	}
}

// TestEachBodyThatHasACheckIsAskedForIt lists the /api/v2 routes whose body the server finds each
// check on. A body whose method is renamed, unexported or left behind when the route moves still
// compiles and is no longer asked; here its route goes missing by name. A route whose new body has
// a check is added to its list.
func TestEachBodyThatHasACheckIsAskedForIt(t *testing.T) {
	t.Parallel()
	composed := apptest.New(t).Composed
	for _, check := range []struct {
		asked reflect.Type
		want  []string
	}{
		{reflect.TypeFor[routing.SessionAddressing](), []string{
			"PATCH /api/v2/me/marks",
			"PATCH /api/v2/me/marks/{kind}/{id}",
		}},
		{reflect.TypeFor[routing.JSONBodyValidator](), []string{
			"PATCH /api/v2/issues/{key}",
			"POST /api/v2/issues",
			"POST /api/v2/issues/{key}/parent-approvals",
		}},
		{reflect.TypeFor[routing.IssueDependencyBody](), []string{
			"PATCH /api/v2/issues/{key}",
			"POST /api/v2/issues",
		}},
	} {
		var got []string
		for _, route := range composed {
			if strings.Contains(route.Key(), " /api/v2/") && slices.ContainsFunc(api.BodyTypes(route.Route), func(body reflect.Type) bool {
				return reflect.PointerTo(body).Implements(check.asked)
			}) {
				got = append(got, route.Key())
			}
		}
		slices.Sort(got)
		for _, name := range check.want {
			if !slices.Contains(got, name) {
				t.Errorf("the server no longer asks the body of %s for %s: its type has no method of that name and signature that package api sees", name, check.asked)
			}
		}
		for _, name := range got {
			if !slices.Contains(check.want, name) {
				t.Errorf("the body of %s answers %s and is not on this test's list: add it", name, check.asked)
			}
		}
	}
}
