package humaserve_test

import (
	"context"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/humaserve"
	"github.com/sjawhar/envoy/internal/dispatch/app/humaconfig"
	"github.com/sjawhar/envoy/internal/dispatch/app/scratch/scratchhandlers"
	"github.com/sjawhar/envoy/internal/dispatch/app/scratch/scratchops"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func init() { humaconfig.SetErrors(routing.ErrorOf) }

type layersOf = func(facts routing.OperationFacts, next http.Handler) http.Handler

func mount(t *testing.T, server *core.Server, layers layersOf, operations []routing.Binding, own ...humaserve.OwnWriter) *http.ServeMux {
	t.Helper()
	mux := http.NewServeMux()
	if err := humaserve.Mount(mux, nil, routing.Layer{
		Chain: func(facts routing.OperationFacts, _ routing.Hooks) func(http.Handler) http.Handler {
			return func(next http.Handler) http.Handler { return layers(facts, next) }
		},
		Request: func(r *http.Request, _ routing.OperationFacts) *routing.Request {
			return humaserve.NewRequest(server, r, own...)
		},
		Needs:     func(routing.OperationFacts) routing.HookNeeds { return routing.HookNeeds{} },
		TestHooks: true,
	}, operations); err != nil {
		t.Fatal(err)
	}
	return mux
}

func versioned(facts routing.OperationFacts, next http.Handler) http.Handler {
	return atVersion(versionOf(facts), next)
}

func logged(logger *slog.Logger) layersOf {
	return func(facts routing.OperationFacts, next http.Handler) http.Handler {
		return accesslog.HandlerOn(facts.Huma.Method+" "+facts.Huma.Path, versioned(facts, next), nil, logger, nil)
	}
}

func versionOf(facts routing.OperationFacts) core.ApiVersion {
	if strings.HasPrefix(facts.Huma.Path, "/api/v2/") {
		return core.ApiV2
	}
	return core.ApiV1
}

func atVersion(version core.ApiVersion, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), core.MountKey{}, &core.Mount{Version: version})))
	})
}

func sameAnswer(a, b *httptest.ResponseRecorder) bool {
	return a.Code == b.Code && a.Body.String() == b.Body.String() && maps.EqualFunc(a.Header(), b.Header(), slices.Equal)
}

type sentPaint struct {
	why      string
	name     string
	query    string
	headers  map[string]string
	decoded  *core.V2Request
	status   int
	starting string
}

func sentToEachForm() map[routing.OperationRef][]sentPaint {
	red := scratchops.NewPaint{Name: "red", Finish: scratchops.Finish{Gloss: true}}
	written := func(why string, body any, status int, starting string) sentPaint {
		return sentPaint{why: why, decoded: &core.V2Request{Body: body, BodyRead: true}, status: status, starting: starting}
	}
	const (
		created = `{"name":"red","shade":"","finish":{"gloss":true},"version":`
		unnamed = `{"code":"INVALID_BODY","error":"a paint has a name"}` + "\n"
	)
	return map[routing.OperationRef][]sentPaint{
		scratchops.ReadPaint.Ref(): {
			{why: "a typed read", name: "red%20&%20blue", decoded: &core.V2Request{Query: scratchops.PaintQuery{Shade: "dark"}}, status: http.StatusOK,
				starting: `{"name":"red \u0026 blue","shade":"dark",`},
		},
		scratchops.CreatePaint.Ref(): {
			written("a typed write", red, http.StatusCreated, created),
			written("a typed write that its handler refuses", scratchops.NewPaint{}, http.StatusBadRequest, unnamed),
		},
		scratchops.CreateVarnish.Ref(): {
			written("a generated write", red, http.StatusCreated, created),
			written("a generated write that its handler refuses", scratchops.NewPaint{}, http.StatusBadRequest, unnamed),
		},
		scratchops.ReadPalette.Ref(): {
			{why: "JSON bytes", name: "dusk", decoded: &core.V2Request{Query: scratchops.PaletteQuery{}}, status: http.StatusOK,
				starting: "{ \"hues\": [\"red & <blue>\"] }\n"},
			{why: "a file", name: "dusk", decoded: &core.V2Request{Query: scratchops.PaletteQuery{Download: true}}, status: http.StatusOK,
				starting: "red & <blue>\n"},
			{why: "a missing palette", name: scratchhandlers.Missing, decoded: &core.V2Request{Query: scratchops.PaletteQuery{}}, status: http.StatusNotFound,
				starting: `{"code":"NOT_FOUND",`},
		},
		scratchops.WatchCoats.Ref(): {
			{why: "a stream", name: "red", status: http.StatusOK, starting: "id: 1\ndata: primer\n\nid: 2\ndata: red & <blue>\n\n"},
			{why: "a resumed stream", name: "red", headers: map[string]string{"Last-Event-ID": "2"}, status: http.StatusOK, starting: "id: 3\ndata: varnish\n\n"},
			{why: "a stream of a missing paint", name: scratchhandlers.Missing, status: http.StatusNotFound, starting: `{"code":"NOT_FOUND",`},
		},
		scratchops.ApplyCoat.Ref(): {
			{why: "one arm of a union", decoded: &core.V2Request{
				Query: scratchops.CoatQuery{Tags: []string{"a", "b"}}, Body: scratchops.WetCoat{State: "wet", Name: "red"}, BodyRead: true,
			}, status: http.StatusCreated, starting: `{"state":"wet","name":"red","finish":{"gloss":false},"hours":0,"tags":["a","b"],`},
			{why: "the other arm, refused", decoded: &core.V2Request{
				Query: scratchops.CoatQuery{}, Body: scratchops.DryCoat{State: "dry", Hours: -1}, BodyRead: true,
			}, status: http.StatusBadRequest, starting: `{"code":"INVALID_BODY",`},
		},
		scratchops.ListPaints.Ref(): {
			{why: "a list", decoded: &core.V2Request{Query: scratchops.ListPaintsQuery{Limit: 2, Sort: routing.QuerySort{Field: "name"}}}, status: http.StatusOK,
				starting: `{"items":[{"name":"ACME blue","shade":"light","issue":"ACME-2"},{"name":"ACME green",`},
		},
		scratchops.AddSwatch.Ref(): {
			{why: "an upload of a file", decoded: &core.V2Request{
				Body: scratchops.NewSwatch{Name: "dusk"}, BodyRead: true,
				File: &routing.UploadFile{Name: "dusk.txt", ContentType: "text/plain", Content: []byte("red")},
			}, status: http.StatusCreated, starting: `{"name":"dusk","file_name":"dusk.txt","content_type":"text/plain","content":"cmVk",`},
			written("an upload with no file", scratchops.NewSwatch{Name: "dusk"}, http.StatusBadRequest, `{"code":"INVALID_BODY",`),
		},
		scratchops.ReadDrying.Ref(): {
			{why: "a read with its own reader", query: "?hours=1.5&colour=red", status: http.StatusOK, starting: `{"hours":1.5,"issue":null}`},
			{why: "a read that its reader refuses", query: "?hours=soon", status: http.StatusBadRequest, starting: `{"code":"INVALID_QUERY",`},
		},
		scratchops.RecallPaint.Ref(): {
			{why: "the present", decoded: &core.V2Request{Query: scratchops.RecallQuery{}}, status: http.StatusOK,
				starting: `{"name":"ACME red","at":"","viewers":2}`},
		},
		scratchops.StripPaints.Ref(): {
			{why: "a test hook", status: http.StatusOK, starting: `{"name":"bare",`},
		},
	}
}

// TestEachFormAnswersAsItsRowDoes serves each operation of the scratch module through Mount, and
// the same operation as the handler that a row of the route table would have. The two answer one
// request alike at both versions: its status, its headers and its bytes.
func TestEachFormAnswersAsItsRowDoes(t *testing.T) {
	t.Parallel()
	server := &core.Server{}
	forms := scratchhandlers.Forms(routing.Hooks{})
	operations := mount(t, server, func(facts routing.OperationFacts, next http.Handler) http.Handler {
		unversioned := facts
		unversioned.Huma.Path = facts.Ref.Path
		route, served := humaserve.RouteAt(unversioned, versionOf(facts))
		if !served {
			t.Errorf("%s %s is mounted, and RouteAt serves it at no such version", facts.Huma.Method, facts.Huma.Path)
		}
		return versioned(facts, humaserve.Handler(route, facts, next))
	}, scratchhandlers.Bindings(routing.Hooks{}))
	rows := http.NewServeMux()
	each := sentToEachForm()
	alice := core.ResolvedCaller{Actor: model.Actor{Kind: "user", ID: "alice", Credential: &model.Credential{Scopes: []string{model.ScopePerson}}}, Human: true}

	for _, form := range forms {
		facts := form.Binding.Facts()
		if len(each[facts.Ref]) == 0 {
			t.Errorf("no request is sent to %s %s", facts.Ref.Method, facts.Ref.Path)
		}
		for _, version := range []core.ApiVersion{core.ApiV1, core.ApiV2} {
			registered, served := facts.Registration(int(version))
			if !served {
				t.Fatalf("%s %s is not served at version %d", facts.Ref.Method, facts.Ref.Path, version)
			}
			rows.Handle(registered.Method+" "+registered.Path, atVersion(version, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				form.Row(w, r.WithContext(routing.WithRequest(r.Context(), humaserve.NewRequest(server, r))))
			})))
			for _, sent := range each[facts.Ref] {
				answer := func(handler http.Handler) *httptest.ResponseRecorder {
					path := strings.NewReplacer("{name}", sent.name, "{key}", "ACME").Replace(registered.Path)
					request := core.AdmitCaller(httptest.NewRequest(registered.Method, path+sent.query, nil), alice)
					for name, value := range sent.headers {
						request.Header.Set(name, value)
					}
					if sent.decoded != nil {
						request = request.WithContext(context.WithValue(request.Context(), core.V2RequestKey{}, sent.decoded))
					}
					response := httptest.NewRecorder()
					handler.ServeHTTP(response, request)
					return response
				}
				row, operation := answer(rows), answer(operations)
				if row.Code != sent.status || !strings.HasPrefix(row.Body.String(), sent.starting) {
					t.Errorf("%s at version %d: the row answered %d %q, want %d and a body that starts with %q",
						sent.why, version, row.Code, row.Body, sent.status, sent.starting)
				}
				if !sameAnswer(operation, row) {
					t.Errorf("%s at version %d: the operation answered %d %v %q, and its row %d %v %q", sent.why, version,
						operation.Code, operation.Header(), operation.Body, row.Code, row.Header(), row.Body)
				}
				if refused := facts.Ref == scratchops.CreatePaint.Ref() && sent.status == http.StatusBadRequest; refused && operation.Header().Get("Cache-Control") != "no-store" {
					t.Errorf("%s at version %d answered the headers %v, want the Cache-Control that its handler gave", sent.why, version, operation.Header())
				}
			}
		}
	}
}

// TestMountRefusesABindingThatLacksAHook gives an operation whose policy reads a hook a binding with
// none: the server does not start with it, and serves nothing of it.
func TestMountRefusesABindingThatLacksAHook(t *testing.T) {
	t.Parallel()
	set := routing.NewSet("things", routing.Policy{})
	read := routing.Declare(set, routing.Operation[routing.In[struct{}, struct{}], thingOutput]{
		Huma: huma.Operation{Method: http.MethodGet, Path: "/things", Description: "Read the things."},
	})
	mux := http.NewServeMux()
	err := humaserve.Mount(mux, nil, routing.Layer{
		Needs: func(routing.OperationFacts) routing.HookNeeds { return routing.HookNeeds{Project: true} },
	}, []routing.Binding{routing.Bind(read, func(context.Context, *routing.In[struct{}, struct{}]) (*thingOutput, error) {
		return &thingOutput{Status: http.StatusOK}, nil
	}, routing.Hooks{})})
	if err == nil || !strings.Contains(err.Error(), "GET /things") || !strings.Contains(err.Error(), "the Project hook") {
		t.Errorf("Mount answered %v, want a refusal that names the operation and the Project hook", err)
	}
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/things", nil))
	if response.Code != http.StatusNotFound {
		t.Errorf("the mux answers the refused operation %d, want it not served", response.Code)
	}
}
