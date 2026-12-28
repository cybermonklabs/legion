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
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type pageQuery struct {
	Limit  int `query:"limit"`
	Offset int `query:"offset"`
}

// DefaultListLimit is routing.DefaultListLimit: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const DefaultListLimit = routing.DefaultListLimit

// MaxListLimit is routing.MaxListLimit: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const MaxListLimit = routing.MaxListLimit

// QueryFilter is routing.QueryFilter: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
type QueryFilter[T any] = routing.QueryFilter[T]

// QueryNone is routing.QueryNone: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const QueryNone = routing.QueryNone

// QuerySort is routing.QuerySort: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
type QuerySort = routing.QuerySort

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
		if values := request.values["session"]; len(values) > 0 {
			return values[0]
		}
		return ""
	}
	return r.URL.Query().Get("session")
}

func (route apiRoute) v2Bound() bool {
	return route.Version == apiV2 && route.decoded()
}

func (route apiRoute) decoded() bool {
	return route.columns && !route.OfINFRA979
}

type v2DecoderKey struct {
	pattern         string
	queryType       reflect.Type
	bodyType        reflect.Type
	bodyKind        bodyKind
	optional        bool
	textChecked     bool
	list            listBounds
	bodyLimit       routeBodyLimit
	delegation      delegationWrite
	delegationState string
	noSession       bool
	sensitive       bool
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
		list: route.List, bodyLimit: route.bodyLimit(),
		delegation: route.Delegation, delegationState: route.DelegationState,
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

// QueryKeyUnknownBody is routing.QueryKeyUnknownBody: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
type QueryKeyUnknownBody = routing.QueryKeyUnknownBody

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

// QueryFieldKind is routing.QueryFieldKind: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
type QueryFieldKind = routing.QueryFieldKind

// QueryOne is routing.QueryOne: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const QueryOne = routing.QueryOne

// QueryOptional is routing.QueryOptional: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const QueryOptional = routing.QueryOptional

// QueryList is routing.QueryList: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const QueryList = routing.QueryList

// QueryFilterValue is routing.QueryFilterValue: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const QueryFilterValue = routing.QueryFilterValue

// QuerySortValue is routing.QuerySortValue: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const QuerySortValue = routing.QuerySortValue

// QueryLimit is routing.QueryLimit: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const QueryLimit = routing.QueryLimit

// QueryOffset is routing.QueryOffset: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const QueryOffset = routing.QueryOffset

// QueryField is routing.QueryField: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
type QueryField = routing.QueryField

// QuerySchema is routing.QuerySchema: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
type QuerySchema = routing.QuerySchema

// TimeType is routing.TimeType: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
func TimeType() reflect.Type {
	return routing.TimeType()
}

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

// CompileQuery is routing.CompileQuery: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
func CompileQuery(typ reflect.Type) (QuerySchema, error) {
	return routing.CompileQuery(typ)
}

// QueryRefusal is routing.QueryRefusal: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
type QueryRefusal = routing.QueryRefusal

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
			accepted, refusal := field.Decode(values, present, value.FieldByIndex(field.Index), d.list)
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

// SoleValue is routing.SoleValue: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
func SoleValue(values []string) string {
	return routing.SoleValue(values)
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
	decoded := &v2Request{}
	if read, ok := decodedV2(r); ok {
		copied := *read
		decoded = &copied
	}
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

func (d *v2Decoder) readJSON(r *http.Request, decoded *v2Request) error {
	if d.optional && r.ContentLength == 0 {
		decoded.body = reflect.Zero(d.bodyType).Interface()
		return nil
	}
	if refusal := jsonContentTypeRefusal(r); refusal != nil {
		if decoded.delegated {
			return delegationRefusal("this operation accepts JSON text, not an upload or form")
		}
		return refusal
	}
	data, err := readBounded(r, d.bodyLimit)
	if err != nil {
		return err
	}
	if d.optional && len(data) == 0 {
		decoded.body = reflect.Zero(d.bodyType).Interface()
		return nil
	}
	if decoded.delegated {
		if json.Unmarshal(data, &decoded.members) == nil {
			if err := delegationBodyRefusal(apiRoute{Delegation: d.delegation, DelegationState: d.delegationState}, decoded.members, data); err != nil {
				return err
			}
		}
	}
	typ, err := d.armOf(r, data)
	if err != nil {
		return err
	}
	value := reflect.New(typ)
	r.Body = io.NopCloser(bytes.NewReader(data))
	read := readJSONBody
	if d.textChecked {
		read = readJSONBodyAllowingNUL
	}
	if _, err := read(r, value.Interface(), d.bodyLimit.Bytes, d.tooLarge); err != nil {
		return err
	}
	logUndeclaredMembers(r, value.Interface(), data)
	r.Body = io.NopCloser(bytes.NewReader(data))
	if decoded.members == nil {
		var members map[string]json.RawMessage
		if json.Unmarshal(data, &members) == nil {
			decoded.members = members
		}
	}
	decoded.raw = data
	decoded.body = value.Elem().Interface()
	return nil
}

func (d *v2Decoder) armOf(r *http.Request, data []byte) (reflect.Type, error) {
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
			return nil, errorf(apicode.StateInvalid, "state must be one of %s", strings.Join(arms, ", "))
		}
		return d.arms[*head.State], nil
	}
	kind, named := r.PathValue("kind"), PatternNames(d.pattern, "kind")
	if !named {
		var head struct {
			Kind *string `json:"kind"`
		}
		if json.Unmarshal(data, &head) == nil && head.Kind != nil {
			kind = *head.Kind
		}
	}
	if d.arms[kind] == nil {
		return nil, errorf(apicode.InvalidKind, "kind must be one of %s", strings.Join(arms, ", "))
	}
	return d.arms[kind], nil
}

// PatternNames is routing.PatternNames: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
func PatternNames(pattern, name string) bool {
	return routing.PatternNames(pattern, name)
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
	if refusal := unstorableForm(form.Value); refusal != nil {
		return refusal
	}
	fields, err := uploadFields(d.bodyType, form.Value)
	if err != nil {
		return err
	}
	value := reflect.New(d.bodyType)
	if err := json.Unmarshal(fields, value.Interface()); err != nil {
		return errorf(apicode.InvalidBody, "an upload's field holds no value of its member: %v", err)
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
	decoded.body = value.Elem().Interface()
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
