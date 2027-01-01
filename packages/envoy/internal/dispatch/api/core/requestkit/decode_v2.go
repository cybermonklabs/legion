package requestkit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"maps"

	"net/http"
	"net/url"

	"reflect"
	"slices"

	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

const UploadFilePart = "file"

func WithDecodedV2(r *http.Request, decoded *core.V2Request) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), core.V2RequestKey{}, decoded))
}

func MarkedDelegated(r *http.Request) *http.Request {
	marked := &core.V2Request{}
	if read, ok := core.DecodedV2(r); ok {
		copied := *read
		marked = &copied
	}
	marked.Delegated = true
	return WithDecodedV2(r, marked)
}

type V2DecoderKey struct {
	Pattern     string                `json:"-" dispatch:"private"`
	QueryType   reflect.Type          `json:"-" dispatch:"private"`
	BodyType    reflect.Type          `json:"-" dispatch:"private"`
	BodyKind    BodyKind              `json:"-" dispatch:"private"`
	Optional    bool                  `json:"-" dispatch:"private"`
	TextChecked bool                  `json:"-" dispatch:"private"`
	List        core.ListBoundsForAPI `json:"-" dispatch:"private"`
	BodyLimit   core.RouteBodyLimit   `json:"-" dispatch:"private"`
	NoSession   bool                  `json:"-" dispatch:"private"`
	Sensitive   bool                  `json:"-" dispatch:"private"`
	Case        bool                  `json:"-" dispatch:"private"`
	SwitchReads string                `json:"-" dispatch:"private"`
}

var (
	V2DecodersMu sync.Mutex
)

type QueryKeyUnknownError struct {
	Key      string   `json:"-" dispatch:"private"`
	Declared []string `json:"-" dispatch:"private"`
}

func (e *QueryKeyUnknownError) Error() string {
	return fmt.Sprintf("this route does not declare the query key %q; it declares %s", e.Key, strings.Join(e.Declared, ", "))
}

// RefuseUnknownParameter refuses the first parameter of given, by name, that neither query nor also
// declares. Each route takes session, but for one that says noSession.
func RefuseUnknownParameter(query routing.QuerySchema, noSession bool, given url.Values, also ...string) error {
	for _, key := range slices.Sorted(maps.Keys(given)) {
		if _, declared := query.Field(key); declared || key == "session" && !noSession || slices.Contains(also, key) {
			continue
		}
		declared := query.Declared()
		if noSession {
			declared = slices.DeleteFunc(declared, func(key string) bool { return key == "session" })
		}
		return &QueryKeyUnknownError{Key: key, Declared: declared}
	}
	return nil
}

func (s *Server) WriteV2DecodeError(w http.ResponseWriter, r *http.Request, err error) {
	var unknown *QueryKeyUnknownError
	if errors.As(err, &unknown) {
		core.WriteBody(w, r, apicode.QueryKeyUnknown, 0, func(name string) any {
			return core.QueryKeyUnknownBody{Code: name, Error: unknown.Error(), Key: unknown.Key, Declared: unknown.Declared}
		})
		return
	}
	s.WriteHandlerError(w, r, err)
}

func CheckV2Body(body core.RequestBodyForAPI) error {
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
			if name == "" || arm == nil || arm.Kind() == reflect.Pointer {
				return fmt.Errorf("its arm %q names no type, or a pointer", name)
			}
		}
		if body.Optional {
			return errors.New("a union is picked by a member of its body, so its body is never optional")
		}
	}
	return nil
}

func HeldV2Request(r *http.Request) *core.V2Request {
	if read, ok := core.DecodedV2(r); ok {
		copied := *read
		return &copied
	}
	return &core.V2Request{}
}

func KeepJSONBody(r *http.Request, decoded, read *core.V2Request, data []byte) {
	if read.Raw != nil {
		core.LogUndeclaredMembers(r, read.Body, data)
		r.Body = io.NopCloser(bytes.NewReader(data))
	}
	decoded.Body, decoded.Members, decoded.Raw = read.Body, read.Members, read.Raw
}

func WithJSONBody(r *http.Request, read *core.V2Request, data []byte) *http.Request {
	decoded := HeldV2Request(r)
	KeepJSONBody(r, decoded, read, data)
	decoded.BodyRead = true
	return WithDecodedV2(r, decoded)
}

type BodyInputRefusal struct {
	Input   string `json:"-" dispatch:"private"`
	Refusal error  `json:"-" dispatch:"private"`
}

func (e *BodyInputRefusal) Error() string { return e.Refusal.Error() }

func (e *BodyInputRefusal) Unwrap() error { return e.Refusal }

func DecodeUploadForm(typ reflect.Type, values map[string][]string) (any, error) {
	if refusal := documentkit.UnstorableForm(values); refusal != nil {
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
	members := map[string]reflect.Type{}
	core.EachDeclaredMember(typ, func(name string, member reflect.Type) { members[name] = member })
	object := map[string]json.RawMessage{}
	for _, name := range slices.Sorted(maps.Keys(members)) {
		given, ok := values[name]
		if !ok {
			continue
		}
		if len(given) != 1 {
			return nil, core.Errorf(apicode.InvalidBody, "the upload's field %s is given %d times; it takes one value", name, len(given))
		}
		member := members[name]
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
