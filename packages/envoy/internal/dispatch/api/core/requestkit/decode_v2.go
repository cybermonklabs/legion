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

	"reflect"
	"slices"

	"sync"

	"github.com/sjawhar/envoy/internal/contracts"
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
	Pattern     string             `json:"-" dispatch:"private"`
	QueryType   reflect.Type       `json:"-" dispatch:"private"`
	BodyType    reflect.Type       `json:"-" dispatch:"private"`
	BodyKind    BodyKind           `json:"-" dispatch:"private"`
	Optional    bool               `json:"-" dispatch:"private"`
	TextChecked bool               `json:"-" dispatch:"private"`
	List        routing.ListBounds `json:"-" dispatch:"private"`
	BodyLimit   routing.BodyLimit  `json:"-" dispatch:"private"`
	NoSession   bool               `json:"-" dispatch:"private"`
	HumaReads   bool               `json:"-" dispatch:"private"`
	Sensitive   bool               `json:"-" dispatch:"private"`
	Case        bool               `json:"-" dispatch:"private"`
	SwitchReads string             `json:"-" dispatch:"private"`
}

var (
	V2DecodersMu sync.Mutex
)

type QueryKeyUnknownError = routing.QueryKeyUnknownError

func (s *Server) WriteV2DecodeError(w http.ResponseWriter, r *http.Request, err error) {
	var unknown *QueryKeyUnknownError
	if errors.As(err, &unknown) {
		core.WriteBody(w, r, apicode.QueryKeyUnknown, 0, func(name string) any {
			return routing.QueryKeyUnknownBody{Code: name, Error: unknown.Error(), Key: unknown.Key, Declared: unknown.Declared}
		})
		return
	}
	s.WriteHandlerError(w, r, err)
}

func CheckV2Body(body routing.RequestBody) error {
	switch body.Kind {
	case routing.BodyJSON, routing.BodyUpload:
		if body.Type == nil || reflect.TypeOf(body.Type).Kind() == reflect.Pointer {
			return errors.New("a JSON body or an upload names the zero value of its type, never nil and never a pointer")
		}
		if body.Kind == routing.BodyUpload && reflect.TypeOf(body.Type).Kind() != reflect.Struct {
			return errors.New("an upload's type is a struct, whose members are the form's fields")
		}
	case routing.BodyStateUnion, routing.BodyKindUnion:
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
		return nil, core.InputErrorf(core.MistypedMember(err), apicode.InvalidBody, "an upload's field holds no value of its member: %s", core.JSONFaultText(err))
	}
	return value.Elem().Interface(), nil
}

// FormAsJSON is a form's fields as one JSON object, which Huma and the layers before it then read as they
// read a JSON body: text where the member of typ is text, and where typ declares none, so that a handler can
// refuse that field by its name; any other field is the JSON that it holds. It leaves out the field that only
// says how the page chose the file.
func FormAsJSON(typ reflect.Type, values map[string][]string) ([]byte, error) {
	members := map[string]reflect.Type{}
	core.EachDeclaredMember(typ, func(name string, member reflect.Type) { members[name] = member })
	object := map[string]json.RawMessage{}
	for _, name := range slices.Sorted(maps.Keys(values)) {
		if name == contracts.DispatchUploadSourceField {
			continue
		}
		given := values[name]
		if len(given) != 1 {
			return nil, core.InputErrorf(name, apicode.InvalidInput, "%s is given %d times; it takes one value", name, len(given))
		}
		if refusal := core.UnstorableText(name, name, given[0]); refusal != nil {
			return nil, core.InputErrorf(name, apicode.InvalidInput, "%s", refusal.Error())
		}
		field, isJSON := formField(members[name], given[0])
		if !isJSON {
			return nil, core.InputErrorf(name, apicode.InvalidInput, "%s holds no JSON value", name)
		}
		object[name] = field
	}
	return json.Marshal(object)
}

// formField is the JSON of a field whose member is of typ, which is nil for one that no type declares.
func formField(typ reflect.Type, given string) (field json.RawMessage, isJSON bool) {
	if typ != nil && typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if typ != nil && typ.Kind() != reflect.String {
		return json.RawMessage(given), json.Valid([]byte(given))
	}
	encoded, err := json.Marshal(given)
	return encoded, err == nil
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
			return nil, core.InputErrorf(name, apicode.InvalidBody, "the upload's field %s is given %d times; it takes one value", name, len(given))
		}
		field, isJSON := formField(members[name], given[0])
		if !isJSON {
			return nil, core.InputErrorf(name, apicode.InvalidBody, "the upload's field %s holds no JSON value", name)
		}
		object[name] = field
	}
	return json.Marshal(object)
}
