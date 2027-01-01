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
	"sync"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

type TourStep struct {
	Method            string
	Pattern           string
	Internal          bool
	Name              string
	Setup             func(t *testing.T, tour *RouteTour) TourRequest
	SetupIsolated     func(t *testing.T, register RegisterServer) (*RouteTour, TourRequest)
	Status            int
	Missing           []TourMissing
	NoCredential      apicode.Code
	ReplayMoves       []string
	NeverKept         bool
	RefusesUndeclared bool
	UndeclaredCode    apicode.Code
	Unowned           bool
	File              string
	Compared          bool
	Outside           bool
	Unserved          string
	Refused           func(body []byte) string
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

// ServeBeside serves rows beside the routes of the tour's server.
func (tour *RouteTour) ServeBeside(rows ...core.RouteRowForTest) {
	tour.Handler = BesideRows(tour.Served, tour.Handler, rows...)
	for _, row := range rows {
		tour.beside = append(tour.beside, requestkit.MountRowForTest(row)...)
	}
}

// Table is the routes of the tour's server and those of ServeBeside.
func (tour *RouteTour) Table() []core.ApiRouteForTest {
	return slices.Concat(ServedRoutes(tour.Served), tour.beside)
}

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
	method := route.Method
	if route.Ref.Entry {
		asked := AtPublicAddress(t, tour.Table(), route, target, request.Body)
		method, target, request.Body = asked.Method, asked.Target, asked.Body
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
	case io.Reader:
		body = sent
	default:
		encoded, err := json.Marshal(sent)
		if err != nil {
			t.Fatalf("encode the request's body: %v", err)
		}
		body = bytes.NewBuffer(encoded)
	}
	sending := httptest.NewRequest(method, target, body)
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
		signed := request.As.Broker.Caller.Signed(t, method, apitest.TestServerURL+target, request.As.Token)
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
	return RecordRouteResponse(tour.Handler, sending)
}

type inMemoryStateReadResponse struct {
	*httptest.ResponseRecorder
}

func (inMemoryStateReadResponse) SetReadDeadline(time.Time) error { return nil }

// RecordRouteResponse serves a fixture request whose body is already available in memory.
func RecordRouteResponse(handler http.Handler, sending *http.Request) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	var writer http.ResponseWriter = response
	if sending.Method == http.MethodPut && strings.HasPrefix(sending.URL.Path, "/api/v2/projects/") &&
		strings.Contains(sending.URL.Path, "/legion/state-reads/") {
		writer = inMemoryStateReadResponse{response}
	}
	handler.ServeHTTP(writer, sending)
	return response
}

func (tour *RouteTour) StepRoute(t *testing.T, step TourStep) core.ApiRouteForTest {
	t.Helper()
	return tour.requireRoute(t, step.Route())
}

// Toured says that the route tour walks a v2 route that uses the decoder or reads its body directly.
// The second-address walk covers alternate addresses of the same row.
func Toured(route core.ApiRouteForTest) bool {
	toured := core.ApiRouteV2BoundForTest(route) || route.Version == core.ApiV2ForTest && route.Columns && route.UnbufferedBody
	return toured && !route.AtSecondAddress() && !MadeUp(route)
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
	mu       sync.Mutex
	Compiler *jsonschema.Compiler
	Compiled map[string]*jsonschema.Schema
	internal *TourContract
}

// At is the document that describes the route of pattern: the one of /api/internal has its own.
func (contract *TourContract) At(pattern string) *TourContract {
	if contract.internal != nil && strings.HasPrefix(pattern, core.InternalPrefix+"/") {
		return contract.internal
	}
	return contract
}

func NewTourContract(t *testing.T) *TourContract {
	t.Helper()
	return NewTourContractOf(t, core.ApiV2ForTest)
}

func NewTourContractOf(t *testing.T, version core.ApiVersionForTest) *TourContract {
	t.Helper()
	return NewDocumentContract(t, api.OpenAPIDocumentPathOfForTest(version))
}

func NewDocumentContract(t *testing.T, path string) *TourContract {
	t.Helper()
	contract, err := loadTourContract(path)
	if err != nil {
		t.Fatal(err)
	}
	return contract
}

// NewTourContractOver takes its document, since the committed one states no route of a module that a
// test composes.
func NewTourContractOver(t *testing.T, document []byte) *TourContract {
	t.Helper()
	contract, err := tourContractOver(api.OpenAPIV2DocumentPath, document)
	if err != nil {
		t.Fatal(err)
	}
	return contract
}

func loadTourContract(path string) (*TourContract, error) {
	document, err := committedOpenAPI[path]()
	if err != nil {
		return nil, fmt.Errorf("read the committed %s: %w", path, err)
	}
	return tourContractOver(path, document)
}

func tourContractOver(path string, document []byte) (*TourContract, error) {
	contract, err := tourContractAt(path, document)
	if err != nil || path != api.OpenAPIV2DocumentPath {
		return contract, err
	}
	contract.internal, err = loadTourContractAt(api.OpenAPIInternalDocumentPath)
	return contract, err
}

func loadTourContractAt(path string) (*TourContract, error) {
	document, err := committedOpenAPI[path]()
	if err != nil {
		return nil, fmt.Errorf("read the committed %s: %w", path, err)
	}
	return tourContractAt(path, document)
}

func tourContractAt(path string, document []byte) (*TourContract, error) {
	location, err := filepath.Abs(filepath.Join("../../..", "..", "..", "..", "..", filepath.FromSlash(path)))
	if err != nil {
		return nil, err
	}
	return TourContractOf(location, document)
}

func TourContractOf(location string, encoded []byte) (*TourContract, error) {
	read, err := jsonschema.UnmarshalJSON(bytes.NewReader(encoded))
	if err != nil {
		return nil, fmt.Errorf("read the document at %s: %w", location, err)
	}
	document, isObject := read.(map[string]any)
	if !isObject {
		return nil, fmt.Errorf("the document at %s is no JSON object", location)
	}
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	if err := compiler.AddResource(location, document); err != nil {
		return nil, fmt.Errorf("load the document at %s: %w", location, err)
	}
	return &TourContract{Location: location, Document: document, Compiler: compiler, Compiled: map[string]*jsonschema.Schema{}}, nil
}

func (contract *TourContract) Hold(t *testing.T, route core.ApiRouteForTest, response *httptest.ResponseRecorder) {
	t.Helper()
	if err := contract.answerHeld(route.Method, route.Pattern, response.Code, response.Header(), response.Body.Bytes(), false); err != nil {
		t.Fatal(err)
	}
}

func (contract *TourContract) answerHeld(method, pattern string, status int, header http.Header, body []byte, refusal bool) error {
	contract = contract.At(pattern)
	operation := apitest.OpenAPIAt(contract.Document, "paths", pattern, strings.ToLower(method))
	at := strconv.Itoa(status)
	declared := apitest.OpenAPIAt(operation, "responses", at)
	if declared == nil && refusal {
		at = "default"
		declared = apitest.OpenAPIAt(operation, "responses", at)
	}
	if declared == nil {
		return fmt.Errorf("%s %s answered %d, a status its operation in the document declares no response of", method, pattern, status)
	}
	content, _ := declared["content"].(map[string]any)
	if content == nil {
		if len(body) > 0 {
			return fmt.Errorf("%s %s answered %d with the body %s, and the document declares none at %s", method, pattern, status, body, at)
		}
		return nil
	}
	mediaType, _, err := mime.ParseMediaType(header.Get("Content-Type"))
	if err != nil {
		return fmt.Errorf("%s %s answered %d under the content type %q, which is no media type: %w", method, pattern, status, header.Get("Content-Type"), err)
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
		return fmt.Errorf("%s %s answered %d as %s, and the document declares %v at %s", method, pattern, status, mediaType, slices.Sorted(maps.Keys(content)), at)
	}
	if _, modelled := named["schema"]; !modelled {
		return nil
	}
	schema, err := contract.CompileAt("paths", pattern, strings.ToLower(method), "responses", at, "content", key, "schema")
	if err != nil {
		return err
	}
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("%s %s answered %d %s, which is no JSON: %w", method, pattern, status, body, err)
	}
	if err := schema.Validate(value); err != nil {
		return fmt.Errorf("the answer of %s %s at %d holds to no schema the document declares at %s:\n%v\nthe answer: %s",
			method, pattern, status, at, err, body)
	}
	return nil
}

func (contract *TourContract) CompileAt(path ...string) (*jsonschema.Schema, error) {
	var pointer strings.Builder
	for _, token := range path {
		pointer.WriteString("/" + url.PathEscape(strings.NewReplacer("~", "~0", "/", "~1").Replace(token)))
	}
	location := contract.Location + "#" + pointer.String()
	contract.mu.Lock()
	defer contract.mu.Unlock()
	if schema, compiled := contract.Compiled[location]; compiled {
		return schema, nil
	}
	schema, err := contract.Compiler.Compile(location)
	if err != nil {
		return nil, fmt.Errorf("compile the document's schema at %s: %w", pointer.String(), err)
	}
	contract.Compiled[location] = schema
	return schema, nil
}

func AwaitRelayAndOutboxIdle(t *testing.T, database *store.Store) {
	t.Helper()
	EnsureRelayBeside(t, database)
	testwait.Until(t, "every delivery intent of the tour settled and every event the outbox can publish now published (the pending intents, the unpublished events)", func() (string, bool) {
		RelayBesideOnce(t, database)
		var intents, events int
		var hold string
		if err := database.Pool.QueryRow(context.Background(), `
			select (select count(*) from delivery_intents where state = 'pending'),
			       (select count(*) from event_delivery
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
