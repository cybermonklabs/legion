package routing

import (
	"encoding"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"

	"github.com/danielgtaylor/huma/v2/validation"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/text/nuljson"
)

// ReadJSON is the one read of a JSON body where Huma reads the request, which Huma and the chain's own
// look at the body both make. A member matches its name in the same case alone. A member given twice,
// of which encoding/json takes the last, and text that Dispatch cannot store are refused.
func ReadJSON(data []byte, into any) error {
	err := jsonv2.Unmarshal(data, into, json.DefaultOptionsV1(),
		jsontext.AllowDuplicateNames(false), jsontext.AllowInvalidUTF8(false), jsonv2.MatchCaseInsensitiveNames(false),
		json.ReportErrorsWithLegacySemantics(false))
	if err != nil {
		return err
	}
	if place, _, found := nuljson.NulInJSON("", data); found {
		return fmt.Errorf("%s holds %s", place, unstorable)
	}
	return nil
}

// RefuseBody is the refusal of a body that ReadJSON refused with err, for the chain, which reads the body
// before Huma does. It names the member and the type that it takes as Huma's own check would.
func RefuseBody(err error) error {
	var at jsontext.Pointer
	said := strings.TrimPrefix(err.Error(), "jsontext: ")
	if written, ok := errors.AsType[*jsontext.SyntacticError](err); ok {
		at = written.JSONPointer
	}
	if typed, ok := errors.AsType[*jsonv2.SemanticError](err); ok {
		at, said = typed.JSONPointer, expectedValue(typed.GoType)
		if typed.Err != nil && !errors.Is(typed.Err, strconv.ErrSyntax) {
			said = typed.Err.Error()
		}
	}
	place, input := "body", ""
	for name := range at.Tokens() {
		if input == "" {
			input = name
		}
		if _, err := strconv.Atoi(name); err == nil {
			place += "[" + name + "]"
			continue
		}
		place += "." + name
	}
	return apicode.RefuseInput(input, apicode.InvalidInput, "%s: %s", place, said)
}

func expectedValue(typ reflect.Type) string {
	if typ == nil {
		return "the value cannot be read"
	}
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if reflect.PointerTo(typ).Implements(reflect.TypeFor[encoding.TextUnmarshaler]()) {
		return validation.MsgExpectedString
	}
	switch typ.Kind() {
	case reflect.String:
		return validation.MsgExpectedString
	case reflect.Bool:
		return validation.MsgExpectedBoolean
	case reflect.Float32, reflect.Float64:
		return validation.MsgExpectedNumber
	case reflect.Slice, reflect.Array:
		return validation.MsgExpectedArray
	case reflect.Struct, reflect.Map:
		return validation.MsgExpectedObject
	default:
		return validation.MsgExpectedInteger
	}
}
