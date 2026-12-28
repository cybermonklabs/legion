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
	defaultListLimit = 50
	maxListLimit     = 200
)

type queryFilter[T any] struct {
	Set   bool
	None  bool
	Value T
}

const queryNone = "none"

func (filter *queryFilter[T]) filterParts() (set, none *bool, value reflect.Value) {
	return &filter.Set, &filter.None, reflect.ValueOf(&filter.Value).Elem()
}

type queryFilterParts interface {
	filterParts() (set, none *bool, value reflect.Value)
}

type querySort struct {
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
	bodyLimit   routeBodyLimit
	noSession   bool
	sensitive   bool
}

type v2Decoder struct {
	v2DecoderKey
	arms  map[string]reflect.Type
	query v2QuerySchema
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
		list: route.List, bodyLimit: route.bodyLimit(),
		noSession: route.NoSession, sensitive: route.Body.Sensitive,
	}, route.Body)
}

func buildV2Decoder(key v2DecoderKey, body requestBody) (*v2Decoder, error) {
	query, err := v2QuerySchemaFor(key.queryType)
	if err != nil {
		return nil, fmt.Errorf("its Query: %w", err)
	}
	if _, pages := query.field("limit"); pages && !key.list.Whole && key.list != (listBounds{}) &&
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
	return &v2Decoder{v2DecoderKey: key, arms: arms, query: query}, nil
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

type queryKeyUnknownBody struct {
	Code     string   `json:"code"`
	Error    string   `json:"error"`
	Key      string   `json:"key"`
	Declared []string `json:"declared"`
}

func (s *server) writeV2DecodeError(w http.ResponseWriter, r *http.Request, err error) {
	var unknown *queryKeyUnknownError
	if errors.As(err, &unknown) {
		name, status := refusalPair(r, apicode.QueryKeyUnknown)
		WriteJSON(w, status, queryKeyUnknownBody{Code: name, Error: unknown.Error(), Key: unknown.key, Declared: unknown.declared})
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

type queryFieldKind int

const (
	queryOne queryFieldKind = iota
	queryOptional
	queryList
	queryFilterValue
	querySortValue
	queryLimit
	queryOffset
)

type queryField struct {
	key         string
	index       []int
	kind        queryFieldKind
	required    bool
	scalar      reflect.Type
	comma       bool
	enum        []string
	fallback    reflect.Value
	hasFallback bool
	min, max    *int64
	renders     []string
}

type v2QuerySchema struct {
	typ       reflect.Type
	fields    []queryField
	rendering *queryField
}

var (
	timeType      = reflect.TypeFor[time.Time]()
	querySortType = reflect.TypeFor[querySort]()
	filterParts   = reflect.TypeFor[queryFilterParts]()
)

var v2QuerySchemas sync.Map // reflect.Type -> func() (v2QuerySchema, error)

func v2QuerySchemaFor(typ reflect.Type) (v2QuerySchema, error) {
	if typ == nil {
		return v2QuerySchema{}, nil
	}
	schema, ok := v2QuerySchemas.Load(typ)
	if !ok {
		schema, _ = v2QuerySchemas.LoadOrStore(typ, sync.OnceValues(func() (v2QuerySchema, error) {
			return buildV2Query(typ)
		}))
	}
	return schema.(func() (v2QuerySchema, error))()
}

func compileV2Query(query any) (v2QuerySchema, error) {
	return v2QuerySchemaFor(reflect.TypeOf(query))
}

func buildV2Query(typ reflect.Type) (v2QuerySchema, error) {
	if typ.Kind() != reflect.Struct {
		return v2QuerySchema{}, fmt.Errorf("%s is no struct: a query is a zero value of a struct whose fields carry query tags", typ)
	}
	schema := v2QuerySchema{typ: typ}
	if err := schema.collect(typ, nil); err != nil {
		return v2QuerySchema{}, fmt.Errorf("%s: %w", typ, err)
	}
	slices.SortFunc(schema.fields, func(left, right queryField) int { return strings.Compare(left.key, right.key) })
	for index := 1; index < len(schema.fields); index++ {
		if schema.fields[index].key == schema.fields[index-1].key {
			return v2QuerySchema{}, fmt.Errorf("%s declares the query key %q twice", typ, schema.fields[index].key)
		}
	}
	for index := range schema.fields {
		field := &schema.fields[index]
		if len(field.renders) == 0 {
			continue
		}
		if schema.rendering != nil {
			return v2QuerySchema{}, fmt.Errorf("%s declares renders on the query keys %q and %q: one include names the members that render each listed row", typ, schema.rendering.key, field.key)
		}
		schema.rendering = field
	}
	if _, pages := schema.field("limit"); schema.rendering != nil && !pages {
		return v2QuerySchema{}, fmt.Errorf("%s declares renders on the query key %q and takes no limit: only a list (pageQuery) holds its page to includedPageMax", typ, schema.rendering.key)
	}
	return schema, nil
}

func (schema *v2QuerySchema) collect(typ reflect.Type, index []int) error {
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
		compiled.index = at
		schema.fields = append(schema.fields, compiled)
	}
	return nil
}

func compileQueryField(field reflect.StructField, tag string) (queryField, error) {
	key, option, _ := strings.Cut(tag, ",")
	compiled := queryField{key: key, comma: option == "comma", required: field.Tag.Get("required") == "true"}
	switch {
	case key == "" || key == "-":
		return queryField{}, errors.New("its query tag names no key")
	case key == "session":
		return queryField{}, errors.New("session is declared once for every /api/v2 route the decoder reads, and the /api/v1 path of a row it reads, beside the row's own keys; a row's query does not declare it")
	case option != "" && option != "comma":
		return queryField{}, fmt.Errorf("its query tag's option %q is none the decoder reads (comma)", option)
	}
	if values, ok := field.Tag.Lookup("enum"); ok {
		compiled.enum = strings.Split(values, ",")
	}
	if members, ok := field.Tag.Lookup("renders"); ok {
		if field.Type.Kind() != reflect.Slice {
			return queryField{}, errors.New("renders names the include members that render each listed row, and this field is no list (a slice)")
		}
		compiled.renders = strings.Split(members, ",")
		for _, member := range compiled.renders {
			if !slices.Contains(compiled.enum, member) {
				return queryField{}, fmt.Errorf("renders names %q, which its enum %q does not hold", member, field.Tag.Get("enum"))
			}
		}
	}
	typ := field.Type
	switch {
	case key == "limit" || key == "offset":
		if typ.Kind() != reflect.Int || field.Tag.Get("default") != "" || field.Tag.Get("min") != "" || field.Tag.Get("max") != "" || compiled.enum != nil {
			return queryField{}, fmt.Errorf("%s is an int with no tags of its own: the row's List bounds hold it (pageQuery)", key)
		}
		compiled.kind, compiled.scalar = queryLimit, typ
		if key == "offset" {
			compiled.kind = queryOffset
		}
		return compiled, nil
	case typ == querySortType || key == "sort":
		return compileQuerySort(compiled, field)
	case reflect.PointerTo(typ).Implements(filterParts):
		compiled.kind = queryFilterValue
		_, _, value := reflect.New(typ).Interface().(queryFilterParts).filterParts()
		compiled.scalar = value.Type()
	case typ.Kind() == reflect.Pointer:
		compiled.kind, compiled.scalar = queryOptional, typ.Elem()
	case typ.Kind() == reflect.Slice:
		compiled.kind, compiled.scalar = queryList, typ.Elem()
	default:
		compiled.kind, compiled.scalar = queryOne, typ
	}
	if compiled.comma && compiled.kind != queryList {
		return queryField{}, errors.New("only a slice is a comma list")
	}
	if !queryScalar(compiled.scalar) {
		return queryField{}, fmt.Errorf("its values are %s: the decoder reads string, bool, int, int64 and time.Time", compiled.scalar)
	}
	if compiled.enum != nil && compiled.scalar.Kind() != reflect.String {
		return queryField{}, errors.New("an enum holds a string, and its values are no string")
	}
	for _, bound := range []struct {
		tag  string
		into **int64
	}{{"min", &compiled.min}, {"max", &compiled.max}} {
		raw, ok := field.Tag.Lookup(bound.tag)
		if !ok {
			continue
		}
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || compiled.scalar.Kind() == reflect.String || compiled.scalar.Kind() == reflect.Bool || compiled.scalar == timeType {
			return queryField{}, fmt.Errorf("%s:%q bounds an integer, and this one is no integer or bounds none", bound.tag, raw)
		}
		*bound.into = &parsed
	}
	if fallback, ok := field.Tag.Lookup("default"); ok {
		if compiled.kind != queryOne {
			return queryField{}, errors.New("only a field of one value takes a default: a pointer, a slice and a filter are absent where the query leaves them out")
		}
		value := reflect.New(compiled.scalar).Elem()
		if err := compiled.parse(fallback, value); err != nil {
			return queryField{}, fmt.Errorf("its default %q is none of its values: %w", fallback, err)
		}
		compiled.fallback, compiled.hasFallback = value, true
	}
	return compiled, nil
}

func compileQuerySort(compiled queryField, field reflect.StructField) (queryField, error) {
	switch {
	case field.Type != querySortType || compiled.key != "sort":
		return queryField{}, errors.New("a list's order is a querySort under the one key sort (R1.6)")
	case compiled.comma:
		return queryField{}, errors.New("a sort names one field")
	case len(compiled.enum) == 0:
		return queryField{}, errors.New("a sort lists the fields it orders by in an enum tag")
	}
	compiled.kind, compiled.scalar = querySortValue, querySortType
	fallback, ok := field.Tag.Lookup("default")
	if !ok {
		return queryField{}, errors.New("a sort names the order a query that names none is answered in, in a default tag (R1.6)")
	}
	value := reflect.New(querySortType).Elem()
	if err := compiled.parse(fallback, value); err != nil {
		return queryField{}, fmt.Errorf("its default %q: %w", fallback, err)
	}
	compiled.fallback, compiled.hasFallback = value, true
	return compiled, nil
}

func queryScalar(typ reflect.Type) bool {
	if typ == timeType {
		return true
	}
	switch typ.Kind() {
	case reflect.String, reflect.Bool, reflect.Int, reflect.Int64:
		return true
	}
	return false
}

func (schema v2QuerySchema) declared() []string {
	keys := []string{"session"}
	for _, field := range schema.fields {
		keys = append(keys, field.key)
	}
	slices.Sort(keys)
	return keys
}

func (schema v2QuerySchema) field(key string) (queryField, bool) {
	at, found := slices.BinarySearchFunc(schema.fields, key, func(field queryField, key string) int {
		return strings.Compare(field.key, key)
	})
	if !found {
		return queryField{}, false
	}
	return schema.fields[at], true
}

func (d *v2Decoder) readQuery(r *http.Request) (*http.Request, error) {
	given, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return r, errorf(apicode.InvalidQuery, "the query is no query string the decoder can read: %v", err)
	}
	for _, key := range slices.Sorted(maps.Keys(given)) {
		if _, declared := d.query.field(key); !declared && (key != "session" || d.noSession) {
			keys := d.query.declared()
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
	if d.query.typ != nil {
		value := reflect.New(d.query.typ).Elem()
		for _, field := range d.query.fields {
			values, present := given[field.key]
			accepted, err := field.decode(values, present, value.FieldByIndex(field.index), d.list)
			if err != nil {
				return r, err
			}
			if present {
				decoded.values[field.key] = accepted
			}
		}
		if err := d.query.holdIncludedPage(value, decoded.values, d.list); err != nil {
			return r, err
		}
		decoded.query = value.Interface()
	}
	return withDecodedV2(r, decoded), nil
}

func (field queryField) decode(values []string, present bool, into reflect.Value, bounds listBounds) ([]string, error) {
	switch field.kind {
	case queryLimit:
		return values, field.decodeLimit(values, present, into, bounds)
	case queryOffset:
		if !present {
			return nil, nil
		}
		offset, err := strconv.ParseInt(soleValue(values), 10, 0)
		if len(values) != 1 || err != nil || offset < 0 {
			return nil, errorf(apicode.InvalidOffset, "offset must be one integer of 0 or more")
		}
		into.SetInt(offset)
		return values, nil
	case queryList:
		if !present {
			return nil, nil
		}
		var members []string
		for _, value := range values {
			if field.comma {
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
		if field.hasFallback {
			into.Set(field.fallback)
		}
		return nil, nil
	}
	if len(values) != 1 {
		return nil, errorf(apicode.InvalidQuery, "%s is given %d times; it takes one value", field.key, len(values))
	}
	switch field.kind {
	case queryOptional:
		value := reflect.New(field.scalar)
		if err := field.parse(values[0], value.Elem()); err != nil {
			return nil, err
		}
		into.Set(value)
	case queryFilterValue:
		set, none, value := into.Addr().Interface().(queryFilterParts).filterParts()
		*set = true
		if values[0] == queryNone {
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

func (field queryField) decodeLimit(values []string, present bool, into reflect.Value, bounds listBounds) error {
	least, fallback, most := bounds.limits()
	if !present {
		into.SetInt(int64(fallback))
		return nil
	}
	limit, err := strconv.ParseInt(soleValue(values), 10, 0)
	switch {
	case bounds.Whole && (len(values) != 1 || err != nil || limit < int64(least)):
		return errorf(apicode.InvalidLimit, "limit must be one integer of 1 or more")
	case !bounds.Whole && (len(values) != 1 || err != nil || limit < int64(least) || limit > int64(most)):
		return errorf(apicode.InvalidLimit, "limit must be one integer from %d to %d", least, most)
	}
	into.SetInt(limit)
	return nil
}

func (schema v2QuerySchema) holdIncludedPage(query reflect.Value, values map[string][]string, bounds listBounds) error {
	if schema.rendering == nil {
		return nil
	}
	var named []string
	for _, member := range schema.rendering.renders {
		if slices.Contains(values[schema.rendering.key], member) {
			named = append(named, member)
		}
	}
	if len(named) == 0 {
		return nil
	}
	field, _ := schema.field("limit")
	limit := query.FieldByIndex(field.index)
	switch _, given := values["limit"]; {
	case given && limit.Int() > includedPageMax:
		return errorf(apicode.InvalidLimit, "limit must be one integer from 1 to %d with %s%s",
			includedPageMax, includeMembersText(named, "and"), rendersEachRowText(named))
	case !given:
		limit.SetInt(int64(includedPageDefault(bounds)))
	}
	return nil
}

func soleValue(values []string) string {
	if len(values) != 1 {
		return ""
	}
	return values[0]
}

func (field queryField) parse(raw string, into reflect.Value) error {
	switch {
	case into.Type() == querySortType:
		name, descending := strings.CutPrefix(raw, "-")
		if !slices.Contains(field.enum, name) {
			return errorf(apicode.InvalidQuery, "sort takes one of %s, each ascending, or descending after a -", strings.Join(field.enum, ", "))
		}
		into.Set(reflect.ValueOf(querySort{Field: name, Descending: descending}))
	case into.Type() == timeType:
		at, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return errorf(apicode.InvalidQuery, "%s must be an RFC3339 time, such as 2026-11-17T09:00:00Z", field.key)
		}
		into.Set(reflect.ValueOf(at.UTC()))
	case into.Kind() == reflect.String:
		if field.enum != nil && !slices.Contains(field.enum, raw) {
			return errorf(apicode.InvalidQuery, "%s takes %s; %q is none of them", field.key, strings.Join(field.enum, ", "), raw)
		}
		into.SetString(raw)
	case into.Kind() == reflect.Bool:
		switch raw {
		case "true", "false":
			into.SetBool(raw == "true")
		default:
			return errorf(apicode.InvalidQuery, "%s takes true or false", field.key)
		}
	default:
		number, err := strconv.ParseInt(raw, 10, into.Type().Bits())
		if err != nil || (field.min != nil && number < *field.min) || (field.max != nil && number > *field.max) {
			return errorf(apicode.InvalidQuery, "%s must be %s", field.key, field.integerRange())
		}
		into.SetInt(number)
	}
	return nil
}

func (field queryField) integerRange() string {
	switch {
	case field.min != nil && field.max != nil:
		return fmt.Sprintf("an integer from %d to %d", *field.min, *field.max)
	case field.min != nil:
		return fmt.Sprintf("an integer of %d or more", *field.min)
	case field.max != nil:
		return fmt.Sprintf("an integer of %d or less", *field.max)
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
		return nil, d.bodyLimit.TooLarge
	}
	typ, err := d.armOf(path, data)
	if err != nil {
		return nil, err
	}
	value := reflect.New(typ)
	read, err := decodeJSONValue(bytes.NewReader(data), value.Interface(), d.bodyLimit.TooLarge)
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
	kind, named := path.PathValue("kind"), patternNames(d.pattern, "kind")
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

func patternNames(pattern, name string) bool {
	return slices.Contains(patternWildcards(pattern), name)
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
		return nil, limit.TooLarge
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
			return limit.TooLarge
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
