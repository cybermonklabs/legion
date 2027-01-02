package humaserve_test

import (
	"context"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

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
	if err := routing.Compose(humaconfig.API(mux, humaconfig.New(routing.NewRegistry(nil))), routing.Layer{
		Chain: func(facts routing.OperationFacts) func(http.Handler) http.Handler {
			return func(next http.Handler) http.Handler { return layers(facts, next) }
		},
		Request:   func(r *http.Request) *routing.Request { return humaserve.NewRequest(server, r, own...) },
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
	return atMount(&core.Mount{Version: version}, next)
}

func atMount(mount *core.Mount, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), core.MountKey{}, mount)))
	})
}

func problemMount() *core.Mount {
	var route core.ApiRoute
	route.Version, route.Columns = core.ApiV2, true
	return &core.Mount{Version: core.ApiV2, Route: &route}
}

func sameAnswer(a, b *httptest.ResponseRecorder) bool {
	return a.Code == b.Code && a.Body.String() == b.Body.String() && maps.EqualFunc(a.Header(), b.Header(), slices.Equal)
}

// sentPaint is a request as the server's decoder leaves it: query is decoded where the decoder reads it.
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
			{why: "a typed read", name: "red%20&%20blue", query: "?shade=dark", status: http.StatusOK,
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
			{why: "JSON bytes", name: "dusk", status: http.StatusOK,
				starting: "{ \"hues\": [\"red & <blue>\"] }\n"},
			{why: "a file", name: "dusk", query: "?download=true", status: http.StatusOK,
				starting: "red & <blue>\n"},
			{why: "a missing palette", name: scratchhandlers.Missing, status: http.StatusNotFound,
				starting: `{"code":"NOT_FOUND",`},
		},
		scratchops.WatchCoats.Ref(): {
			{why: "a stream", name: "red", status: http.StatusOK, starting: "id: 1\ndata: primer\n\nid: 2\ndata: red & <blue>\n\n"},
			{why: "a resumed stream", name: "red", headers: map[string]string{"Last-Event-ID": "2"}, status: http.StatusOK, starting: "id: 3\ndata: varnish\n\n"},
			{why: "a stream of a missing paint", name: scratchhandlers.Missing, status: http.StatusNotFound, starting: `{"code":"NOT_FOUND",`},
		},
		scratchops.ApplyCoat.Ref(): {
			{why: "one arm of a union", query: "?tags=a,b", decoded: &core.V2Request{
				Body: scratchops.WetCoat{State: "wet", Name: "red"}, BodyRead: true,
			}, status: http.StatusCreated, starting: `{"state":"wet","name":"red","finish":{"gloss":false},"hours":0,"tags":["a","b"],`},
			{why: "the other arm, refused", decoded: &core.V2Request{
				Body: scratchops.DryCoat{State: "dry", Hours: -1}, BodyRead: true,
			}, status: http.StatusBadRequest, starting: `{"code":"INVALID_BODY",`},
		},
		scratchops.ListPaints.Ref(): {
			{why: "a list", status: http.StatusOK,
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
			{why: "the present", status: http.StatusOK,
				starting: `{"name":"ACME red","at":"","viewers":2}`},
		},
		scratchops.OrderPaint.Ref(): {
			written("a write that can be tried", scratchops.NewOrder{Paint: "red"}, http.StatusOK, `{"paint":"red","stored":`),
		},
		scratchops.StripPaints.Ref(): {
			{why: "a test hook", status: http.StatusOK, starting: `{"name":"bare",`},
		},
	}
}

func decodedQuery(t *testing.T, facts routing.OperationFacts, r *http.Request) any {
	t.Helper()
	if facts.Query == nil || facts.Policy.Undecoded {
		return nil
	}
	schema, err := routing.CompileQuery(reflect.TypeOf(facts.Query))
	if err != nil {
		t.Fatal(err)
	}
	given, value := r.URL.Query(), reflect.New(schema.Type).Elem()
	for _, field := range schema.Fields {
		if _, refusal := field.Decode(given[field.Key], given.Has(field.Key), value.FieldByIndex(field.Index), facts.Policy.List); refusal != nil {
			t.Fatal(refusal)
		}
	}
	return value.Interface()
}

// TestEachFormAnswersAsItsRowDoes serves each operation of the scratch module that a row could serve on
// Huma, and the same operation as the handler that the row would have. The two answer one request alike
// at both versions: its status, its headers and its bytes.
func TestEachFormAnswersAsItsRowDoes(t *testing.T) {
	t.Parallel()
	server := &core.Server{}
	forms := slices.DeleteFunc(scratchhandlers.Forms(routing.Hooks{}), func(form scratchhandlers.Form) bool { return form.Row == nil })
	bindings := make([]routing.Binding, len(forms))
	for index, form := range forms {
		bindings[index] = form.Binding.AtServedAddress()
	}
	operations := mount(t, server, func(facts routing.OperationFacts, next http.Handler) http.Handler {
		unversioned := facts
		unversioned.Huma.Path = facts.Ref.Path
		route, served := humaserve.RouteAt(unversioned, versionOf(facts))
		if !served {
			t.Errorf("%s %s is mounted, and RouteAt serves it at no such version", facts.Huma.Method, facts.Huma.Path)
		}
		return versioned(facts, humaserve.Handler(route, facts, next))
	}, bindings)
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
					decoded := core.V2Request{}
					if sent.decoded != nil {
						decoded = *sent.decoded
					}
					decoded.Query = decodedQuery(t, facts, request)
					request = request.WithContext(context.WithValue(request.Context(), core.V2RequestKey{}, &decoded))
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
