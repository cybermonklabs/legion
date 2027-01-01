package codegraphbases

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"time"
	"unicode"
)

var storeRecordFields sync.Map

type storeRecordField struct {
	name   string
	typeOf reflect.Type
}

type engineDescriptorNames struct {
	CLI                  string                   `json:"cli"`
	Extraction           int                      `json:"extraction"`
	Schema               int                      `json:"schema"`
	Search               int                      `json:"search"`
	ResolutionInputs     int                      `json:"resolutionInputs"`
	Overlay              int                      `json:"overlay"`
	AmbiguousNameCeiling int                      `json:"ambiguousNameCeiling"`
	ParseTimeoutMS       int                      `json:"parseTimeoutMs"`
	ValueReferences      bool                     `json:"valueReferences"`
	Settings             engineDescriptorSettings `json:"settings"`
}

type engineDescriptorSettings struct {
	ParseTimeoutMS int  `json:"CODEGRAPH_PARSE_TIMEOUT_MS"`
	ValueRefs      bool `json:"CODEGRAPH_VALUE_REFS"`
}

type engineIdentityNames struct {
	EngineID
	Engine engineDescriptorNames `json:"engine"`
}

type resolverOperationNames struct {
	Op          string   `json:"op"`
	Path        string   `json:"path"`
	Profile     string   `json:"profile"`
	MaxBytes    int64    `json:"maxBytes"`
	Entries     string   `json:"entries"`
	Skip        []string `json:"skip"`
	Dot         bool     `json:"dot"`
	Name        string   `json:"name"`
	PackageName string   `json:"packageName"`
}

type resolverInputNames struct {
	Kind   string                 `json:"kind"`
	Input  string                 `json:"input"`
	Detail string                 `json:"detail"`
	Answer string                 `json:"answer"`
	Op     resolverOperationNames `json:"op"`
	Digest string                 `json:"digest"`
}

type manifestNames struct {
	Manifest
	Engine                  engineDescriptorNames `json:"engine"`
	ResolutionInputs        []resolverInputNames  `json:"resolutionInputs"`
	Files                   []manifestFileNames   `json:"files"`
	ExtractionInputs        json.RawMessage       `json:"extractionInputs"`
	ExtractionContextDigest string                `json:"extractionContextDigest"`
}

type manifestFileNames struct {
	ManifestFile
	Size        int64  `json:"size"`
	ContentHash string `json:"contentHash"`
	Language    string `json:"language"`
}

func decodeStoreRecord[T any](data []byte, out *T) error {
	decoder := jsontext.NewDecoder(bytes.NewReader(data))
	recordType := reflect.TypeFor[T]()
	switch recordType {
	case reflect.TypeFor[EngineID]():
		recordType = reflect.TypeFor[engineIdentityNames]()
	case reflect.TypeFor[Manifest]():
		recordType = reflect.TypeFor[manifestNames]()
	}
	if err := checkStoreRecordNames(decoder, recordType); err != nil {
		return storeDecodeError(recordType, err)
	}
	if err := jsonv2.Unmarshal(data, out); err != nil {
		return storeDecodeError(recordType, err)
	}
	return nil
}

var (
	errStoreMemberPair = errors.New("two member names differ only in case")
	errStoreMemberCase = errors.New("a member name is spelled in another case")
)

type storeNameError struct {
	class   error
	pointer jsontext.Pointer
	text    string
}

func (e *storeNameError) Error() string { return e.text }
func (e *storeNameError) Unwrap() error { return e.class }

type withheldDecodeError struct {
	class   string
	pointer jsontext.Pointer
	err     error
}

func (e *withheldDecodeError) Error() string {
	text := ErrObjectIntegrity.Error() + ": " + e.class
	if e.pointer != "" {
		text += " at " + string(e.pointer)
	}
	return text
}

func (e *withheldDecodeError) Unwrap() []error { return []error{ErrObjectIntegrity, e.err} }

func storeDecodeError(recordType reflect.Type, err error) error {
	switch recordType {
	case reflect.TypeFor[storedIndex](), reflect.TypeFor[indexedEntry](), reflect.TypeFor[Index](),
		reflect.TypeFor[Entry](), reflect.TypeFor[manifestNames]():
	default:
		return fmt.Errorf("%w: %w", ErrObjectIntegrity, err)
	}
	var (
		name      *storeNameError
		parse     *time.ParseError
		semantic  *jsonv2.SemanticError
		syntactic *jsontext.SyntacticError
		pointer   jsontext.Pointer
		class     = "invalid JSON"
	)
	switch {
	case errors.As(err, &name):
		class, pointer = name.class.Error(), name.pointer
	case errors.As(err, &semantic):
		class, pointer = "a value does not fit the record", semantic.JSONPointer
		if errors.As(err, &parse) {
			class = "invalid time value"
		}
	case errors.As(err, &syntactic):
		class, pointer = "invalid JSON syntax", syntactic.JSONPointer
		if errors.Is(err, jsontext.ErrDuplicateName) {
			class = "a member name appears twice"
		}
	}
	return &withheldDecodeError{class: class, pointer: schemaPointer(recordType, pointer), err: err}
}

func schemaPointer(typeOf reflect.Type, pointer jsontext.Pointer) jsontext.Pointer {
	var kept jsontext.Pointer
	for token := range pointer.Tokens() {
		for typeOf.Kind() == reflect.Pointer {
			typeOf = typeOf.Elem()
		}
		switch {
		case typeOf == reflect.TypeFor[json.RawMessage]() || typeOf == reflect.TypeFor[jsontext.Value]() || typeOf == reflect.TypeFor[time.Time]():
			return kept
		case typeOf.Kind() == reflect.Struct:
			field, known := fieldsForStoreRecord(typeOf)[foldStoreRecordName(token)]
			if !known || field.name != token {
				return kept
			}
			typeOf = field.typeOf
		case typeOf.Kind() == reflect.Slice || typeOf.Kind() == reflect.Array:
			if token == "" || strings.Trim(token, "0123456789") != "" {
				return kept
			}
			typeOf = typeOf.Elem()
		default:
			return kept
		}
		kept = kept.AppendToken(token)
	}
	return kept
}

func checkStoreRecordNames(decoder *jsontext.Decoder, typeOf reflect.Type) error {
	for typeOf != nil && typeOf.Kind() == reflect.Pointer {
		typeOf = typeOf.Elem()
	}
	if typeOf == nil || typeOf == reflect.TypeFor[json.RawMessage]() || typeOf == reflect.TypeFor[jsontext.Value]() {
		return decoder.SkipValue()
	}
	switch decoder.PeekKind() {
	case '{':
		if typeOf.Kind() == reflect.Struct || typeOf.Kind() == reflect.Map {
			return checkStoreObjectNames(decoder, typeOf)
		}
	case '[':
		if typeOf.Kind() == reflect.Slice || typeOf.Kind() == reflect.Array {
			if _, err := decoder.ReadToken(); err != nil {
				return err
			}
			for decoder.PeekKind() != ']' {
				if err := checkStoreRecordNames(decoder, typeOf.Elem()); err != nil {
					return err
				}
			}
			_, err := decoder.ReadToken()
			return err
		}
	}
	return decoder.SkipValue()
}

func checkStoreObjectNames(decoder *jsontext.Decoder, typeOf reflect.Type) error {
	if _, err := decoder.ReadToken(); err != nil {
		return err
	}
	var fields map[string]storeRecordField
	var elem reflect.Type
	if typeOf.Kind() == reflect.Struct {
		fields = fieldsForStoreRecord(typeOf)
	} else {
		elem = typeOf.Elem()
	}
	checkUnknownNames := true
	switch typeOf {
	case reflect.TypeFor[engineDescriptorNames](), reflect.TypeFor[engineDescriptorSettings](),
		reflect.TypeFor[resolverInputNames](), reflect.TypeFor[resolverOperationNames]():
		checkUnknownNames = false
	}
	seen := make(map[string]string, len(fields))
	for decoder.PeekKind() != '}' {
		key, err := decoder.ReadToken()
		if err != nil {
			return err
		}
		name := key.String()
		folded := foldStoreRecordName(name)
		field, known := fields[folded]
		if known || checkUnknownNames {
			if earlier, ok := seen[folded]; ok {
				return &storeNameError{errStoreMemberPair, decoder.StackPointer(), fmt.Sprintf("ambiguous JSON members %q and %q at %s", earlier, name, decoder.StackPointer())}
			}
			seen[folded] = name
		}
		child := elem
		if known {
			if name != field.name {
				return &storeNameError{errStoreMemberCase, decoder.StackPointer(), fmt.Sprintf("JSON member %q must be spelled %q at %s", name, field.name, decoder.StackPointer())}
			}
			child = field.typeOf
		}
		if err := checkStoreRecordNames(decoder, child); err != nil {
			return err
		}
	}
	_, err := decoder.ReadToken()
	return err
}

func fieldsForStoreRecord(typeOf reflect.Type) map[string]storeRecordField {
	if cached, ok := storeRecordFields.Load(typeOf); ok {
		return cached.(map[string]storeRecordField)
	}
	fields := make(map[string]storeRecordField)
	visited := make(map[reflect.Type]bool)
	pending := []reflect.Type{typeOf}
	for len(pending) != 0 {
		record := pending[0]
		pending = pending[1:]
		if visited[record] {
			continue
		}
		visited[record] = true
		for i := range record.NumField() {
			field := record.Field(i)
			name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			if name == "-" || !field.IsExported() {
				continue
			}
			if name == "" && field.Anonymous {
				embedded := field.Type
				if embedded.Kind() == reflect.Pointer {
					embedded = embedded.Elem()
				}
				if embedded.Kind() == reflect.Struct {
					pending = append(pending, embedded)
					continue
				}
			}
			if name == "" {
				name = field.Name
			}
			folded := foldStoreRecordName(name)
			if _, found := fields[folded]; !found {
				fields[folded] = storeRecordField{name: name, typeOf: field.Type}
			}
		}
	}
	cached, _ := storeRecordFields.LoadOrStore(typeOf, fields)
	return cached.(map[string]storeRecordField)
}

func foldStoreRecordName(name string) string {
	return strings.Map(func(r rune) rune {
		for {
			next := unicode.SimpleFold(r)
			if next <= r {
				return next
			}
			r = next
		}
	}, name)
}
