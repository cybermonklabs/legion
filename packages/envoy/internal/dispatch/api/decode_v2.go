package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

type pageQuery struct {
	Limit  int `query:"limit"`
	Offset int `query:"offset"`
}

const (
	DefaultListLimit = 50
	MaxListLimit     = 200
)

type QueryFilter[T any] struct {
	Set   bool
	None  bool
	Value T
}

const QueryNone = "none"

func (filter *QueryFilter[T]) FilterParts() (set, none *bool, value reflect.Value) {
	return &filter.Set, &filter.None, reflect.ValueOf(&filter.Value).Elem()
}

type queryFilterParts interface {
	FilterParts() (set, none *bool, value reflect.Value)
}

type QuerySort struct {
	Field      string
	Descending bool
}

const uploadFilePart = "file"

type uploadFile struct {
	Name        string
	ContentType string
	Content     []byte
}

type v2Request struct {
	query     any
	values    map[string][]string
	body      any
	bodyRead  bool
	delegated bool
	members   map[string]json.RawMessage
	raw       []byte
	file      *uploadFile
}

type v2RequestKey struct{}

func decodedV2(r *http.Request) (*v2Request, bool) {
	decoded, ok := r.Context().Value(v2RequestKey{}).(*v2Request)
	return decoded, ok
}

func withDecodedV2(r *http.Request, decoded *v2Request) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), v2RequestKey{}, decoded))
}

func markedDelegated(r *http.Request) *http.Request {
	marked := &v2Request{}
	if read, ok := decodedV2(r); ok {
		copied := *read
		marked = &copied
	}
	marked.delegated = true
	return withDecodedV2(r, marked)
}

func v2Query[T any](r *http.Request) T {
	decoded, ok := decodedV2(r)
	if !ok {
		panic(fmt.Sprintf("v2Query[%T]: the decoder read no query of %s %s: only the handler of a route it reads reads one", *new(T), r.Method, r.Pattern))
	}
	query, ok := decoded.query.(T)
	if !ok {
		panic(fmt.Sprintf("v2Query[%T]: the row of %s %s declares its query as %T", *new(T), r.Method, r.Pattern, decoded.query))
	}
	return query
}

func v2QueryValues(r *http.Request) url.Values {
	decoded, ok := decodedV2(r)
	if !ok {
		panic(fmt.Sprintf("v2QueryValues: the decoder read no query of %s %s: only the handler of a route it reads reads one", r.Method, r.Pattern))
	}
	return decoded.values
}

func v2Body[T any](r *http.Request) T {
	body, ok := v2BodyArm(r).(T)
	if !ok {
		panic(fmt.Sprintf("v2Body[%T]: the body of this request to %s %s was decoded as %T", *new(T), r.Method, r.Pattern, v2BodyArm(r)))
	}
	return body
}

func v2BodyArm(r *http.Request) any {
	decoded, ok := decodedV2(r)
	if !ok || !decoded.bodyRead {
		panic(fmt.Sprintf("v2BodyArm: the decoder read no body of %s %s: only a route it reads that declares one has one", r.Method, r.Pattern))
	}
	return decoded.body
}

func v2BodyBytes(r *http.Request) []byte {
	decoded, ok := decodedV2(r)
	if !ok || !decoded.bodyRead {
		panic(fmt.Sprintf("v2BodyBytes: the decoder read no body of %s %s", r.Method, r.Pattern))
	}
	return decoded.raw
}

func v2Upload(r *http.Request) *uploadFile {
	decoded, ok := decodedV2(r)
	if !ok || !decoded.bodyRead {
		panic(fmt.Sprintf("v2Upload: the decoder read no upload of %s %s", r.Method, r.Pattern))
	}
	return decoded.file
}

func requestSession(r *http.Request) string {
	return strings.TrimSpace(requestSessionSent(r))
}

func requestSessionSent(r *http.Request) string {
	if request, decoded := decodedV2(r); decoded {
		return request.sessionSent()
	}
	return r.URL.Query().Get("session")
}

func (request *v2Request) sessionSent() string {
	if values := request.values["session"]; len(values) > 0 {
		return values[0]
	}
	return ""
}

func (route apiRoute) v2Bound() bool {
	return route.Version == apiV2 && route.decoded()
}

func (route apiRoute) decoded() bool {
	return route.columns && !route.OfINFRA979
}

type v2DecoderKey struct {
	pattern     string
	queryType   reflect.Type
	bodyType    reflect.Type
	bodyKind    bodyKind
	optional    bool
	textChecked bool
	list        listBounds
	position    PositionField
	bodyLimit   routeBodyLimit
	noSession   bool
	sensitive   bool
}

type v2Decoder struct {
	v2DecoderKey
	arms     map[string]reflect.Type
	query    QuerySchema
	tooLarge *apiError
}

var (
	v2DecodersMu sync.Mutex
	v2Decoders   = map[v2DecoderKey][]*v2Decoder{}
)

func cachedV2Decoder(key v2DecoderKey, body requestBody) (*v2Decoder, error) {
	v2DecodersMu.Lock()
	defer v2DecodersMu.Unlock()
	for _, decoder := range v2Decoders[key] {
		if maps.EqualFunc(decoder.arms, body.Arms, func(typ reflect.Type, arm any) bool {
			return typ == reflect.TypeOf(arm)
		}) {
			return decoder, nil
		}
	}
	decoder, err := buildV2Decoder(key, body)
	if err != nil {
		return nil, err
	}
	v2Decoders[key] = append(v2Decoders[key], decoder)
	return decoder, nil
}

func newV2Decoder(route apiRoute) (*v2Decoder, error) {
	return cachedV2Decoder(v2DecoderKey{
		pattern: route.Pattern, queryType: reflect.TypeOf(route.Query),
		bodyType: reflect.TypeOf(route.Body.Type), bodyKind: route.Body.Kind,
		optional: route.Body.Optional, textChecked: route.Body.TextChecked,
		list: route.List, position: route.Position, bodyLimit: route.bodyLimit(),
		noSession: route.NoSession, sensitive: route.Body.Sensitive,
	}, route.Body)
}

func buildV2Decoder(key v2DecoderKey, body requestBody) (*v2Decoder, error) {
	query, err := v2QuerySchemaFor(key.queryType)
	if err != nil {
		return nil, fmt.Errorf("its Query: %w", err)
	}
	if _, pages := query.Field("limit"); pages && !key.list.Whole && key.list != (listBounds{}) &&
		(key.list.Default < 1 || key.list.Max < key.list.Default) {
		return nil, fmt.Errorf("its List bounds %+v: a list's default limit is 1 or more, and its largest limit no smaller", key.list)
	}
	if err := checkV2Body(body); err != nil {
		return nil, fmt.Errorf("its Body: %w", err)
	}
	var arms map[string]reflect.Type
	if len(body.Arms) > 0 {
		arms = make(map[string]reflect.Type, len(body.Arms))
		for name, arm := range body.Arms {
			arms[name] = reflect.TypeOf(arm)
		}
	}
	return &v2Decoder{v2DecoderKey: key, arms: arms, query: query, tooLarge: bodyLimitRefusal(key.bodyLimit)}, nil
}

func mustV2Decoder(route apiRoute) *v2Decoder {
	decoder, err := newV2Decoder(route)
	if err != nil {
		panic(fmt.Sprintf("%s %s: %v", route.Method, route.Pattern, err))
	}
	return decoder
}

func decodeV2Request(r *http.Request, route apiRoute) (*http.Request, error) {
	decoder, err := newV2Decoder(route)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", route.Method, route.Pattern, err)
	}
	r, err = decoder.readQuery(r)
	if err != nil {
		return r, err
	}
	return decoder.readBody(r)
}

type queryKeyUnknownError struct {
	key      string
	declared []string
}

func (e *queryKeyUnknownError) Error() string {
	return fmt.Sprintf("this route does not declare the query key %q; it declares %s", e.key, strings.Join(e.declared, ", "))
}

type QueryKeyUnknownBody struct {
	Code     string   `json:"code"`
	Error    string   `json:"error"`
	Key      string   `json:"key"`
	Declared []string `json:"declared"`
}

func (s *server) writeV2DecodeError(w http.ResponseWriter, r *http.Request, err error) {
	var unknown *queryKeyUnknownError
	if errors.As(err, &unknown) {
		name, status := refusalPair(r, apicode.QueryKeyUnknown)
		WriteJSON(w, status, QueryKeyUnknownBody{Code: name, Error: unknown.Error(), Key: unknown.key, Declared: unknown.declared})
		return
	}
	s.writeHandlerError(w, r, err)
}

func (s *server) readV2Query(decoder *v2Decoder, handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		decoded, err := decoder.readQuery(r)
		if err != nil {
			s.writeV2DecodeError(w, r, err)
			return
		}
		handler(w, decoded)
	}
}

func (s *server) readV2Body(decoder *v2Decoder, handler http.HandlerFunc) http.HandlerFunc {
	switch decoder.bodyKind {
	case bodyJSON, bodyStateUnion, bodyKindUnion:
	default:
		return handler
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if decoded, ok := decodedV2(r); ok && decoded.bodyRead && decoded.delegated {
			handler(w, r)
			return
		}
		decoded, err := decoder.readBody(r)
		if err != nil {
			s.writeV2DecodeError(w, r, err)
			return
		}
		handler(w, decoded)
	}
}

func (s *server) readV2Upload(decoder *v2Decoder, handler http.HandlerFunc) http.HandlerFunc {
	if decoder.bodyKind != bodyUpload {
		return handler
	}
	return func(w http.ResponseWriter, r *http.Request) {
		decoded, err := decoder.readBody(r)
		if err != nil {
			s.writeV2DecodeError(w, r, err)
			return
		}
		handler(w, decoded)
	}
}

type QueryFieldKind int

const (
	QueryOne QueryFieldKind = iota
	QueryOptional
	QueryList
	QueryFilterValue
	QuerySortValue
	QueryLimit
	QueryOffset
)

type QueryField struct {
	Key         string
	Index       []int
	Kind        QueryFieldKind
	Required    bool
	Scalar      reflect.Type
	Comma       bool
	Enum        []string
	Fallback    reflect.Value
	HasFallback bool
	Min, Max    *int64
	Renders     []string
}

type QuerySchema struct {
	Type      reflect.Type
	Fields    []QueryField
	Rendering *QueryField
}

// TimeType is the type a query value is read into as an RFC3339 time.
func TimeType() reflect.Type { return reflect.TypeFor[time.Time]() }

func querySortType() reflect.Type { return reflect.TypeFor[QuerySort]() }

func queryFilterPartsType() reflect.Type { return reflect.TypeFor[queryFilterParts]() }

var v2QuerySchemas sync.Map // reflect.Type -> func() (QuerySchema, error)

func v2QuerySchemaFor(typ reflect.Type) (QuerySchema, error) {
	if typ == nil {
		return QuerySchema{}, nil
	}
	schema, ok := v2QuerySchemas.Load(typ)
	if !ok {
		schema, _ = v2QuerySchemas.LoadOrStore(typ, sync.OnceValues(func() (QuerySchema, error) {
			return CompileQuery(typ)
		}))
	}
	return schema.(func() (QuerySchema, error))()
}

func compileV2Query(query any) (QuerySchema, error) {
	return v2QuerySchemaFor(reflect.TypeOf(query))
}

func CompileQuery(typ reflect.Type) (QuerySchema, error) {
	if typ.Kind() != reflect.Struct {
		return QuerySchema{}, fmt.Errorf("%s is no struct: a query is a zero value of a struct whose fields carry query tags", typ)
	}
	schema := QuerySchema{Type: typ}
	if err := schema.collect(typ, nil); err != nil {
		return QuerySchema{}, fmt.Errorf("%s: %w", typ, err)
	}
	slices.SortFunc(schema.Fields, func(left, right QueryField) int { return strings.Compare(left.Key, right.Key) })
	for index := 1; index < len(schema.Fields); index++ {
		if schema.Fields[index].Key == schema.Fields[index-1].Key {
			return QuerySchema{}, fmt.Errorf("%s declares the query key %q twice", typ, schema.Fields[index].Key)
		}
	}
	for index := range schema.Fields {
		field := &schema.Fields[index]
		if len(field.Renders) == 0 {
			continue
		}
		if schema.Rendering != nil {
			return QuerySchema{}, fmt.Errorf("%s declares renders on the query keys %q and %q: one include names the members that render each listed row", typ, schema.Rendering.Key, field.Key)
		}
		schema.Rendering = field
	}
	if _, pages := schema.Field("limit"); schema.Rendering != nil && !pages {
		return QuerySchema{}, fmt.Errorf("%s declares renders on the query key %q and takes no limit: only a list (pageQuery) holds its page to includedPageMax", typ, schema.Rendering.Key)
	}
	return schema, nil
}

func (schema *QuerySchema) collect(typ reflect.Type, index []int) error {
	for position := range typ.NumField() {
		field := typ.Field(position)
		at := append(slices.Clone(index), position)
		tag, tagged := field.Tag.Lookup("query")
		if field.Anonymous && !tagged && field.Type.Kind() == reflect.Struct {
			if err := schema.collect(field.Type, at); err != nil {
				return err
			}
			continue
		}
		if !field.IsExported() {
			continue
		}
		if !tagged {
			return fmt.Errorf("field %s carries no query tag", field.Name)
		}
		compiled, err := compileQueryField(field, tag)
		if err != nil {
			return fmt.Errorf("field %s: %w", field.Name, err)
		}
		compiled.Index = at
		schema.Fields = append(schema.Fields, compiled)
	}
	return nil
}

func compileQueryField(field reflect.StructField, tag string) (QueryField, error) {
	key, option, _ := strings.Cut(tag, ",")
	compiled := QueryField{Key: key, Comma: option == "comma", Required: field.Tag.Get("required") == "true"}
	switch {
	case key == "" || key == "-":
		return QueryField{}, errors.New("its query tag names no key")
	case key == "session":
		return QueryField{}, errors.New("session is declared once for every /api/v2 route the decoder reads, and the /api/v1 path of a row it reads, beside the row's own keys; a row's query does not declare it")
	case option != "" && option != "comma":
		return QueryField{}, fmt.Errorf("its query tag's option %q is none the decoder reads (comma)", option)
	}
	if values, ok := field.Tag.Lookup("enum"); ok {
		compiled.Enum = strings.Split(values, ",")
	}
	if members, ok := field.Tag.Lookup("renders"); ok {
		if field.Type.Kind() != reflect.Slice {
			return QueryField{}, errors.New("renders names the include members that render each listed row, and this field is no list (a slice)")
		}
		compiled.Renders = strings.Split(members, ",")
		for _, member := range compiled.Renders {
			if !slices.Contains(compiled.Enum, member) {
				return QueryField{}, fmt.Errorf("renders names %q, which its enum %q does not hold", member, field.Tag.Get("enum"))
			}
		}
	}
	typ := field.Type
	switch {
	case key == "limit" || key == "offset":
		if typ.Kind() != reflect.Int || field.Tag.Get("default") != "" || field.Tag.Get("min") != "" || field.Tag.Get("max") != "" || compiled.Enum != nil {
			return QueryField{}, fmt.Errorf("%s is an int with no tags of its own: the row's List bounds hold it (pageQuery)", key)
		}
		compiled.Kind, compiled.Scalar = QueryLimit, typ
		if key == "offset" {
			compiled.Kind = QueryOffset
		}
		return compiled, nil
	case typ == querySortType() || key == "sort":
		return compileQuerySort(compiled, field)
	case reflect.PointerTo(typ).Implements(queryFilterPartsType()):
		compiled.Kind = QueryFilterValue
		_, _, value := reflect.New(typ).Interface().(queryFilterParts).FilterParts()
		compiled.Scalar = value.Type()
	case typ.Kind() == reflect.Pointer:
		compiled.Kind, compiled.Scalar = QueryOptional, typ.Elem()
	case typ.Kind() == reflect.Slice:
		compiled.Kind, compiled.Scalar = QueryList, typ.Elem()
	default:
		compiled.Kind, compiled.Scalar = QueryOne, typ
	}
	if compiled.Comma && compiled.Kind != QueryList {
		return QueryField{}, errors.New("only a slice is a comma list")
	}
	if !queryScalar(compiled.Scalar) {
		return QueryField{}, fmt.Errorf("its values are %s: the decoder reads string, bool, int, int64 and time.Time", compiled.Scalar)
	}
	if compiled.Enum != nil && compiled.Scalar.Kind() != reflect.String {
		return QueryField{}, errors.New("an enum holds a string, and its values are no string")
	}
	for _, bound := range []struct {
		tag  string
		into **int64
	}{{"min", &compiled.Min}, {"max", &compiled.Max}} {
		raw, ok := field.Tag.Lookup(bound.tag)
		if !ok {
			continue
		}
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || compiled.Scalar.Kind() == reflect.String || compiled.Scalar.Kind() == reflect.Bool || compiled.Scalar == TimeType() {
			return QueryField{}, fmt.Errorf("%s:%q bounds an integer, and this one is no integer or bounds none", bound.tag, raw)
		}
		*bound.into = &parsed
	}
	if fallback, ok := field.Tag.Lookup("default"); ok {
		if compiled.Kind != QueryOne {
			return QueryField{}, errors.New("only a field of one value takes a default: a pointer, a slice and a filter are absent where the query leaves them out")
		}
		value := reflect.New(compiled.Scalar).Elem()
		if err := compiled.parse(fallback, value); err != nil {
			return QueryField{}, fmt.Errorf("its default %q is none of its values: %w", fallback, err)
		}
		compiled.Fallback, compiled.HasFallback = value, true
	}
	return compiled, nil
}

func compileQuerySort(compiled QueryField, field reflect.StructField) (QueryField, error) {
	switch {
	case field.Type != querySortType() || compiled.Key != "sort":
		return QueryField{}, errors.New("a list's order is a QuerySort under the one key sort (R1.6)")
	case compiled.Comma:
		return QueryField{}, errors.New("a sort names one field")
	case len(compiled.Enum) == 0:
		return QueryField{}, errors.New("a sort lists the fields it orders by in an enum tag")
	}
	compiled.Kind, compiled.Scalar = QuerySortValue, querySortType()
	fallback, ok := field.Tag.Lookup("default")
	if !ok {
		return QueryField{}, errors.New("a sort names the order a query that names none is answered in, in a default tag (R1.6)")
	}
	value := reflect.New(querySortType()).Elem()
	if err := compiled.parse(fallback, value); err != nil {
		return QueryField{}, fmt.Errorf("its default %q: %w", fallback, err)
	}
	compiled.Fallback, compiled.HasFallback = value, true
	return compiled, nil
}

func queryScalar(typ reflect.Type) bool {
	if typ == TimeType() {
		return true
	}
	switch typ.Kind() {
	case reflect.String, reflect.Bool, reflect.Int, reflect.Int64:
		return true
	}
	return false
}

func (schema QuerySchema) Declared() []string {
	keys := []string{"session"}
	for _, field := range schema.Fields {
		keys = append(keys, field.Key)
	}
	slices.Sort(keys)
	return keys
}

func (schema QuerySchema) Field(key string) (QueryField, bool) {
	at, found := slices.BinarySearchFunc(schema.Fields, key, func(field QueryField, key string) int {
		return strings.Compare(field.Key, key)
	})
	if !found {
		return QueryField{}, false
	}
	return schema.Fields[at], true
}

// QueryRefusal is a query the query model refuses: the code and the message the decoder answers
// it with (readQuery), the refusal errorf makes of them.
type QueryRefusal struct {
	Code    apicode.Code
	Message string
}

func (refusal *QueryRefusal) Error() string { return refusal.Message }

func queryRefusalf(code apicode.Code, format string, args ...any) *QueryRefusal {
	return &QueryRefusal{Code: code, Message: fmt.Sprintf(format, args...)}
}

func (d *v2Decoder) readQuery(r *http.Request) (*http.Request, error) {
	given, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return r, errorf(apicode.InvalidQuery, "the query is no query string the decoder can read: %v", err)
	}
	for _, key := range slices.Sorted(maps.Keys(given)) {
		if _, declared := d.query.Field(key); !declared && (key != "session" || d.noSession) {
			keys := d.query.Declared()
			if d.noSession {
				keys = slices.DeleteFunc(keys, func(key string) bool { return key == "session" })
			}
			return r, &queryKeyUnknownError{key: key, declared: keys}
		}
	}
	decoded := &v2Request{values: map[string][]string{}}
	if sessions := given["session"]; len(sessions) > 0 {
		if len(sessions) > 1 {
			return r, errorf(apicode.InvalidQuery, "session is given %d times; it names one session", len(sessions))
		}
		decoded.values["session"] = sessions
	}
	if d.query.Type != nil {
		value := reflect.New(d.query.Type).Elem()
		for _, field := range d.query.Fields {
			values, present := given[field.Key]
			accepted, refusal := field.Decode(values, present, value.FieldByIndex(field.Index), d.list, d.position)
			if refusal != nil {
				return r, errorf(refusal.Code, "%s", refusal.Message)
			}
			if present {
				decoded.values[field.Key] = accepted
			}
		}
		if refusal := d.query.HoldIncludedPage(value, decoded.values, d.list); refusal != nil {
			return r, errorf(refusal.Code, "%s", refusal.Message)
		}
		decoded.query = value.Interface()
	}
	return withDecodedV2(r, decoded), nil
}

func (field QueryField) Decode(values []string, present bool, into reflect.Value, bounds ListBounds, position PositionField) ([]string, *QueryRefusal) {
	switch field.Kind {
	case QueryLimit:
		return values, field.decodeLimit(values, present, into, bounds)
	case QueryOffset:
		if !present {
			return nil, nil
		}
		offset, err := strconv.ParseInt(SoleValue(values), 10, 0)
		if len(values) != 1 || err != nil || offset < 0 {
			return nil, queryRefusalf(apicode.InvalidOffset, "offset must be one integer of 0 or more")
		}
		if offset > 0 && position.Moves {
			return nil, queryRefusalf(apicode.InvalidOffset,
				"offset reads only 0 on this list; page by after=<%s>, the position of the last row a page answered",
				strings.ReplaceAll(position.Field, ",", ">,<"))
		}
		into.SetInt(offset)
		return values, nil
	case QueryList:
		if !present {
			return nil, nil
		}
		var members []string
		for _, value := range values {
			if field.Comma {
				members = append(members, strings.Split(value, ",")...)
			} else {
				members = append(members, value)
			}
		}
		list := reflect.MakeSlice(into.Type(), len(members), len(members))
		for index, member := range members {
			if err := field.parse(member, list.Index(index)); err != nil {
				return nil, err
			}
		}
		into.Set(list)
		return members, nil
	}
	if !present {
		if field.HasFallback {
			into.Set(field.Fallback)
		}
		return nil, nil
	}
	if len(values) != 1 {
		return nil, queryRefusalf(apicode.InvalidQuery, "%s is given %d times; it takes one value", field.Key, len(values))
	}
	switch field.Kind {
	case QueryOptional:
		value := reflect.New(field.Scalar)
		if err := field.parse(values[0], value.Elem()); err != nil {
			return nil, err
		}
		into.Set(value)
	case QueryFilterValue:
		set, none, value := into.Addr().Interface().(queryFilterParts).FilterParts()
		*set = true
		if values[0] == QueryNone {
			*none = true
		} else if err := field.parse(values[0], value); err != nil {
			return nil, err
		}
	default:
		if err := field.parse(values[0], into); err != nil {
			return nil, err
		}
	}
	return values, nil
}

func (field QueryField) decodeLimit(values []string, present bool, into reflect.Value, bounds ListBounds) *QueryRefusal {
	least, fallback, most := bounds.Limits()
	if !present {
		into.SetInt(int64(fallback))
		return nil
	}
	limit, err := strconv.ParseInt(SoleValue(values), 10, 0)
	switch {
	case bounds.Whole && (len(values) != 1 || err != nil || limit < int64(least)):
		return queryRefusalf(apicode.InvalidLimit, "limit must be one integer of 1 or more")
	case !bounds.Whole && (len(values) != 1 || err != nil || limit < int64(least) || limit > int64(most)):
		return queryRefusalf(apicode.InvalidLimit, "limit must be one integer from %d to %d", least, most)
	}
	into.SetInt(limit)
	return nil
}

func (schema QuerySchema) HoldIncludedPage(query reflect.Value, values map[string][]string, bounds ListBounds) *QueryRefusal {
	if schema.Rendering == nil {
		return nil
	}
	var named []string
	for _, member := range schema.Rendering.Renders {
		if slices.Contains(values[schema.Rendering.Key], member) {
			named = append(named, member)
		}
	}
	if len(named) == 0 {
		return nil
	}
	field, _ := schema.Field("limit")
	limit := query.FieldByIndex(field.Index)
	switch _, given := values["limit"]; {
	case given && limit.Int() > IncludedPageMax:
		return queryRefusalf(apicode.InvalidLimit, "limit must be one integer from 1 to %d with %s%s",
			IncludedPageMax, includeMembersText(named, "and"), RendersEachRowText(named))
	case !given:
		limit.SetInt(int64(includedPageDefault(bounds)))
	}
	return nil
}

func SoleValue(values []string) string {
	if len(values) != 1 {
		return ""
	}
	return values[0]
}

func (field QueryField) parse(raw string, into reflect.Value) *QueryRefusal {
	switch {
	case into.Type() == querySortType():
		name, descending := strings.CutPrefix(raw, "-")
		if !slices.Contains(field.Enum, name) {
			return queryRefusalf(apicode.InvalidQuery, "sort takes one of %s, each ascending, or descending after a -", strings.Join(field.Enum, ", "))
		}
		into.Set(reflect.ValueOf(QuerySort{Field: name, Descending: descending}))
	case into.Type() == TimeType():
		at, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return queryRefusalf(apicode.InvalidQuery, "%s must be an RFC3339 time, such as 2026-11-17T09:00:00Z", field.Key)
		}
		into.Set(reflect.ValueOf(at.UTC()))
	case into.Kind() == reflect.String:
		if field.Enum != nil && !slices.Contains(field.Enum, raw) {
			return queryRefusalf(apicode.InvalidQuery, "%s takes %s; %q is none of them", field.Key, strings.Join(field.Enum, ", "), raw)
		}
		into.SetString(raw)
	case into.Kind() == reflect.Bool:
		switch raw {
		case "true", "false":
			into.SetBool(raw == "true")
		default:
			return queryRefusalf(apicode.InvalidQuery, "%s takes true or false", field.Key)
		}
	default:
		number, err := strconv.ParseInt(raw, 10, into.Type().Bits())
		if err != nil || (field.Min != nil && number < *field.Min) || (field.Max != nil && number > *field.Max) {
			return queryRefusalf(apicode.InvalidQuery, "%s must be %s", field.Key, field.integerRange())
		}
		into.SetInt(number)
	}
	return nil
}

func (field QueryField) integerRange() string {
	switch {
	case field.Min != nil && field.Max != nil:
		return fmt.Sprintf("an integer from %d to %d", *field.Min, *field.Max)
	case field.Min != nil:
		return fmt.Sprintf("an integer of %d or more", *field.Min)
	case field.Max != nil:
		return fmt.Sprintf("an integer of %d or less", *field.Max)
	}
	return "an integer"
}

func checkV2Body(body requestBody) error {
	switch body.Kind {
	case bodyJSON, bodyUpload:
		if body.Type == nil || reflect.TypeOf(body.Type).Kind() == reflect.Pointer {
			return errors.New("a JSON body or an upload names the zero value of its type, never nil and never a pointer")
		}
		if body.Kind == bodyUpload && reflect.TypeOf(body.Type).Kind() != reflect.Struct {
			return errors.New("an upload's type is a struct, whose members are the form's fields")
		}
	case bodyStateUnion, bodyKindUnion:
		if len(body.Arms) == 0 {
			return errors.New("a union names its arms")
		}
		for name, arm := range body.Arms {
			if name == "" || arm == nil || reflect.TypeOf(arm).Kind() == reflect.Pointer {
				return fmt.Errorf("its arm %q names no value of a type, or a pointer", name)
			}
		}
		if body.Optional {
			return errors.New("a union is picked by a member of its body, so its body is never optional")
		}
	}
	return nil
}

func (d *v2Decoder) readBody(r *http.Request) (*http.Request, error) {
	decoded := heldV2Request(r)
	if d.sensitive {
		return r, nil
	}
	switch d.bodyKind {
	case bodyJSON, bodyStateUnion, bodyKindUnion:
		if err := d.readJSON(r, decoded); err != nil {
			return r, err
		}
	case bodyUpload:
		if err := d.readUpload(r, decoded); err != nil {
			return r, err
		}
	default:
		return r, nil
	}
	decoded.bodyRead = true
	return withDecodedV2(r, decoded), nil
}

func heldV2Request(r *http.Request) *v2Request {
	if read, ok := decodedV2(r); ok {
		copied := *read
		return &copied
	}
	return &v2Request{}
}

func (d *v2Decoder) readJSON(r *http.Request, decoded *v2Request) error {
	data, err := d.readJSONBytes(r)
	if err != nil {
		return err
	}
	read, err := d.decodeBody(r, data)
	if err != nil {
		return err
	}
	keepJSONBody(r, decoded, read, data)
	return nil
}

func (d *v2Decoder) readJSONBytes(r *http.Request) ([]byte, error) {
	if d.optional && r.ContentLength == 0 {
		return nil, nil
	}
	if refusal := jsonContentTypeRefusal(r); refusal != nil {
		if heldV2Request(r).delegated {
			return nil, delegationRefusal("this operation accepts JSON text, not an upload or form")
		}
		return nil, refusal
	}
	return readBounded(r, d.bodyLimit)
}

func keepJSONBody(r *http.Request, decoded, read *v2Request, data []byte) {
	if read.raw != nil {
		logUndeclaredMembers(r, read.body, data)
		r.Body = io.NopCloser(bytes.NewReader(data))
	}
	decoded.body, decoded.members, decoded.raw = read.body, read.members, read.raw
}

func withJSONBody(r *http.Request, read *v2Request, data []byte) *http.Request {
	decoded := heldV2Request(r)
	keepJSONBody(r, decoded, read, data)
	decoded.bodyRead = true
	return withDecodedV2(r, decoded)
}

func (d *v2Decoder) decodeBody(path pathValues, data []byte) (*v2Request, error) {
	decoded := &v2Request{bodyRead: true}
	if d.optional && len(data) == 0 {
		decoded.body = reflect.Zero(d.bodyType).Interface()
		return decoded, nil
	}
	if int64(len(data)) > d.bodyLimit.Bytes {
		return nil, d.tooLarge
	}
	typ, err := d.armOf(path, data)
	if err != nil {
		return nil, err
	}
	value := reflect.New(typ)
	read, err := decodeJSONValue(bytes.NewReader(data), value.Interface(), d.tooLarge)
	if err == nil && !d.textChecked {
		if refusal := unstorableJSON("", read); refusal != nil {
			err = refusal
		}
	}
	if err != nil {
		var mistyped *json.UnmarshalTypeError
		if errors.As(json.Unmarshal(data, reflect.New(typ).Interface()), &mistyped) && mistyped.Field != "" {
			member, _, _ := strings.Cut(mistyped.Field, ".")
			return nil, &bodyInputRefusal{input: member, refusal: err}
		}
		return nil, err
	}
	var members map[string]json.RawMessage
	if json.Unmarshal(data, &members) == nil {
		decoded.members = members
	}
	decoded.raw = data
	decoded.body = value.Elem().Interface()
	return decoded, nil
}

type bodyInputRefusal struct {
	input   string
	refusal error
}

func (e *bodyInputRefusal) Error() string { return e.refusal.Error() }
func (e *bodyInputRefusal) Unwrap() error { return e.refusal }

func (d *v2Decoder) armOf(path pathValues, data []byte) (reflect.Type, error) {
	if d.bodyKind != bodyStateUnion && d.bodyKind != bodyKindUnion {
		return d.bodyType, nil
	}
	if !json.Valid(data) {
		return nil, errorf(apicode.InvalidJSON, "invalid JSON body")
	}
	arms := slices.Sorted(maps.Keys(d.arms))
	if d.bodyKind == bodyStateUnion {
		var head struct {
			State *string `json:"state"`
		}
		if json.Unmarshal(data, &head) != nil || head.State == nil || d.arms[*head.State] == nil {
			return nil, &bodyInputRefusal{input: "state", refusal: errorf(apicode.StateInvalid, "state must be one of %s", strings.Join(arms, ", "))}
		}
		return d.arms[*head.State], nil
	}
	kind, named := path.PathValue("kind"), PatternNames(d.pattern, "kind")
	if !named {
		var head struct {
			Kind *string `json:"kind"`
		}
		if json.Unmarshal(data, &head) == nil && head.Kind != nil {
			kind = *head.Kind
		}
	}
	if d.arms[kind] == nil {
		return nil, &bodyInputRefusal{input: "kind", refusal: errorf(apicode.InvalidKind, "kind must be one of %s", strings.Join(arms, ", "))}
	}
	return d.arms[kind], nil
}

func PatternNames(pattern, name string) bool {
	return slices.Contains(PatternWildcards(pattern), name)
}

func jsonContentTypeRefusal(r *http.Request) *apiError {
	contentType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || (contentType != "application/json" && !strings.HasSuffix(contentType, "+json")) {
		return errorf(apicode.JSONContentType, "JSON mutations require Content-Type application/json")
	}
	return nil
}

func readBounded(r *http.Request, limit routeBodyLimit) ([]byte, error) {
	data, err := io.ReadAll(http.MaxBytesReader(maxBytesDiscarder{}, r.Body, limit.Bytes))
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		return nil, bodyLimitRefusal(limit)
	case err != nil:
		return nil, errorf(apicode.RequestBodyUnreadable, "could not read the request body: %v", err)
	}
	return data, nil
}

func (d *v2Decoder) readUpload(r *http.Request, decoded *v2Request) error {
	contentType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if contentType != "multipart/form-data" {
		return d.readJSON(r, decoded)
	}
	limit := d.bodyLimit
	r.Body = http.MaxBytesReader(maxBytesDiscarder{}, r.Body, limit.Bytes)
	reader, err := r.MultipartReader()
	if err != nil {
		return errorf(apicode.InvalidBody, "invalid multipart body: %v", err)
	}
	form, err := reader.ReadForm(1 << 20)
	if err != nil {
		var tooLarge *http.MaxBytesError
		var spool *fs.PathError
		switch {
		case errors.As(err, &tooLarge):
			return bodyLimitRefusal(limit)
		case errors.Is(err, multipart.ErrMessageTooLarge):
			return errorf(apicode.CapExceededTooLarge, "the upload's form fields are too large to read")
		case errors.As(err, &spool):
			return fmt.Errorf("spool a multipart upload: %w", err)
		}
		return errorf(apicode.InvalidBody, "invalid multipart body: %v", err)
	}
	defer func() {
		if err := form.RemoveAll(); err != nil {
			slog.Error("dispatch: remove a multipart upload's spooled files", "error", err)
		}
	}()
	body, err := decodeUploadForm(d.bodyType, form.Value)
	if err != nil {
		return err
	}
	declared := membersDeclaredBy(d.bodyType)
	var ignored []string
	for name := range form.Value {
		if _, ok := declared[name]; !ok {
			ignored = append(ignored, name)
		}
	}
	for name := range form.File {
		if name != uploadFilePart {
			ignored = append(ignored, name)
		}
	}
	if len(ignored) > 0 {
		slices.Sort(ignored)
		slog.DebugContext(r.Context(), "dispatch: upload fields the route does not declare were ignored", "route", r.Pattern, "fields", ignored)
	}
	decoded.body = body
	files := form.File[uploadFilePart]
	switch len(files) {
	case 0:
		return nil
	case 1:
	default:
		return errorf(apicode.InvalidBody, "an upload holds one %s part; this one holds %d", uploadFilePart, len(files))
	}
	file, err := files[0].Open()
	if err != nil {
		return fmt.Errorf("open an upload's spooled file: %w", err)
	}
	defer file.Close()
	content, err := io.ReadAll(file)
	if err != nil {
		return fmt.Errorf("read an upload's spooled file: %w", err)
	}
	decoded.file = &uploadFile{Name: files[0].Filename, ContentType: files[0].Header.Get("Content-Type"), Content: content}
	return nil
}

func decodeUploadForm(typ reflect.Type, values map[string][]string) (any, error) {
	if refusal := unstorableForm(values); refusal != nil {
		return nil, refusal
	}
	fields, err := uploadFields(typ, values)
	if err != nil {
		return nil, err
	}
	value := reflect.New(typ)
	if err := json.Unmarshal(fields, value.Interface()); err != nil {
		return nil, errorf(apicode.InvalidBody, "an upload's field holds no value of its member: %v", err)
	}
	return value.Elem().Interface(), nil
}

func uploadFields(typ reflect.Type, values map[string][]string) ([]byte, error) {
	object := map[string]json.RawMessage{}
	for index := range typ.NumField() {
		field := typ.Field(index)
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if !field.IsExported() || name == "-" {
			continue
		}
		if name == "" {
			name = field.Name
		}
		given, ok := values[name]
		if !ok {
			continue
		}
		if len(given) != 1 {
			return nil, errorf(apicode.InvalidBody, "the upload's field %s is given %d times; it takes one value", name, len(given))
		}
		member := field.Type
		if member.Kind() == reflect.Pointer {
			member = member.Elem()
		}
		if member.Kind() == reflect.String {
			encoded, err := json.Marshal(given[0])
			if err != nil {
				return nil, fmt.Errorf("encode the upload's field %s: %w", name, err)
			}
			object[name] = encoded
			continue
		}
		if !json.Valid([]byte(given[0])) {
			return nil, errorf(apicode.InvalidBody, "the upload's field %s holds no JSON value", name)
		}
		object[name] = json.RawMessage(given[0])
	}
	return json.Marshal(object)
}

func undecodableRoutes(routes []apiRoute) []string {
	var faults []string
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		switch {
		case route.decoded():
			decoder, err := newV2Decoder(route)
			if err != nil {
				faults = append(faults, name+": "+err.Error())
				continue
			}
			for _, fault := range decoder.authorityFaults(route) {
				faults = append(faults, name+": "+fault)
			}
		case len(route.Authorities) > 0:
			faults = append(faults, name+": declares Authorities, which the authority gate holds only on a route the decoder reads, and it reads no row of the INFRA-979 tree, route of the v1 table or test hook")
		}
	}
	slices.Sort(faults)
	return faults
}
