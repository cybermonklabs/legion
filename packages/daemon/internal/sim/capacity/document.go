package capacity

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// The census reading and the arrival manifest are each one JSON object in canonical key order:
// every struct below them declares its fields in the byte order of their JSON names, so
// json.MarshalIndent writes each object's members sorted and one value has one spelling, and
// a document's digest is the SHA-256 of its bytes.

// WriteDocument writes v as two-space indented JSON and a newline to path (encodeDocument),
// through window.WriteFile's atomic replacement, and answers the bytes' lower-case hex SHA-256 and
// their length: the writer of every document of this package's, and of another package that
// writes one to the same rules (task cr-compare's stream and summary reports).
func WriteDocument(what, path string, v any) (string, int64, error) {
	data, err := encodeDocument(v)
	if err != nil {
		return "", 0, fmt.Errorf("%s: encode %s: %w", what, path, err)
	}
	err = window.WriteFile(what, path, func(file io.Writer) error {
		if _, err := file.Write(data); err != nil {
			return fmt.Errorf("%s: write %s: %w", what, path, err)
		}
		return nil
	})
	if err != nil {
		return "", 0, err
	}
	return digestOf(data), int64(len(data)), nil
}

// encodeDocument is the bytes WriteDocument writes of v: two-space indented JSON and a newline,
// each member in its struct's declared order, so a struct that declares its fields in the byte
// order of their JSON names gives one spelling of one value.
func encodeDocument(v any) ([]byte, error) {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

// DocumentDigest is the lower-case hex SHA-256 of the bytes WriteDocument would write of v: the
// digest a document is named by where it is built in memory and written nowhere, as the policies
// of a candidate run's baseline are (task cr-compare).
func DocumentDigest(v any) (string, error) {
	data, err := encodeDocument(v)
	if err != nil {
		return "", err
	}
	return digestOf(data), nil
}

// readDocument decodes the one JSON object path holds into v, a pointer to a document struct,
// and answers the file's lower-case hex SHA-256. It refuses a member v does not declare, a
// name that differs from a declared one only in case, a name given twice, anything after the
// object, and, at every level, a member v declares that the file lacks or holds as null where
// v's field is no pointer (requireMembers).
func readDocument(what, path string, v any) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("%s: read %s: %w", what, path, err)
	}
	if err := DecodeDocument(data, v); err != nil {
		return "", fmt.Errorf("%s: read %s: %w", what, path, err)
	}
	return digestOf(data), nil
}

// DecodeDocument is readDocument's decoding of data into v, for every strict reader of a document's
// bytes: a reader of another package that holds a document of its own to the same rules (the raw
// reference file's lines, task cr-compare) calls it rather than a decoder of its own.
func DecodeDocument(data []byte, v any) error {
	if err := jsonv2.Unmarshal(data, v, jsonv2.RejectUnknownMembers(true)); err != nil {
		return err
	}
	return requireMembers("", data, reflect.TypeOf(v).Elem())
}

// digestOf is the lower-case hex SHA-256 of a document's bytes.
func digestOf(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

var jsonUnmarshaler = reflect.TypeFor[json.Unmarshaler]()

// requireMembers refuses data, the JSON of a value of type t at the member path at, where an
// object lacks a member its struct declares or a value is null where its field is no pointer.
// json leaves such a field at its zero value, so a reader that took it would read a missing
// seed as seed 0 and a missing list as an empty one. Only a pointer field may be null: that
// null is the document's explicit unknown. A member whose tag carries omitzero may be absent,
// which is what a writer makes of its nil value: a document that reads absent as unknown, as
// API-contract v18 reads a missing selection_rule, declares it so. A type that decodes itself
// (time.Time, Seed) is held by its own decoding.
func requireMembers(at string, data []byte, t reflect.Type) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		if t.Kind() == reflect.Pointer {
			return nil
		}
		if at == "" {
			return errors.New("the document is null")
		}
		return fmt.Errorf("%s is null, and only a nullable member may be", at)
	}
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if reflect.PointerTo(t).Implements(jsonUnmarshaler) {
		return nil
	}
	switch t.Kind() {
	case reflect.Struct:
		var members map[string]json.RawMessage
		if err := json.Unmarshal(data, &members); err != nil {
			return fmt.Errorf("%s: %w", at, err)
		}
		for i := range t.NumField() {
			field := t.Field(i)
			name, options, _ := strings.Cut(field.Tag.Get("json"), ",")
			member := name
			if at != "" {
				member = at + "." + name
			}
			value, held := members[name]
			if !held {
				if slices.Contains(strings.Split(options, ","), "omitzero") {
					continue
				}
				return fmt.Errorf("%s is missing", member)
			}
			if err := requireMembers(member, value, field.Type); err != nil {
				return err
			}
		}
	case reflect.Slice:
		var items []json.RawMessage
		if err := json.Unmarshal(data, &items); err != nil {
			return fmt.Errorf("%s: %w", at, err)
		}
		for i, item := range items {
			if err := requireMembers(fmt.Sprintf("%s[%d]", at, i), item, t.Elem()); err != nil {
				return err
			}
		}
	}
	return nil
}

// isUTC says whether t is a set instant written in UTC, as every time of a census reading and a
// manifest is.
func isUTC(t time.Time) bool { return !t.IsZero() && t.Location() == time.UTC }

// isSecond says whether t is a whole second: a census ready second and a copy's arrival are.
func isSecond(t time.Time) bool { return t.Equal(t.Truncate(time.Second)) }

// isDecimalID says whether id is a GitHub numeric id as the documents write every id, a
// decimal string with no sign and no leading zero.
func isDecimalID(id string) bool {
	if id == "" || id[0] == '0' {
		return false
	}
	for i := range len(id) {
		if id[i] < '0' || id[i] > '9' {
			return false
		}
	}
	return true
}

// compareDecimalIDs orders two ids isDecimalID accepts by their numbers.
func compareDecimalIDs(a, b string) int {
	if len(a) != len(b) {
		return len(a) - len(b)
	}
	return strings.Compare(a, b)
}

// ascending says whether each item comes strictly after the one before it under compare, so
// a list is in its canonical order and holds each item once.
func ascending[T any](items []T, compare func(a, b T) int) bool {
	for i := 1; i < len(items); i++ {
		if compare(items[i-1], items[i]) >= 0 {
			return false
		}
	}
	return true
}
