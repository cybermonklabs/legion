package listenerwire

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"strings"
)

// DecodeRoleClaimRequest reads raw as a role claim's request (RoleClaimRequest) with every
// refusal of RoleClaimRequestSchema in packages/contracts: a required key that is absent, a key
// the request does not name, a null, a value of another type, and a value the schema bounds out.
// A request without client_instance_id is refused, never read as the session's connections that
// name no process, which the empty string is.
func DecodeRoleClaimRequest(raw []byte) (RoleClaimRequest, error) {
	var request RoleClaimRequest
	if err := decodeRoleClaim(raw, &request); err != nil {
		return RoleClaimRequest{}, fmt.Errorf("role claim request: %w", err)
	}
	if err := request.validate(); err != nil {
		return RoleClaimRequest{}, fmt.Errorf("role claim request: %w", err)
	}
	return request, nil
}

// DecodeRoleClaimAnswer reads raw as the answer to a granted role claim (RoleClaimAnswer) with
// every refusal of RoleClaimAnswerSchema in packages/contracts, at every depth: a project without
// handled_position or expiry_floor is refused, never read as position 0, and a holder without
// client_instance_id is refused, never read as the session's connections that name no process.
func DecodeRoleClaimAnswer(raw []byte) (RoleClaimAnswer, error) {
	var answer RoleClaimAnswer
	if err := decodeRoleClaim(raw, &answer); err != nil {
		return RoleClaimAnswer{}, fmt.Errorf("role claim answer: %w", err)
	}
	if err := answer.validate(); err != nil {
		return RoleClaimAnswer{}, fmt.Errorf("role claim answer: %w", err)
	}
	return answer, nil
}

// decodeRoleClaim reads raw into value, a pointer to one of the generated role claim types, as
// JSON.parse and the zod schema the type was generated from read it, where encoding/json reads it
// otherwise: it refuses an absent required key, which encoding/json leaves at its zero value; a
// null, which it reads as the zero value too; and a key the type does not name, which it drops,
// or takes for a field whose name differs only in case. It reads an integer by its value, which
// encoding/json refuses in a spelling such as 1.0 or 1e0 (roleClaimInteger). A field whose tag
// has no omitempty is required, which is how gen-go.ts writes the schema's required keys.
func decodeRoleClaim(raw []byte, value any) error {
	return roleClaimValue(raw, reflect.ValueOf(value).Elem(), "")
}

// roleClaimValue reads raw, the JSON at path, into value. It refuses a struct's object or a map's
// that holds a null, and a struct's that lacks a required key or holds a key no field's tag names
// exactly. roleClaimInteger reads an integer, and encoding/json every other value.
func roleClaimValue(raw json.RawMessage, value reflect.Value, path string) error {
	switch {
	case value.Kind() == reflect.Struct:
		var members map[string]json.RawMessage
		if err := json.Unmarshal(raw, &members); err != nil || members == nil {
			return fmt.Errorf("%s is not a JSON object", roleClaimPath(path, ""))
		}
		named := make(map[string]bool, value.NumField())
		for field, slot := range value.Fields() {
			key, options, _ := strings.Cut(field.Tag.Get("json"), ",")
			named[key] = true
			member, present := members[key]
			if !present {
				if options != "omitempty" {
					return fmt.Errorf("%s is required", roleClaimPath(path, key))
				}
				continue
			}
			if err := roleClaimMember(member, slot, roleClaimPath(path, key)); err != nil {
				return err
			}
		}
		for key := range members {
			if !named[key] {
				return fmt.Errorf("%s is not a field of %s", roleClaimPath(path, key), value.Type().Name())
			}
		}
	case value.Kind() == reflect.Map:
		var entries map[string]json.RawMessage
		if err := json.Unmarshal(raw, &entries); err != nil || entries == nil {
			return fmt.Errorf("%s is not a JSON object", roleClaimPath(path, ""))
		}
		read := reflect.MakeMapWithSize(value.Type(), len(entries))
		for key, entry := range entries {
			item := reflect.New(value.Type().Elem()).Elem()
			if err := roleClaimMember(entry, item, roleClaimPath(path, key)); err != nil {
				return err
			}
			read.SetMapIndex(reflect.ValueOf(key), item)
		}
		value.Set(read)
	case value.CanInt() || value.CanUint():
		return roleClaimInteger(raw, value, path)
	default:
		if err := json.Unmarshal(raw, value.Addr().Interface()); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	}
	return nil
}

// roleClaimMember refuses a null member at path and reads a present one into value.
func roleClaimMember(raw json.RawMessage, value reflect.Value, path string) error {
	if bytes.Equal(raw, []byte("null")) {
		return fmt.Errorf("%s is null", path)
	}
	return roleClaimValue(raw, value, path)
}

// roleClaimInteger reads raw, the JSON at path, into value, an integer, as JSON.parse and zod read
// it: JSON.parse reads a number as the double nearest it, so 1.0, 1e0 and 10E-1 are each 1, and
// zod refuses a double with a fraction. encoding/json reads an integer's text with
// strconv.ParseInt or ParseUint, which refuse each of those spellings; its float64 is the double
// JSON.parse reads, and it refuses a number past the largest double, which JSON.parse reads as
// Infinity and zod refuses too. The generated validate holds the value to the schema's bounds.
func roleClaimInteger(raw json.RawMessage, value reflect.Value, path string) error {
	var number float64
	if err := json.Unmarshal(raw, &number); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	switch {
	case number != math.Trunc(number):
		return fmt.Errorf("%s is not an integer", path)
	case value.CanInt() && number >= -0x1p63 && number < 0x1p63 && !value.OverflowInt(int64(number)):
		value.SetInt(int64(number))
	case value.CanUint() && number >= 0 && number < 0x1p64 && !value.OverflowUint(uint64(number)):
		value.SetUint(uint64(number))
	default:
		return fmt.Errorf("%s is out of the range of %s", path, value.Type())
	}
	return nil
}

// roleClaimPath is the dotted path of key below path, as a refusal names it; the whole body is
// "the body".
func roleClaimPath(path, key string) string {
	switch {
	case path == "" && key == "":
		return "the body"
	case path == "":
		return key
	case key == "":
		return path
	}
	return path + "." + key
}
