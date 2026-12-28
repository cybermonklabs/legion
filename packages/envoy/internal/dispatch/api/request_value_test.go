package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
)

// servedWith serves the row name alone, through its whole chain, with handler as its handler: the
// one a module binds by the row's handler key where key is not empty, and this package's own
// otherwise.
func servedWith(t *testing.T, served *server, name string, key HandlerKey, handler http.HandlerFunc) http.Handler {
	t.Helper()
	for _, route := range served.routes() {
		if route.Method+" "+route.Pattern == name {
			route.Handler, route.handlerKey = handler, key
			mux := http.NewServeMux()
			mux.HandleFunc(name, served.routeHandler(route))
			return mux
		}
	}
	t.Fatalf("the table holds no row %s", name)
	return nil
}

func sameAnswer(a, b *httptest.ResponseRecorder) bool {
	return a.Code == b.Code && a.Body.String() == b.Body.String() && maps.EqualFunc(a.Header(), b.Header(), slices.Equal)
}

func TestAHandlerBoundByKeyAnswersAsThisPackagesOwnDoes(t *testing.T) {
	t.Parallel()
	logs := &logtest.Buffer{}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{logger: slog.New(slog.NewJSONHandler(logs, nil))})
	key := createTestIssue(t, handler, "TEST", "Issue")
	const row = "POST /api/v1/issues/{key}/comments"
	for _, test := range []struct {
		name   string
		own    error
		module error
		status int
		says   string
		logged bool
	}{
		{name: "an answer that names its recipients", status: http.StatusCreated, says: `"write_recipients":{`},
		{name: "a refusal by code", own: errorf(apicode.CapExceededTooLarge, "too <%s>", "big"), module: routing.Errorf(apicode.CapExceededTooLarge, "too <%s>", "big"),
			status: http.StatusRequestEntityTooLarge, says: `{"code":"CAP_EXCEEDED","error":"too \u003cbig\u003e"}`},
		{name: "a missing row", own: pgx.ErrNoRows, module: fmt.Errorf("read the thing: %w", pgx.ErrNoRows),
			status: http.StatusNotFound, says: `{"code":"NOT_FOUND","error":"not found"}`},
		{name: "a fault", own: errors.New("the store is gone"), module: errors.New("the store is gone"),
			status: http.StatusInternalServerError, says: `{"code":"INTERNAL","error":"internal server error"}`, logged: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			site := ""
			own := servedWith(t, served, row, "", func(w http.ResponseWriter, r *http.Request) {
				if test.own != nil {
					served.writeHandlerError(w, r, test.own)
					return
				}
				WriteJSON(w, http.StatusCreated, map[string]string{"id": "a & b"})
			})
			module := servedWith(t, served, row, "scratch.comment", func(w http.ResponseWriter, r *http.Request) {
				if _, held := routing.RequestOf(r.Context()); !held {
					t.Error("the request reached the module's handler with no request value")
					return
				}
				if test.module != nil {
					pc, _, line, _ := runtime.Caller(0)
					name := runtime.FuncForPC(pc).Name()
					site = fmt.Sprintf("%s:%d", name[strings.LastIndexByte(name, '/')+1:], line+3)
					routing.WriteError(w, r, test.module)
					return
				}
				routing.WriteJSON(w, http.StatusCreated, map[string]string{"id": "a & b"})
			})
			target := "/api/v1/issues/" + key + "/comments"
			want := dispatchRequest(t, own, http.MethodPost, target, map[string]string{"body": "hello"}, "alice")
			before := logs.Len()
			got := dispatchRequest(t, module, http.MethodPost, target, map[string]string{"body": "hello"}, "alice")
			if want.Code != test.status || !strings.Contains(want.Body.String(), test.says) {
				t.Fatalf("this package's handler answered %d %s, want %d with %s", want.Code, want.Body, test.status, test.says)
			}
			if !sameAnswer(got, want) {
				t.Errorf("the module's handler answered %d %v %q, want this package's %d %v %q",
					got.Code, got.Header(), got.Body, want.Code, want.Header(), want.Body)
			}
			var sites []any
			for _, line := range logtest.JSONLines(t, logs.String()[before:]) {
				if line["msg"] == "dispatch: API handler failed" {
					sites = append(sites, line["site"])
				}
			}
			if test.logged != (len(sites) == 1) || test.logged && sites[0] != site {
				t.Errorf("the module's answer logged a fault at %v, want one only for a fault (%t), at the handler's own call %s", sites, test.logged, site)
			}
		})
	}
}

func TestAHandlerBoundByKeyReadsItsRequestAndItsCaller(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	key := createTestIssue(t, handler, "TEST", "Issue")
	const row = "GET /api/v1/issues/{key}"
	target := "/api/v1/issues/" + key + "?session=ses-1"
	scopeless, person := personalTokenHolding(t, database), personalTokenHolding(t, database, model.ScopePerson)
	session := &model.Actor{Kind: "session", ID: "ses-2"}

	t.Run("the request", func(t *testing.T) {
		read := false
		dispatchRequest(t, servedWith(t, served, row, "scratch.issue", func(_ http.ResponseWriter, r *http.Request) {
			request, held := routing.RequestOf(r.Context())
			if !held {
				return
			}
			read = true
			if request.PathValue("key") != key || request.Version != 1 || request.Headers.Get("X-Dispatch-User") != "alice" || request.Query != nil {
				t.Errorf("the handler read key %q, version %d, user %q and query %v, want %s, 1, alice and no decoder's read",
					request.PathValue("key"), request.Version, request.Headers.Get("X-Dispatch-User"), request.Query, key)
			}
		}), http.MethodGet, target, nil, "alice")
		if !read {
			t.Error("the request reached the module's handler with no request value")
		}
	})

	for _, form := range []struct {
		name   string
		own    func(http.ResponseWriter, *http.Request) (model.Actor, bool)
		module func(routing.Callers) (any, error)
		// The statuses of the browser's, the person token's and the scopeless token's answers.
		statuses [3]int
	}{
		{"the optional caller", func(w http.ResponseWriter, r *http.Request) (model.Actor, bool) {
			actor, _, ok := served.admittedCaller(w, r)
			return actor, ok
		}, func(callers routing.Callers) (any, error) {
			actor, _, err := callers.Optional()
			return actor, err
		}, [3]int{http.StatusOK, http.StatusOK, http.StatusOK}},
		{"the admitted caller", func(w http.ResponseWriter, r *http.Request) (model.Actor, bool) {
			actor, _, ok := served.admittedCaller(w, r)
			return actor, ok
		}, func(callers routing.Callers) (any, error) {
			actor, human, err := callers.Admitted()
			if caller := actor.(model.Actor); human != (caller.Kind == "user" && caller.Credential.TokenID == "") {
				t.Errorf("the admitted caller %+v is a person at a browser: %t", caller, human)
			}
			return actor, err
		}, [3]int{http.StatusOK, http.StatusOK, http.StatusOK}},
		{"the caller a body's session names", func(w http.ResponseWriter, r *http.Request) (model.Actor, bool) {
			return served.requireActor(w, r, session)
		}, func(callers routing.Callers) (any, error) { return callers.From(session) },
			[3]int{http.StatusOK, http.StatusOK, http.StatusOK}},
		{"the caller where the body names no one", func(w http.ResponseWriter, r *http.Request) (model.Actor, bool) {
			return served.requireActor(w, r, nil)
		}, func(callers routing.Callers) (any, error) { return callers.From(nil) },
			[3]int{http.StatusOK, http.StatusBadRequest, http.StatusBadRequest}},
		{"the acting person", served.actingPerson, func(callers routing.Callers) (any, error) { return callers.Person() },
			[3]int{http.StatusOK, http.StatusOK, http.StatusForbidden}},
	} {
		own := servedWith(t, served, row, "", func(w http.ResponseWriter, r *http.Request) {
			if actor, ok := form.own(w, r); ok {
				WriteJSON(w, http.StatusOK, actor)
			}
		})
		module := servedWith(t, served, row, "scratch.issue", func(w http.ResponseWriter, r *http.Request) {
			request, held := routing.RequestOf(r.Context())
			if !held {
				return
			}
			actor, err := form.module(request.Callers)
			if err != nil {
				routing.WriteError(w, r, err)
				return
			}
			routing.WriteJSON(w, http.StatusOK, actor.(model.Actor))
		})
		for index, caller := range []struct{ name, token string }{{"a browser", ""}, {"a person's token", person}, {"a token with no scope", scopeless}} {
			t.Run(form.name+" for "+caller.name, func(t *testing.T) {
				send := func(handler http.Handler) *httptest.ResponseRecorder {
					if caller.token == "" {
						return dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
					}
					return tokenRequest(t, handler, http.MethodGet, target, nil, caller.token, "")
				}
				want, got := send(own), send(module)
				if want.Code != form.statuses[index] {
					t.Fatalf("this package's handler answered %d %s, want %d", want.Code, want.Body, form.statuses[index])
				}
				if !sameAnswer(got, want) {
					t.Errorf("the module's handler answered %d %v %q, want this package's %d %v %q",
						got.Code, got.Header(), got.Body, want.Code, want.Header(), want.Body)
				}
			})
		}
	}
}

func TestTheRequestsViewerIsTheOneItsSightGateRead(t *testing.T) {
	t.Parallel()
	sent := &storetest.SentStatements{}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{store: storetest.SentStore(t, storetest.Open(t), sent)})
	key := createTestIssue(t, handler, "TEST", "Issue")
	var held, afresh []storetest.SentStatement
	dispatchRequest(t, servedWith(t, served, "GET /api/v1/issues/{key}", "scratch.issue", func(_ http.ResponseWriter, r *http.Request) {
		request, _ := routing.RequestOf(r.Context())
		before := sent.StatementCount()
		seen, err := request.Callers.Viewer(r.Context())
		if err != nil {
			t.Errorf("read the viewer: %v", err)
			return
		}
		held = sent.StatementsSince(before)
		caller, _, _ := admittedCallerOf(r)
		before = sent.StatementCount()
		want, err := served.viewerOf(r.Context(), caller)
		if err != nil {
			t.Errorf("read the viewer afresh: %v", err)
			return
		}
		afresh = sent.StatementsSince(before)
		if got, ok := seen.(model.Viewer); !ok || !reflect.DeepEqual(got, want) {
			t.Errorf("the viewer is %+v, want the admitted caller's, %+v", seen, want)
		}
	}), http.MethodGet, "/api/v1/issues/"+key, nil, "alice")
	if len(afresh) == 0 {
		t.Fatal("a viewer read afresh sent no statement, so the count below would show nothing")
	}
	for _, statement := range held {
		if slices.ContainsFunc(afresh, func(read storetest.SentStatement) bool { return read.SQL == statement.SQL }) {
			t.Errorf("the viewer took a statement of its own behind the sight gate, which had read it: %s", statement.SQL)
		}
	}
	if blind := sent.Blind(); len(blind) > 0 {
		t.Errorf("the recorder could not read what the server sent: %v", blind)
	}
}

func TestTheRequestsPrincipalIsItsBrowsersOwn(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name     string
		identity identity.Identity
		person   string
		want     principalRead
	}{
		{"a verified sign-in", &snippetPrincipalIdentity{}, "alice", principalRead{auth.Principal{Issuer: "https://issuer.example", Subject: "alice"}, true, true, nil}},
		{"a sign-in that names no account", &snippetPrincipalIdentity{}, "carol", principalRead{auth.Principal{Issuer: "https://issuer.example", Subject: "carol"}, false, true, nil}},
		{"a deployment that names no principals", identity.HeaderIdentity{}, "alice", principalRead{auth.Principal{}, false, false, nil}},
	} {
		t.Run(test.name, func(t *testing.T) {
			served := &server{deps: Deps{Identity: test.identity}}
			principal, verified, answered, err := served.requestCallers(httptest.NewRequest(http.MethodGet, "/api/scratch", nil)).Principal(test.person)
			if got := (principalRead{principal, verified, answered, err}); got != test.want {
				t.Errorf("the principal of %s is %+v, want %+v", test.person, got, test.want)
			}
		})
	}
}

type principalRead struct {
	principal        any
	verified, served bool
	err              error
}

func TestACallerNoGateAdmittedIsRefused(t *testing.T) {
	t.Parallel()
	callers := (&server{}).requestCallers(httptest.NewRequest(http.MethodGet, "/api/scratch", nil))
	for form, resolve := range map[string]func() error{
		"Admitted": func() error { _, _, err := callers.Admitted(); return err },
		"Viewer":   func() error { _, err := callers.Viewer(t.Context()); return err },
		"From":     func() error { _, err := callers.From(nil); return err },
		"Person":   func() error { _, err := callers.Person(); return err },
	} {
		if err := resolve(); !errors.Is(err, errNoAdmittedCaller) {
			t.Errorf("%s with no admitted caller = %v, want %v", form, err, errNoAdmittedCaller)
		}
	}
}

// TestAModuleLeavesOutAMemberAsThisPackageDoes answers a past time through a handler that names the
// members it leaves out with this package's own function, and through a module's handler that names
// them with routing's. The two get one answer, one report and one end, also for a member named after
// the status.
func TestAModuleLeavesOutAMemberAsThisPackageDoes(t *testing.T) {
	t.Parallel()
	const (
		route    = "GET /api/v1/issues/{key}"
		whole    = `{"route_status":"as it stands now","title":"Name the cut","design_gates":[]}`
		internal = `{"code":"INTERNAL","error":"internal server error"}` + "\n"
	)
	type ending struct {
		code     int
		header   http.Header
		body     string
		problems []string
		aborted  any
	}
	answer := func(handler http.HandlerFunc) (end ending) {
		response := httptest.NewRecorder()
		past := &pastAnswer{
			ResponseWriter: response, route: route, absent: declaredAbsent(route), cut: asof.CutAt(time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)),
			misnamed: func(_, problem string) { end.problems = append(end.problems, problem) },
		}
		defer func() {
			end.aborted = recover()
			end.code, end.header, end.body = response.Code, response.Header(), response.Body.String()
		}()
		past.serve(httptest.NewRequest(http.MethodGet, "/api/v1/issues/ASOA-1", nil), handler)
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
	served := &server{}
	for _, test := range []struct {
		name          string
		before, after []string
		code          int
		body          string
		aborted       any
	}{
		{"named before the status", []string{"/route_status"}, nil, http.StatusOK, `{"title":"Name the cut","design_gates":[]}`, nil},
		{"named after the status, which another member holds", []string{"/route_status"}, []string{"/design_gates"}, http.StatusInternalServerError, internal, nil},
		{"named after the status went out", nil, []string{"/route_status"}, http.StatusOK, "", http.ErrAbortHandler},
	} {
		own := answer(leaving(leaveOut, test.before, test.after))
		if own.code != test.code || own.body != test.body || own.aborted != test.aborted {
			t.Errorf("a member %s: this package's handler ended %+v, want %d %q, aborted by %v", test.name, own, test.code, test.body, test.aborted)
		}
		if module := answer(served.withRequestValue(leaving(routing.LeaveOut, test.before, test.after))); !reflect.DeepEqual(module, own) {
			t.Errorf("a member %s: the module's handler ended %+v, want this package's %+v", test.name, module, own)
		}
	}
	if outside := answer(leaving(routing.LeaveOut, []string{"/route_status"}, nil)); outside.code != http.StatusOK || outside.body != whole {
		t.Errorf("a handler with no request value ended %+v, want its whole answer %q", outside, whole)
	}
}
