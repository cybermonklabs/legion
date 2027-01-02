package humaserve_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/logtest"
)

type thing struct {
	Name string `json:"name"`
}

type thingOutput struct {
	Status int
	Body   thing
}

func typedThings(failure func() error) []routing.Binding {
	set := routing.NewSet("things", routing.Policy{})
	read := routing.Declare(set, routing.Operation[struct{}, thingOutput]{
		Huma: huma.Operation{Method: http.MethodGet, Path: "/things", Description: "Read the things."},
	})
	return []routing.Binding{routing.Bind(read, func(context.Context, *struct{}) (*thingOutput, error) {
		return nil, failure()
	}, routing.Hooks{}).AtServedAddress()}
}

func generatedThings(handler http.HandlerFunc) []routing.Binding {
	set := routing.NewSet("things", routing.Policy{})
	read := routing.Declare(set, routing.Generated(routing.Operation[struct{}, thingOutput]{
		Huma: huma.Operation{Method: http.MethodGet, Path: "/things", Description: "Read the things."},
	}))
	return []routing.Binding{routing.BindHandler(read, handler, routing.Hooks{}).AtServedAddress()}
}

type depotError struct{ page string }

func (depotError) Error() string { return "the depot asks for a sign-in" }

func writeDepotRefusal(w http.ResponseWriter, _ *http.Request, err error) bool {
	refusal, ok := errors.AsType[depotError](err)
	if !ok {
		return false
	}
	w.Header().Set("Retry-After", "3")
	routing.WriteJSON(w, http.StatusBadGateway, map[string]string{"code": "DEPOT_SIGN_IN", "error": "sign in <there>", "page": refusal.page})
	return true
}

func faultsIn(t *testing.T, logs *logtest.Buffer) []map[string]any {
	t.Helper()
	var faults []map[string]any
	for _, line := range logtest.JSONLines(t, logs.String()) {
		if line["msg"] == "dispatch: API handler failed" {
			faults = append(faults, line)
		}
	}
	return faults
}

// TestATypedHandlersErrorAnswersAsItsOwnWriterDoes returns each kind of error that the server has a
// writer for from a typed handler, which names no writer. The answer is the one that a handler of
// the route table gives by calling that writer: its status, its headers and its bytes, at each
// version.
func TestATypedHandlersErrorAnswersAsItsOwnWriterDoes(t *testing.T) {
	t.Parallel()
	scoped := core.MissingScopeError("things:read", "this credential reads no things")
	for _, test := range []struct {
		name   string
		err    error
		write  func(*core.Server, http.ResponseWriter, *http.Request, error)
		status int
	}{
		{"no identity", fmt.Errorf("resolve the caller: %w", identity.ErrNoIdentity), (*core.Server).WriteAuthenticationError, http.StatusUnauthorized},
		{"sign-in unavailable", identity.ErrSignInUnavailable, (*core.Server).WriteAuthenticationError, http.StatusServiceUnavailable},
		{"the listener refilling", &envoy.RefillingError{RetryAfter: "11"}, (*core.Server).WriteEnvoyError, http.StatusServiceUnavailable},
		{"the listener unavailable", fmt.Errorf("list sessions: %w", envoy.ErrUnavailable), (*core.Server).WriteEnvoyError, http.StatusServiceUnavailable},
		{"an error of the module's own writer", fmt.Errorf("fetch the thing: %w", depotError{page: "/sign-in"}),
			func(_ *core.Server, w http.ResponseWriter, r *http.Request, err error) { writeDepotRefusal(w, r, err) }, http.StatusBadGateway},
		{"the document service refusing", fmt.Errorf("read the document: %w", docs.ErrServiceUnavailable), (*core.Server).WriteHandlerError, http.StatusServiceUnavailable},
		{"a missing row", fmt.Errorf("read the thing: %w", pgx.ErrNoRows), (*core.Server).WriteHandlerError, http.StatusNotFound},
		{"a code that each version names its own way", core.Errorf(apicode.CapExceededTooLarge, "too <%s>", "big"), (*core.Server).WriteHandlerError, http.StatusRequestEntityTooLarge},
		{"a missing scope", scoped, (*core.Server).WriteHandlerError, http.StatusForbidden},
		{"a missing scope with a header of the handler's", huma.ErrorWithHeaders(scoped, http.Header{"Cache-Control": {"no-store"}}),
			func(server *core.Server, w http.ResponseWriter, r *http.Request, err error) {
				w.Header().Set("Cache-Control", "no-store")
				server.WriteHandlerError(w, r, err)
			}, http.StatusForbidden},
		{"a fault", errors.New("connection reset by peer"), (*core.Server).WriteHandlerError, http.StatusInternalServerError},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			server := &core.Server{Deps: core.Deps{Logger: slog.New(slog.DiscardHandler)}}
			for _, served := range []struct {
				name, path  string
				mount       *core.Mount
				contentType string
			}{
				{"/api/v1", "/api/v1/things", &core.Mount{Version: core.ApiV1}, "application/json"},
				{"/api/v2", "/api/v2/things", &core.Mount{Version: core.ApiV2}, "application/json"},
				{"/api/v2 in the problem form", "/api/v2/things", problemMount(), "application/problem+json"},
			} {
				typed := mount(t, server, func(_ routing.OperationFacts, next http.Handler) http.Handler { return atMount(served.mount, next) },
					typedThings(func() error { return test.err }), writeDepotRefusal)
				written, got := httptest.NewRecorder(), httptest.NewRecorder()
				atMount(served.mount, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					test.write(server, w, r, test.err)
				})).ServeHTTP(written, httptest.NewRequest(http.MethodGet, served.path, nil))
				typed.ServeHTTP(got, httptest.NewRequest(http.MethodGet, served.path, nil))
				if stated := written.Header().Get("Content-Type"); written.Code != test.status || stated != served.contentType && test.status != http.StatusBadGateway {
					t.Fatalf("%s: the writer answered %d %s %s, want %d %s", served.name, written.Code, stated, written.Body, test.status, served.contentType)
				}
				if !sameAnswer(got, written) {
					t.Errorf("%s: the typed handler's error answered %d %v %q, want its writer's %d %v %q", served.name,
						got.Code, got.Header(), got.Body, written.Code, written.Header(), written.Body)
				}
			}
		})
	}
}

// TestATypedRefusalNamesItsInputInAProblem refuses one parameter. The problem form of /api/v2 names it
// beside the code, and the plain form is the one that the server's own writer writes.
func TestATypedRefusalNamesItsInputInAProblem(t *testing.T) {
	t.Parallel()
	server := &core.Server{Deps: core.Deps{Logger: slog.New(slog.DiscardHandler)}}
	refusal := core.InputErrorf("color", apicode.InvalidInput, "color is red or blue")
	for _, served := range []struct {
		name, path string
		mount      *core.Mount
		input      string
	}{
		{"/api/v1", "/api/v1/things", &core.Mount{Version: core.ApiV1}, ""},
		{"/api/v2", "/api/v2/things", &core.Mount{Version: core.ApiV2}, ""},
		{"/api/v2 in the problem form", "/api/v2/things", problemMount(), "color"},
	} {
		answer := httptest.NewRecorder()
		mount(t, server, func(_ routing.OperationFacts, next http.Handler) http.Handler { return atMount(served.mount, next) },
			typedThings(func() error { return refusal })).ServeHTTP(answer, httptest.NewRequest(http.MethodGet, served.path, nil))
		var got struct{ Code, Error, Input string }
		if err := json.Unmarshal(answer.Body.Bytes(), &got); err != nil {
			t.Fatalf("%s: decode %q: %v", served.name, answer.Body, err)
		}
		if answer.Code != http.StatusBadRequest || got.Error != "color is red or blue" || got.Input != served.input {
			t.Errorf("%s answered %d %s, want 400 with the input %q", served.name, answer.Code, answer.Body, served.input)
		}
	}
}

// TestAProblemKeepsItsFormFromEachKindOfHandler answers a refusal that states its body whole. The
// request's line names its code, as it does the code of a refusal that the server's writers write.
func TestAProblemKeepsItsFormFromEachKindOfHandler(t *testing.T) {
	t.Parallel()
	const body = `{"type":"about:blank","title":"Conflict","status":409,"detail":"taken","code":"TAKEN","error":"taken"}` + "\n"
	taken := routing.NewProblem(http.StatusConflict, "TAKEN", "taken", json.RawMessage(body), http.Header{"Retry-After": {"3"}}).In(refusalform.V2Problem)
	for kind, operations := range map[string][]routing.Binding{
		"a typed handler":     typedThings(func() error { return taken }),
		"a generated handler": generatedThings(func(w http.ResponseWriter, r *http.Request) { routing.WriteError(w, r, taken) }),
	} {
		answer, logs := httptest.NewRecorder(), &logtest.Buffer{}
		logger := slog.New(slog.NewJSONHandler(logs, nil))
		mount(t, &core.Server{Deps: core.Deps{Logger: logger}}, logged(logger), operations).
			ServeHTTP(answer, httptest.NewRequest(http.MethodGet, "/api/v2/things", nil))
		if answer.Code != http.StatusConflict || answer.Header().Get("Content-Type") != "application/problem+json" ||
			answer.Header().Get("Retry-After") != "3" || answer.Body.String() != body {
			t.Errorf("%s answered %d %v %q, want 409 application/problem+json %q", kind, answer.Code, answer.Header(), answer.Body, body)
		}
		if line := logtest.JSONLines(t, logs.String()); len(line) != 1 || line[0]["msg"] != accesslog.Message || line[0]["code"] != "TAKEN" {
			t.Errorf("%s logged %v, want the request's line with the code TAKEN alone", kind, line)
		}
	}
}

// TestATypedFaultIsLoggedAtItsOperation returns a fault from a typed handler. Huma asks for its
// refusal once the handler has returned, so no frame of the handler is left to name: the one error
// line names the operation as its site, and the route that the access log serves it under.
func TestATypedFaultIsLoggedAtItsOperation(t *testing.T) {
	t.Parallel()
	for path, operation := range map[string]string{"/api/v1/things": "getApiV1Things", "/api/v2/things": "getApiV2Things"} {
		logs := &logtest.Buffer{}
		logger := slog.New(slog.NewJSONHandler(logs, nil))
		server := &core.Server{Deps: core.Deps{Logger: logger}}
		response := httptest.NewRecorder()
		mount(t, server, logged(logger), typedThings(func() error { return errors.New("connection reset by peer") })).
			ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if want := `{"code":"INTERNAL","error":"internal server error"}` + "\n"; response.Code != http.StatusInternalServerError || response.Body.String() != want {
			t.Errorf("GET %s answered %d %q, want 500 %q", path, response.Code, response.Body, want)
		}
		faults := faultsIn(t, logs)
		if len(faults) != 1 || faults[0]["level"] != "ERROR" || faults[0]["site"] != operation || faults[0]["route"] != "GET "+path {
			t.Errorf("GET %s logged the faults %v, want one ERROR line at the site %s of the route GET %s", path, faults, operation, path)
		}
	}
}

// TestAHandlersOwnFaultIsLoggedAtItsCall answers a fault from a handler that writes its own answers:
// the error line names the line of the handler that called routing.WriteError, and none of the
// writers between that call and the log.
func TestAHandlersOwnFaultIsLoggedAtItsCall(t *testing.T) {
	t.Parallel()
	logs := &logtest.Buffer{}
	logger := slog.New(slog.NewJSONHandler(logs, nil))
	site := ""
	response := httptest.NewRecorder()
	mount(t, &core.Server{Deps: core.Deps{Logger: logger}}, logged(logger), generatedThings(func(w http.ResponseWriter, r *http.Request) {
		pc, _, line, _ := runtime.Caller(0)
		name := runtime.FuncForPC(pc).Name()
		site = fmt.Sprintf("%s:%d", name[strings.LastIndexByte(name, '/')+1:], line+3)
		routing.WriteError(w, r, errors.New("the store is gone"))
	})).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v2/things", nil))
	if response.Code != http.StatusInternalServerError {
		t.Errorf("the handler's fault answered %d %s, want 500", response.Code, response.Body)
	}
	if faults := faultsIn(t, logs); len(faults) != 1 || faults[0]["site"] != site || faults[0]["route"] != "GET /api/v2/things" {
		t.Errorf("the handler's fault logged %v, want one line at the handler's own call, %s", faults, site)
	}
}

// TestAnErrorThatHumaMakesIsAFault: Huma's own error states a status and a message and no code, which
// each refusal of the API has, so a handler that returns one answers 500 and the fault is logged.
func TestAnErrorThatHumaMakesIsAFault(t *testing.T) {
	t.Parallel()
	for name, made := range map[string]error{
		"alone":        huma.Error400BadRequest("the colour is missing"),
		"with headers": huma.ErrorWithHeaders(huma.Error400BadRequest("the colour is missing"), http.Header{"Retry-After": {"3"}}),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			logs := &logtest.Buffer{}
			logger := slog.New(slog.NewJSONHandler(logs, nil))
			response := httptest.NewRecorder()
			mount(t, &core.Server{Deps: core.Deps{Logger: logger}}, logged(logger), typedThings(func() error { return made })).
				ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v2/things", nil))
			if response.Code != http.StatusInternalServerError || !strings.Contains(response.Body.String(), `"code":"INTERNAL"`) ||
				strings.Contains(response.Body.String(), "the colour is missing") {
				t.Errorf("Huma's own error answered %d %s, want the server's 500 INTERNAL", response.Code, response.Body)
			}
			if faults := faultsIn(t, logs); len(faults) != 1 || faults[0]["route"] != "GET /api/v2/things" {
				t.Errorf("Huma's own error logged the faults %v, want one of its route", faults)
			}
		})
	}
}

// TestAnErrorAfterTheClientClosedIsNoFault ends each request's context, as net/http does when the
// client goes, before its handler gives the error that this caused. Neither form logs a fault, and
// the request's line reads that the client closed it.
func TestAnErrorAfterTheClientClosedIsNoFault(t *testing.T) {
	t.Parallel()
	closed := fmt.Errorf("read the store: %w", context.Canceled)
	for form, operations := range map[string]func(closeClient func()) []routing.Binding{
		"typed": func(closeClient func()) []routing.Binding {
			return typedThings(func() error {
				closeClient()
				return closed
			})
		},
		"generated": func(closeClient func()) []routing.Binding {
			return generatedThings(func(w http.ResponseWriter, r *http.Request) {
				closeClient()
				routing.WriteError(w, r, closed)
			})
		},
	} {
		t.Run(form, func(t *testing.T) {
			t.Parallel()
			logs := &logtest.Buffer{}
			logger := slog.New(slog.NewJSONHandler(logs, nil))
			ctx, closeClient := context.WithCancel(t.Context())
			defer closeClient()
			mount(t, &core.Server{Deps: core.Deps{Logger: logger}}, logged(logger), operations(closeClient)).
				ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v2/things", nil))
			if faults := faultsIn(t, logs); len(faults) != 0 {
				t.Errorf("the closed request logged the faults %v, want none", faults)
			}
			line, found := logtest.LineWhere(logtest.JSONLines(t, logs.String()), func(line map[string]any) bool { return line["msg"] == accesslog.Message })
			if !found || line["status"] != float64(accesslog.StatusClientClosed) {
				t.Errorf("the closed request's line is %v, want the status %d", line, accesslog.StatusClientClosed)
			}
		})
	}
}
