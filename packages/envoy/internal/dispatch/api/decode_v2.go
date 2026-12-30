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
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
)

const uploadFilePart = "file"

func withDecodedV2(r *http.Request, decoded *core.V2Request) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), core.V2RequestKey{}, decoded))
}

func markedDelegated(r *http.Request) *http.Request {
	marked := &core.V2Request{}
	if read, ok := core.DecodedV2(r); ok {
		copied := *read
		marked = &copied
	}
	marked.Delegated = true
	return withDecodedV2(r, marked)
}

type v2DecoderKey struct {
	pattern     string
	queryType   reflect.Type
	bodyType    reflect.Type
	bodyKind    bodyKind
	optional    bool
	textChecked bool
	list        core.ListBoundsForAPI
	bodyLimit   core.RouteBodyLimit
	noSession   bool
	sensitive   bool
}

type v2Decoder struct {
	v2DecoderKey
	arms     map[string]reflect.Type
	query    core.QuerySchema
	tooLarge *apicode.Refused
}

var (
	v2DecodersMu sync.Mutex
	v2Decoders   = map[v2DecoderKey][]*v2Decoder{}
)

func cachedV2Decoder(key v2DecoderKey, body core.RequestBodyForAPI) (*v2Decoder, error) {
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

func newV2Decoder(route core.ApiRoute) (*v2Decoder, error) {
	return cachedV2Decoder(v2DecoderKey{
		pattern: route.Pattern, queryType: reflect.TypeOf(route.Query),
		bodyType: reflect.TypeOf(route.Body.Type), bodyKind: route.Body.Kind,
		optional: route.Body.Optional, textChecked: route.Body.TextChecked,
		list: route.List, bodyLimit: route.BodyLimitForAPI(),
		noSession: route.NoSession, sensitive: route.Body.Sensitive,
	}, route.Body)
}

func buildV2Decoder(key v2DecoderKey, body core.RequestBodyForAPI) (*v2Decoder, error) {
	query, err := core.V2QuerySchemaFor(key.queryType)
	if err != nil {
		return nil, fmt.Errorf("its Query: %w", err)
	}
	if _, pages := query.Field("limit"); pages && !key.list.Whole && key.list != (core.ListBoundsForAPI{}) &&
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
	return &v2Decoder{v2DecoderKey: key, arms: arms, query: query, tooLarge: core.BodyLimitRefusal(key.bodyLimit)}, nil
}

func mustV2Decoder(route core.ApiRoute) *v2Decoder {
	decoder, err := newV2Decoder(route)
	if err != nil {
		panic(fmt.Sprintf("%s %s: %v", route.Method, route.Pattern, err))
	}
	return decoder
}

func decodeV2Request(r *http.Request, route core.ApiRoute) (*http.Request, error) {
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

func (s *server) writeV2DecodeError(w http.ResponseWriter, r *http.Request, err error) {
	var unknown *queryKeyUnknownError
	if errors.As(err, &unknown) {
		core.WriteBody(w, r, apicode.QueryKeyUnknown, 0, func(name string) any {
			return core.QueryKeyUnknownBody{Code: name, Error: unknown.Error(), Key: unknown.key, Declared: unknown.declared}
		})
		return
	}
	s.WriteHandlerError(w, r, err)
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
	case core.BodyJSONForAPI, core.BodyStateUnionForAPI, core.BodyKindUnionForAPI:
	default:
		return handler
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if decoded, ok := core.DecodedV2(r); ok && decoded.BodyRead && decoded.Delegated {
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
	if decoder.bodyKind != core.BodyUploadForAPI {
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

func (d *v2Decoder) readQuery(r *http.Request) (*http.Request, error) {
	given, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return r, core.Errorf(apicode.InvalidQuery, "the query is no query string the decoder can read: %v", err)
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
	decoded := &core.V2Request{Values: map[string][]string{}}
	if sessions := given["session"]; len(sessions) > 0 {
		if len(sessions) > 1 {
			return r, core.Errorf(apicode.InvalidQuery, "session is given %d times; it names one session", len(sessions))
		}
		decoded.Values["session"] = sessions
	}
	if d.query.Type != nil {
		value := reflect.New(d.query.Type).Elem()
		for _, field := range d.query.Fields {
			values, present := given[field.Key]
			accepted, refusal := field.Decode(values, present, value.FieldByIndex(field.Index), d.list)
			if refusal != nil {
				return r, core.Errorf(refusal.Code, "%s", refusal.Message)
			}
			if present {
				decoded.Values[field.Key] = accepted
			}
		}
		if refusal := d.query.HoldIncludedPage(value, decoded.Values, d.list); refusal != nil {
			return r, core.Errorf(refusal.Code, "%s", refusal.Message)
		}
		decoded.Query = value.Interface()
	}
	return withDecodedV2(r, decoded), nil
}

func checkV2Body(body core.RequestBodyForAPI) error {
	switch body.Kind {
	case core.BodyJSONForAPI, core.BodyUploadForAPI:
		if body.Type == nil || reflect.TypeOf(body.Type).Kind() == reflect.Pointer {
			return errors.New("a JSON body or an upload names the zero value of its type, never nil and never a pointer")
		}
		if body.Kind == core.BodyUploadForAPI && reflect.TypeOf(body.Type).Kind() != reflect.Struct {
			return errors.New("an upload's type is a struct, whose members are the form's fields")
		}
	case core.BodyStateUnionForAPI, core.BodyKindUnionForAPI:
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
	case core.BodyJSONForAPI, core.BodyStateUnionForAPI, core.BodyKindUnionForAPI:
		if err := d.readJSON(r, decoded); err != nil {
			return r, err
		}
	case core.BodyUploadForAPI:
		if err := d.readUpload(r, decoded); err != nil {
			return r, err
		}
	default:
		return r, nil
	}
	decoded.BodyRead = true
	return withDecodedV2(r, decoded), nil
}

func heldV2Request(r *http.Request) *core.V2Request {
	if read, ok := core.DecodedV2(r); ok {
		copied := *read
		return &copied
	}
	return &core.V2Request{}
}

func (d *v2Decoder) readJSON(r *http.Request, decoded *core.V2Request) error {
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
	if refusal := core.JsonContentTypeRefusal(r); refusal != nil {
		if heldV2Request(r).Delegated {
			return nil, core.DelegationRefusal("this operation accepts JSON text, not an upload or form")
		}
		return nil, refusal
	}
	return core.ReadBounded(r, d.bodyLimit)
}

func keepJSONBody(r *http.Request, decoded, read *core.V2Request, data []byte) {
	if read.Raw != nil {
		core.LogUndeclaredMembers(r, read.Body, data)
		r.Body = io.NopCloser(bytes.NewReader(data))
	}
	decoded.Body, decoded.Members, decoded.Raw = read.Body, read.Members, read.Raw
}

func withJSONBody(r *http.Request, read *core.V2Request, data []byte) *http.Request {
	decoded := heldV2Request(r)
	keepJSONBody(r, decoded, read, data)
	decoded.BodyRead = true
	return withDecodedV2(r, decoded)
}

func (d *v2Decoder) decodeBody(path core.PathValues, data []byte) (*core.V2Request, error) {
	decoded := &core.V2Request{BodyRead: true}
	if d.optional && len(data) == 0 {
		decoded.Body = reflect.Zero(d.bodyType).Interface()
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
	read, err := core.DecodeJSONValue(bytes.NewReader(data), value.Interface(), d.tooLarge)
	if err == nil && !d.textChecked {
		if refusal := core.UnstorableJSON("", read); refusal != nil {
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
	if err := json.Unmarshal(data, &decoded.Members); err != nil {
		return nil, core.InvalidJSONBody(err)
	}
	decoded.Raw = data
	decoded.Body = value.Elem().Interface()
	return decoded, nil
}

type bodyInputRefusal struct {
	input   string
	refusal error
}

func (e *bodyInputRefusal) Error() string { return e.refusal.Error() }

func (e *bodyInputRefusal) Unwrap() error { return e.refusal }

func (d *v2Decoder) armOf(path core.PathValues, data []byte) (reflect.Type, error) {
	if d.bodyKind != core.BodyStateUnionForAPI && d.bodyKind != core.BodyKindUnionForAPI {
		return d.bodyType, nil
	}
	if !json.Valid(data) {
		return nil, core.Errorf(apicode.InvalidJSON, "invalid JSON body")
	}
	arms := slices.Sorted(maps.Keys(d.arms))
	if d.bodyKind == core.BodyStateUnionForAPI {
		var head struct {
			State *string `json:"state"`
		}
		if json.Unmarshal(data, &head) != nil || head.State == nil || d.arms[*head.State] == nil {
			return nil, &bodyInputRefusal{input: "state", refusal: core.Errorf(apicode.StateInvalid, "state must be one of %s", strings.Join(arms, ", "))}
		}
		return d.arms[*head.State], nil
	}
	kind, named := path.PathValue("kind"), core.PatternNames(d.pattern, "kind")
	if !named {
		var head struct {
			Kind *string `json:"kind"`
		}
		if json.Unmarshal(data, &head) == nil && head.Kind != nil {
			kind = *head.Kind
		}
	}
	if d.arms[kind] == nil {
		return nil, &bodyInputRefusal{input: "kind", refusal: core.Errorf(apicode.InvalidKind, "kind must be one of %s", strings.Join(arms, ", "))}
	}
	return d.arms[kind], nil
}

func (d *v2Decoder) readUpload(r *http.Request, decoded *core.V2Request) error {
	contentType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if contentType != "multipart/form-data" {
		return d.readJSON(r, decoded)
	}
	limit := d.bodyLimit
	r.Body = http.MaxBytesReader(core.MaxBytesDiscarder{}, r.Body, limit.Bytes)
	reader, err := r.MultipartReader()
	if err != nil {
		return core.Errorf(apicode.InvalidBody, "invalid multipart body: %v", err)
	}
	form, err := reader.ReadForm(1 << 20)
	if err != nil {
		var tooLarge *http.MaxBytesError
		var spool *fs.PathError
		switch {
		case errors.As(err, &tooLarge):
			return core.BodyLimitRefusal(limit)
		case errors.Is(err, multipart.ErrMessageTooLarge):
			return core.Errorf(apicode.CapExceededTooLarge, "the upload's form fields are too large to read")
		case errors.As(err, &spool):
			return fmt.Errorf("spool a multipart upload: %w", err)
		}
		return core.Errorf(apicode.InvalidBody, "invalid multipart body: %v", err)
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
	declared := core.MembersDeclaredBy(d.bodyType)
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
	decoded.Body = body
	files := form.File[uploadFilePart]
	switch len(files) {
	case 0:
		return nil
	case 1:
	default:
		return core.Errorf(apicode.InvalidBody, "an upload holds one %s part; this one holds %d", uploadFilePart, len(files))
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
	decoded.File = &core.UploadFile{Name: files[0].Filename, ContentType: files[0].Header.Get("Content-Type"), Content: content}
	return nil
}

func decodeUploadForm(typ reflect.Type, values map[string][]string) (any, error) {
	if refusal := core.UnstorableForm(values); refusal != nil {
		return nil, refusal
	}
	fields, err := uploadFields(typ, values)
	if err != nil {
		return nil, err
	}
	if refusal := core.UnstorableJSON("", fields); refusal != nil {
		return nil, refusal
	}
	value := reflect.New(typ)
	if err := json.Unmarshal(fields, value.Interface()); err != nil {
		return nil, core.Errorf(apicode.InvalidBody, "an upload's field holds no value of its member: %s", core.JSONFaultText(err))
	}
	return value.Elem().Interface(), nil
}

func uploadFields(typ reflect.Type, values map[string][]string) ([]byte, error) {
	object := map[string]json.RawMessage{}
	for index := range typ.NumField() {
		field := typ.Field(index)
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if !apiform.OnWire(field) || name == "-" {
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
			return nil, core.Errorf(apicode.InvalidBody, "the upload's field %s is given %d times; it takes one value", name, len(given))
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
			return nil, core.Errorf(apicode.InvalidBody, "the upload's field %s holds no JSON value", name)
		}
		object[name] = json.RawMessage(given[0])
	}
	return json.Marshal(object)
}

func undecodableRoutes(routes []core.ApiRoute) []string {
	var faults []string
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		if (!route.Decoded() || route.Body.Sensitive ||
			(route.Body.Kind != core.BodyJSONForAPI && route.Body.Kind != core.BodyStateUnionForAPI && route.Body.Kind != core.BodyKindUnionForAPI)) &&
			core.AddressesSessions(route.Body) {
			faults = append(faults, name+": its Body implements routing.SessionAddressing, which requires a non-sensitive JSON body decoded before the authority gate")
		}
		switch {
		case route.Decoded():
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
