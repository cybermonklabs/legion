package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type PageQuery = routing.PageQuery

type V2Request struct {
	Query     any                        `json:"-" dispatch:"private"`
	Values    map[string][]string        `json:"-" dispatch:"private"`
	Page      *keyset.Page               `json:"-" dispatch:"private"`
	Body      any                        `json:"-" dispatch:"private"`
	BodyRead  bool                       `json:"-" dispatch:"private"`
	Delegated bool                       `json:"-" dispatch:"private"`
	Members   map[string]json.RawMessage `json:"-" dispatch:"private"`
	Raw       []byte                     `json:"-" dispatch:"private"`
	File      *routing.UploadFile        `json:"-" dispatch:"private"`
}

type V2RequestKey struct{}

func DecodedV2(r *http.Request) (*V2Request, bool) {
	decoded, ok := r.Context().Value(V2RequestKey{}).(*V2Request)
	return decoded, ok
}

func V2Query[T any](r *http.Request) T {
	decoded, ok := DecodedV2(r)
	if !ok {
		panic(fmt.Sprintf("v2Query[%T]: the decoder read no query of %s %s: only the handler of a route it reads reads one", *new(T), r.Method, r.Pattern))
	}
	query, ok := decoded.Query.(T)
	if !ok {
		panic(fmt.Sprintf("v2Query[%T]: the row of %s %s declares its query as %T", *new(T), r.Method, r.Pattern, decoded.Query))
	}
	return query
}

func V2Body[T any](r *http.Request) T {
	body, ok := V2BodyArm(r).(T)
	if !ok {
		panic(fmt.Sprintf("v2Body[%T]: the body of this request to %s %s was decoded as %T", *new(T), r.Method, r.Pattern, V2BodyArm(r)))
	}
	return body
}

func V2BodyArm(r *http.Request) any {
	decoded, ok := DecodedV2(r)
	if !ok || !decoded.BodyRead {
		panic(fmt.Sprintf("v2BodyArm: the decoder read no body of %s %s: only a route it reads that declares one has one", r.Method, r.Pattern))
	}
	return decoded.Body
}

func V2BodyBytes(r *http.Request) []byte {
	decoded, ok := DecodedV2(r)
	if !ok || !decoded.BodyRead {
		panic(fmt.Sprintf("v2BodyBytes: the decoder read no body of %s %s", r.Method, r.Pattern))
	}
	return decoded.Raw
}

func RequestSession(r *http.Request) string {
	return strings.TrimSpace(RequestSessionSent(r))
}

func RequestSessionSent(r *http.Request) string {
	if request, decoded := DecodedV2(r); decoded {
		return request.SessionSent()
	}
	return r.URL.Query().Get("session")
}

func (request *V2Request) SessionSent() string {
	if values := request.Values["session"]; len(values) > 0 {
		return values[0]
	}
	return ""
}

func (route ApiRoute) V2Bound() bool {
	return route.Version == ApiV2 && route.Decoded()
}

func (route ApiRoute) Decoded() bool {
	return route.Columns && !route.Undecoded
}

func init() {
	maps.Copy(routing.ClosedSets, map[string][]string{
		"issue_status":     model.IssueStatuses,
		"ask_state":        pmdoc.AskStateChoices,
		"ask_state_or_all": slices.Concat(pmdoc.AskStateChoices, []string{asks.StateAll}),
		"all_or_ask_state": slices.Concat([]string{asks.StateAll}, pmdoc.AskStateChoices),
		"urgency":          pmdoc.AskUrgencyChoices,
		"urgency_filter":   slices.Concat(pmdoc.AskUrgencyChoices, []string{routing.QueryNone}),
		"held_reason":      model.HeldMessageReasons,
	})
}

var v2QuerySchemas sync.Map // reflect.Type -> func() (QuerySchema, error)

func V2QuerySchemaFor(typ reflect.Type) (routing.QuerySchema, error) {
	if typ == nil {
		return routing.QuerySchema{}, nil
	}
	schema, ok := v2QuerySchemas.Load(typ)
	if !ok {
		schema, _ = v2QuerySchemas.LoadOrStore(typ, sync.OnceValues(func() (routing.QuerySchema, error) {
			return routing.CompileQuery(typ)
		}))
	}
	return schema.(func() (routing.QuerySchema, error))()
}

func CompileV2Query(query any) (routing.QuerySchema, error) {
	return V2QuerySchemaFor(reflect.TypeOf(query))
}

func JsonContentTypeRefusal(r *http.Request) *apicode.Refused {
	contentType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || (contentType != "application/json" && !strings.HasSuffix(contentType, "+json")) {
		return Errorf(apicode.JSONContentType, "JSON mutations require Content-Type application/json")
	}
	return nil
}

func ReadBounded(r *http.Request, limit routing.BodyLimit) ([]byte, error) {
	data, err := io.ReadAll(http.MaxBytesReader(MaxBytesDiscarder{}, r.Body, limit.Bytes))
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		return nil, BodyLimitRefusal(limit)
	case err != nil:
		return nil, UnreadableBody(r, err)
	}
	return data, nil
}

type cutParametersKey struct{}

// WithCutParameters notes on a request the parameters that a route with cases took out of its
// query, so the entry that answers it can still name the query that was sent.
func WithCutParameters(r *http.Request, cut url.Values) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), cutParametersKey{}, cut))
}

// SentQuery is the query of a request as its sender wrote it, which a list keeps in the address of
// its next page and in the digest of its filters. The query that the handler decodes lacks what a
// route with cases took out of it to choose the case, such as the issue that a list is of.
func SentQuery(r *http.Request) url.Values {
	query := r.URL.Query()
	if decoded, ok := DecodedV2(r); ok {
		query = decoded.Values
	}
	cut, _ := r.Context().Value(cutParametersKey{}).(url.Values)
	if len(cut) == 0 {
		return query
	}
	sent := maps.Clone(query)
	if sent == nil {
		sent = url.Values{}
	}
	maps.Copy(sent, cut)
	return sent
}
