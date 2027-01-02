package humaserve_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/humaserve"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// TestARequestHoldsWhatTheDecoderRead reads one request that the decoder read with a body, one that
// it read with none, and one that it did not read. The handler gets a body and its media type only
// from the first, whatever Content-Type the client sent.
func TestARequestHoldsWhatTheDecoderRead(t *testing.T) {
	t.Parallel()
	file := &routing.UploadFile{Name: "dusk.txt", ContentType: "text/plain", Content: []byte("red")}
	decoded := core.V2Request{
		Query: thing{Name: "a query"}, Values: map[string][]string{"name": {"a query"}}, Body: thing{Name: "a body"},
		Members: map[string]json.RawMessage{"name": json.RawMessage(`"a body"`)}, Raw: []byte(`{"name":"a body"}`), File: file,
	}
	withBody := decoded
	withBody.BodyRead = true
	for _, test := range []struct {
		why  string
		read *core.V2Request
		want routing.Request
	}{
		{"with a body", &withBody, routing.Request{
			Query: decoded.Query, Values: decoded.Values, File: file, Body: decoded.Body, Members: decoded.Members, Raw: decoded.Raw,
			MediaType: "application/json",
		}},
		{"with no body", &decoded, routing.Request{Query: decoded.Query, Values: decoded.Values, File: file}},
		{"that the decoder does not read", nil, routing.Request{}},
	} {
		r := httptest.NewRequest(http.MethodPost, "/api/v2/things/red", nil)
		r.SetPathValue("name", "red")
		r.Header.Set("Content-Type", "application/json; charset=utf-8")
		if test.read != nil {
			r = r.WithContext(context.WithValue(r.Context(), core.V2RequestKey{}, test.read))
		}
		var got *routing.Request
		atVersion(core.ApiV2, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			got = humaserve.NewRequest(&core.Server{}, r)
		})).ServeHTTP(httptest.NewRecorder(), r)
		if got.PathValue("name") != "red" || got.Headers.Get("Content-Type") != "application/json; charset=utf-8" || got.Version != 2 {
			t.Errorf("a request %s holds the name %q, the headers %v and the version %d, want red, the request's own and 2",
				test.why, got.PathValue("name"), got.Headers, got.Version)
		}
		held := routing.Request{
			Query: got.Query, Values: got.Values, File: got.File, Body: got.Body, Members: got.Members, Raw: got.Raw, MediaType: got.MediaType,
		}
		if !reflect.DeepEqual(held, test.want) {
			t.Errorf("a request %s holds the read %+v, want %+v", test.why, held, test.want)
		}
	}
	if request := humaserve.NewRequest(&core.Server{}, httptest.NewRequest(http.MethodGet, "/api/v1/things", nil)); request.Version != 1 {
		t.Errorf("a request with no mount is of version %d, want 1", request.Version)
	}
}

// TestAModuleLeavesOutAMemberAsTheServerDoes answers a past time through a handler that names the
// members it leaves out with core's own function, and through one that names them with routing's.
// The two get one answer, one report and one end, also for a member named after the status.
func TestAModuleLeavesOutAMemberAsTheServerDoes(t *testing.T) {
	t.Parallel()
	const whole = `{"viewers":2,"name":"red","coats":3}`
	type ending struct {
		code     int
		header   http.Header
		body     string
		problems []string
		aborted  any
	}
	answer := func(handler http.HandlerFunc) (end ending) {
		response := httptest.NewRecorder()
		past := &core.PastAnswer{
			ResponseWriter: response, Route: "GET /api/v1/things", Cut: asof.CutAt(time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)),
			Absent: []asof.AbsentField{
				{Pointer: "/viewers", Reason: "no record says who looked"}, {Pointer: "/coats", Reason: "no record counts the coats"},
			},
			Misnamed: func(_, problem string) { end.problems = append(end.problems, problem) },
		}
		defer func() {
			end.aborted = recover()
			end.code, end.header, end.body = response.Code, response.Header(), response.Body.String()
		}()
		past.Serve(httptest.NewRequest(http.MethodGet, "/api/v1/things", nil), handler)
		return end
	}
	leaving := func(leave func(context.Context, ...string), before, after []string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			for _, member := range before {
				leave(r.Context(), member)
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			for _, member := range after {
				leave(r.Context(), member)
			}
			_, _ = w.Write([]byte(whole))
		}
	}
	asModule := func(handler http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			handler(w, r.WithContext(routing.WithRequest(r.Context(), humaserve.NewRequest(&core.Server{}, r))))
		}
	}
	for _, test := range []struct {
		why           string
		before, after []string
		code          int
		body          string
		aborted       any
	}{
		{"named before the status", []string{"/viewers"}, nil, http.StatusOK, `{"name":"red","coats":3}`, nil},
		{"named after the status, which another member holds", []string{"/viewers"}, []string{"/coats"}, http.StatusInternalServerError,
			`{"code":"INTERNAL","error":"internal server error"}` + "\n", nil},
		{"named after the status went out", nil, []string{"/viewers"}, http.StatusOK, "", http.ErrAbortHandler},
	} {
		own := answer(leaving(asof.LeaveOut, test.before, test.after))
		if own.code != test.code || own.body != test.body || own.aborted != test.aborted {
			t.Errorf("a member %s: the server's own handler ended %+v, want %d %q, aborted by %v", test.why, own, test.code, test.body, test.aborted)
		}
		if module := answer(asModule(leaving(routing.LeaveOut, test.before, test.after))); !reflect.DeepEqual(module, own) {
			t.Errorf("a member %s: the module's handler ended %+v, want the server's %+v", test.why, module, own)
		}
	}
}

func admitted(actor model.Actor, human bool) *http.Request {
	return core.AdmitCaller(httptest.NewRequest(http.MethodGet, "/api/v2/things", nil), core.ResolvedCaller{Actor: actor, Human: human})
}

// TestTheCallersAreTheOnesTheServerResolves asks for a caller in each form on a request whose caller
// the gate admitted: a person at a browser, a token that acts for no one, a session that its
// credential proves, and one whose broker token is bound to a project. Each answer, a refusal among
// them, is the one that core gives its own handlers.
func TestTheCallersAreTheOnesTheServerResolves(t *testing.T) {
	t.Parallel()
	server := &core.Server{}
	person := model.Actor{Kind: "user", ID: "alice", Credential: &model.Credential{Scopes: []string{model.ScopePerson}}}
	scopeless := model.Actor{Kind: "user", ID: "alice", Credential: &model.Credential{TokenID: "token-1"}}
	session := model.Actor{Kind: "session", ID: "ses-1", Credential: &model.Credential{Session: "ses-1"}}
	project, bound := "ACME", session
	bound.Project = &project
	other := &model.Actor{Kind: "session", ID: "ses-2"}
	for _, caller := range []struct {
		why           string
		actor         model.Actor
		human         bool
		authorization string
	}{
		{"a person at a browser", person, true, ""},
		{"a token with no scope", scopeless, false, ""},
		{"a proved session", session, false, ""},
		{"a session of one project", bound, false, "DPoP token-2"},
	} {
		r := admitted(caller.actor, caller.human)
		r.Header.Set("Authorization", caller.authorization)
		request := humaserve.NewRequest(server, r)
		for form, ask := range map[string]func() (any, bool, error){"Optional": request.Callers.Optional, "Admitted": request.Callers.Admitted} {
			if actor, human, err := ask(); err != nil || !reflect.DeepEqual(actor, any(caller.actor)) || human != caller.human {
				t.Errorf("%s of %s is %+v, a person: %t, %v, want the admitted caller", form, caller.why, actor, human, err)
			}
		}
		for named, supplied := range map[string]*model.Actor{"no one": nil, "another session": other} {
			var body any
			if supplied != nil {
				body = supplied
			}
			got, gotErr := request.Callers.From(body)
			want, wantErr := server.RecordedActor(r, caller.actor, caller.human, supplied)
			if !reflect.DeepEqual(got, any(want)) || !reflect.DeepEqual(gotErr, wantErr) {
				t.Errorf("From of %s, whose body names %s, is %+v, %v, want core's %+v, %v", caller.why, named, got, gotErr, want, wantErr)
			}
			writer, gotErr := core.WriterOf(request.Callers, supplied)
			wanted, wantErr := server.RequestWriter(r, supplied)
			if !reflect.DeepEqual(writer, wanted) || !reflect.DeepEqual(gotErr, wantErr) {
				t.Errorf("the writer of %s, whose body names %s, is %+v, %v, want core's %+v, %v", caller.why, named, writer, gotErr, wanted, wantErr)
			}
			if tied := writer.CallerProject != (core.ProjectTie{}); gotErr == nil && tied != (caller.authorization != "") {
				t.Errorf("the writer of %s is tied to a project: %t", caller.why, tied)
			}
		}

		refused, answered := httptest.NewRecorder(), httptest.NewRecorder()
		want, ok := server.ActingPerson(refused, r)
		got, err := request.Callers.Person()
		if ok {
			if err != nil || !reflect.DeepEqual(got, any(want)) {
				t.Errorf("Person of %s is %+v, %v, want %+v", caller.why, got, err, want)
			}
			continue
		}
		if refused.Code != http.StatusForbidden || refused.Header().Get("WWW-Authenticate") == "" {
			t.Fatalf("core answers the person of %s with %d %v, want 403 with a challenge", caller.why, refused.Code, refused.Header())
		}
		if err == nil || got != nil {
			t.Errorf("Person of %s is %+v, %v, want the refusal of a missing scope", caller.why, got, err)
			continue
		}
		request.ErrorWriter(answered, r, err)
		if !sameAnswer(answered, refused) {
			t.Errorf("the refused person of %s answers %d %v %q, want core's %d %v %q", caller.why,
				answered.Code, answered.Header(), answered.Body, refused.Code, refused.Header(), refused.Body)
		}
	}
}

// TestACallerThatNoGateAdmittedIsRefused asks for a caller on a request that passed no caller gate,
// which only a fault of the server's own layers lets through.
func TestACallerThatNoGateAdmittedIsRefused(t *testing.T) {
	t.Parallel()
	callers := humaserve.NewRequest(&core.Server{}, httptest.NewRequest(http.MethodGet, "/api/v2/things", nil)).Callers
	for form, ask := range map[string]func() error{
		"Admitted": func() error { _, _, err := callers.Admitted(); return err },
		"Viewer":   func() error { _, err := callers.Viewer(t.Context()); return err },
		"From":     func() error { _, err := callers.From(nil); return err },
		"Person":   func() error { _, err := callers.Person(); return err },
		"Project":  func() error { _, err := callers.Project(); return err },
	} {
		if err := ask(); !errors.Is(err, core.ErrNoAdmittedCaller) {
			t.Errorf("%s with no admitted caller is refused with %v, want %v", form, err, core.ErrNoAdmittedCaller)
		}
	}
}

// TestTheViewerIsTheOneItsContextHolds gives the server no store, so a viewer that it did not take
// from the context it was asked with would panic: the one that the sight gate read is reused.
func TestTheViewerIsTheOneItsContextHolds(t *testing.T) {
	t.Parallel()
	held := model.Viewer{Person: "alice", Sees: []string{"ACME"}}
	r := admitted(core.EveryReader, false)
	seen, err := humaserve.NewRequest(&core.Server{}, r).Callers.Viewer(core.WithHeldViewer(r.Context(), held))
	if err != nil || !reflect.DeepEqual(seen, any(held)) {
		t.Errorf("the viewer is %+v, %v, want the one that the context holds, %+v", seen, err, held)
	}
}

type signIn struct{}

func (signIn) Login(*http.Request) (string, error) { return "alice", nil }

func (signIn) Principal(_ *http.Request, person string) (auth.Principal, bool, error) {
	return auth.Principal{Issuer: "https://issuer.example", Subject: person}, person == "alice", nil
}

// TestThePrincipalIsTheSignIns asks for the principal of a person that the sign-in verified, of one
// that it did not, and of one whose deployment's sign-in names no principals.
func TestThePrincipalIsTheSignIns(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		why              string
		identity         identity.Identity
		person           string
		want             auth.Principal
		verified, served bool
	}{
		{"a verified person", signIn{}, "alice", auth.Principal{Issuer: "https://issuer.example", Subject: "alice"}, true, true},
		{"a person that the sign-in did not verify", signIn{}, "carol", auth.Principal{Issuer: "https://issuer.example", Subject: "carol"}, false, true},
		{"a person of a deployment that names no principals", identity.HeaderIdentity{}, "alice", auth.Principal{}, false, false},
	} {
		request := humaserve.NewRequest(&core.Server{Deps: core.Deps{Identity: test.identity}}, httptest.NewRequest(http.MethodGet, "/api/v2/things", nil))
		principal, verified, served, err := request.Callers.Principal(test.person)
		if err != nil || principal != any(test.want) || verified != test.verified || served != test.served {
			t.Errorf("the principal of %s is %+v, verified %t, served %t, %v, want %+v, %t, %t", test.why,
				principal, verified, served, err, test.want, test.verified, test.served)
		}
	}
}
