//go:build testhooks

package testserver

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

type TourStep struct {
	Method            string
	Pattern           string
	Name              string
	Setup             func(t *testing.T, tour *RouteTour) TourRequest
	SetupIsolated     func(t *testing.T) (*RouteTour, TourRequest)
	Status            int
	Missing           []TourMissing
	NoCredential      apicode.Code
	ReplayMoves       []string
	RefusesUndeclared bool
	UndeclaredCode    apicode.Code
	Unowned           bool
	File              string
	Compared          bool
}

type TourRequest struct {
	Path   map[string]string
	Query  url.Values
	Body   any
	As     TourCaller
	Key    string
	Header http.Header
}

type TourMissing struct {
	Param string
	Value string
	Code  apicode.Code
	As    func(*testing.T, *RouteTour, string) TourCaller
}

func (missing TourMissing) Naming(t *testing.T, tour *RouteTour, route core.ApiRouteForTest, request TourRequest) TourRequest {
	t.Helper()
	request.Path = maps.Clone(request.Path)
	request.Path[missing.Param] = missing.Value
	if missing.As != nil {
		request.As = missing.As(t, tour, missing.Value)
	}
	if body, ok := request.Body.(map[string]any); ok && JudgesItsWriterByBody(route.Caller.Kind) && missing.Param == "key" {
		body = maps.Clone(body)
		body["actor"] = map[string]any{"kind": "session", "id": core.LegionDaemonSessionOfForTest(missing.Value)}
		request.Body = body
	}
	return request
}

func JudgesItsWriterByBody(kind routing.CallerKind) bool {
	switch kind {
	case routing.CallerLegionDaemon, routing.CallerRoleHolderDaemon, routing.CallerStepWriter, routing.CallerIssuePlan:
		return true
	}
	return false
}

type TourCaller struct {
	Login  string
	Token  string
	Broker *BrokerCaller
	Cookie *http.Cookie
}

func TourPerson(login string) TourCaller { return TourCaller{Login: login} }

func TourBearer(token string) TourCaller { return TourCaller{Token: token} }

func (tour *RouteTour) Send(t *testing.T, route core.ApiRouteForTest, request TourRequest, key string) *httptest.ResponseRecorder {
	t.Helper()
	return tour.Serve(tour.Request(t, route, request, key))
}

func (tour *RouteTour) Request(t *testing.T, route core.ApiRouteForTest, request TourRequest, key string) *http.Request {
	t.Helper()
	target := route.Pattern
	for _, name := range routing.PatternWildcards(route.Pattern) {
		value, named := request.Path[name]
		if !named {
			t.Fatalf("the request names no {%s} of %s", name, route.Pattern)
		}
		target = strings.Replace(target, "{"+name+"}", url.PathEscape(value), 1)
		target = strings.Replace(target, "{"+name+"...}", value, 1)
	}
	if len(request.Query) > 0 {
		target += "?" + request.Query.Encode()
	}
	var body io.Reader
	contentType := "application/json"
	switch sent := request.Body.(type) {
	case nil:
	case apitest.TourUpload:
		upload, uploadType, err := apitest.MultipartUpload(sent.Fields, sent.Filename, sent.ContentType, sent.Content)
		if err != nil {
			t.Fatal(err)
		}
		body, contentType = upload, uploadType
	default:
		encoded, err := json.Marshal(sent)
		if err != nil {
			t.Fatalf("encode the request's body: %v", err)
		}
		body = bytes.NewBuffer(encoded)
	}
	sending := httptest.NewRequest(route.Method, target, body)
	sending.Header.Set("Content-Type", contentType)
	for name, values := range request.Header {
		for _, value := range values {
			sending.Header.Add(name, value)
		}
	}
	if request.As.Login != "" {
		sending.Header.Set("X-Dispatch-User", request.As.Login)
	}
	if request.As.Cookie != nil {
		sending.AddCookie(request.As.Cookie)
	}
	switch {
	case request.As.Token != "" && request.As.Broker != nil:
		signed := request.As.Broker.Caller.Signed(t, route.Method, apitest.TestServerURL+target, request.As.Token)
		sending.Header.Set("Authorization", signed.Header.Get("Authorization"))
		sending.Header.Set("DPoP", signed.Header.Get("DPoP"))
	case request.As.Token != "":
		sending.Header.Set("Authorization", "Bearer "+request.As.Token)
	}
	if key := cmp.Or(key, request.Key); key != "" {
		sending.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	return sending
}

func (tour *RouteTour) Serve(sending *http.Request) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	tour.Handler.ServeHTTP(response, sending)
	return response
}

func (tour *RouteTour) StepRoute(t *testing.T, step TourStep) core.ApiRouteForTest {
	t.Helper()
	return tour.RequireMounted(t, step.Method, step.Pattern)
}

func v2BoundRoutes(table []core.ApiRouteForTest) map[string]core.ApiRouteForTest {
	routes := map[string]core.ApiRouteForTest{}
	for _, route := range table {
		if core.ApiRouteV2BoundForTest(route) {
			routes[route.Method+" "+route.Pattern] = route
		}
	}
	return routes
}

func DeclaredQueryKeys(route core.ApiRouteForTest) []string {
	keys := []string{}
	if !route.NoSession {
		keys = append(keys, "session")
	}
	var collect func(typ reflect.Type)
	collect = func(typ reflect.Type) {
		for index := range typ.NumField() {
			field := typ.Field(index)
			tag, tagged := field.Tag.Lookup("query")
			if field.Anonymous && !tagged && field.Type.Kind() == reflect.Struct {
				collect(field.Type)
				continue
			}
			if key, _, _ := strings.Cut(tag, ","); tagged {
				keys = append(keys, key)
			}
		}
	}
	if route.Query != nil {
		collect(reflect.TypeOf(route.Query))
	}
	slices.Sort(keys)
	return keys
}

type TourContract struct {
	Location string
	Document map[string]any
	Compiler *jsonschema.Compiler
	Compiled map[string]*jsonschema.Schema
}

func NewTourContract(t *testing.T) *TourContract {
	t.Helper()
	return NewTourContractOver(t, CommittedOpenAPIOf(t, core.ApiV2ForTest))
}

// NewTourContractOver takes its document, since the committed one states no route of a module that a
// test composes.
func NewTourContractOver(t *testing.T, rendered []byte) *TourContract {
	t.Helper()
	location, err := filepath.Abs(filepath.Join("../../..", "..", "..", "..", "..", filepath.FromSlash(api.OpenAPIV2DocumentPath)))
	if err != nil {
		t.Fatal(err)
	}
	read, err := jsonschema.UnmarshalJSON(bytes.NewReader(rendered))
	if err != nil {
		t.Fatalf("read the /api/v2 document: %v", err)
	}
	document, isObject := read.(map[string]any)
	if !isObject {
		t.Fatalf("the /api/v2 document is no JSON object")
	}
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	if err := compiler.AddResource(location, document); err != nil {
		t.Fatalf("load the /api/v2 document: %v", err)
	}
	return &TourContract{Location: location, Document: document, Compiler: compiler, Compiled: map[string]*jsonschema.Schema{}}
}

func (contract *TourContract) Hold(t *testing.T, route core.ApiRouteForTest, response *httptest.ResponseRecorder) {
	t.Helper()
	method, status := strings.ToLower(route.Method), strconv.Itoa(response.Code)
	declared := apitest.OpenAPIAt(contract.Document, "paths", route.Pattern, method, "responses", status)
	if declared == nil {
		t.Fatalf("answered %s, a status the document declares no response of %s %s at", status, route.Method, route.Pattern)
	}
	body := response.Body.Bytes()
	content, _ := declared["content"].(map[string]any)
	if content == nil {
		if len(body) > 0 {
			t.Fatalf("answered %s with the body %s, and the document declares none at that status", status, body)
		}
		return
	}
	mediaType, _, err := mime.ParseMediaType(response.Header().Get("Content-Type"))
	if err != nil {
		t.Fatalf("answered %s under the content type %q, which is no media type: %v", status, response.Header().Get("Content-Type"), err)
	}
	key := ""
	for _, candidate := range []string{mediaType, strings.SplitN(mediaType, "/", 2)[0] + "/*", "*/*"} {
		if _, declared := content[candidate]; declared {
			key = candidate
			break
		}
	}
	named, held := content[key].(map[string]any)
	if !held {
		t.Fatalf("answered %s as %s, and the document declares %v at that status", status, mediaType, slices.Sorted(maps.Keys(content)))
	}
	if _, modelled := named["schema"]; !modelled {
		return
	}
	schema := contract.SchemaAt(t, "paths", route.Pattern, method, "responses", status, "content", key, "schema")
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(body))
	if err != nil {
		t.Fatalf("answered %s %s, which is no JSON: %v", status, body, err)
	}
	if err := schema.Validate(value); err != nil {
		t.Errorf("the answer of %s %s at %s holds to no schema the document declares there:\n%v\nthe answer: %s",
			route.Method, route.Pattern, status, err, body)
	}
}

func (contract *TourContract) SchemaAt(t *testing.T, path ...string) *jsonschema.Schema {
	t.Helper()
	var pointer strings.Builder
	for _, token := range path {
		pointer.WriteString("/" + url.PathEscape(strings.NewReplacer("~", "~0", "/", "~1").Replace(token)))
	}
	location := contract.Location + "#" + pointer.String()
	if schema, compiled := contract.Compiled[location]; compiled {
		return schema
	}
	schema, err := contract.Compiler.Compile(location)
	if err != nil {
		t.Fatalf("compile the document's schema at %s: %v", pointer.String(), err)
	}
	contract.Compiled[location] = schema
	return schema
}

func AwaitRelayAndOutboxIdle(t *testing.T, database *store.Store) {
	t.Helper()
	EnsureRelayBeside(t, database)
	testwait.Until(t, "every delivery intent of the tour settled and every event the outbox can publish now published (the pending intents, the unpublished events)", func() (string, bool) {
		var intents, events int
		var hold string
		if err := database.Pool.QueryRow(context.Background(), `
			select (select count(*) from delivery_intents where state = 'pending'),
			       (select count(*) from events
			        where published_at is null
			          and (payload ->> 'pending') is distinct from 'true'
			          and (next_attempt_at is null or next_attempt_at <= now())),
			       coalesce((select format('%s until %s (database now %s)', holder, expires_at, now())
			                 from duty_holds where name = 'dispatch-outbox'), 'none')
		`).Scan(&intents, &events, &hold); err != nil {
			t.Fatalf("count the pending delivery intents and the unpublished events: %v", err)
		}
		return fmt.Sprintf("%d intents, %d events, publisher hold %s", intents, events, hold), intents == 0 && events == 0
	})
}
