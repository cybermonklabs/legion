package cedarpolicy

import (
	"bytes"
	_ "embed"
	"fmt"
	"strings"
	"sync"

	"github.com/cedar-policy/cedar-go/x/exp/schema"
	sast "github.com/cedar-policy/cedar-go/x/exp/schema/ast"
	"github.com/cedar-policy/cedar-go/x/exp/schema/resolved"
	"github.com/cedar-policy/cedar-go/x/exp/schema/validate"
)

//go:embed schema.cedarschema
var schemaText []byte

var loadSchema = sync.OnceValues(func() (*resolved.Schema, error) { return checkedSchema(schemaText) })
var loadValidator = sync.OnceValues(func() (*validate.Validator, error) {
	s, err := loadSchema()
	if err != nil {
		return nil, err
	}
	return validate.New(s, validate.WithStrict()), nil
})

func CheckSchema(text []byte) error {
	_, err := checkedSchema(text)
	return err
}

// CheckBuiltSchema reports whether the schema this build decides by passes strict validation. The
// boot refuses to start on a failure, so a build whose schema the validator rejects never decides
// anything.
func CheckBuiltSchema() error { return CheckSchema(schemaText) }

func checkedSchema(text []byte) (*resolved.Schema, error) {
	b := bytes.TrimSpace(text)
	if len(b) > 0 && (b[0] == '{' || b[0] == '[') {
		return nil, fmt.Errorf("Cipher requires Cedar text, not a JSON schema")
	}
	var s schema.Schema
	if err := s.UnmarshalCedar(b); err != nil {
		return nil, fmt.Errorf("Cedar schema: %w", err)
	}
	a := s.AST()
	if err := checkNamespace(a.Enums, a.CommonTypes, a.Entities, a.Actions); err != nil {
		return nil, err
	}
	for name, ns := range a.Namespaces {
		if err := checkNamespace(ns.Enums, ns.CommonTypes, ns.Entities, ns.Actions); err != nil {
			return nil, fmt.Errorf("namespace %s: %w", name, err)
		}
	}
	return s.Resolve()
}

func checkNamespace(enums sast.Enums, common sast.CommonTypes, entities sast.Entities, actions sast.Actions) error {
	switch {
	case len(enums) != 0:
		return fmt.Errorf("enum entity types are not supported")
	case len(common) != 0:
		return fmt.Errorf("common types are not supported")
	}
	for name, e := range entities {
		if hasActionType(e.Shape) || hasActionType(e.Tags) {
			return fmt.Errorf("entity %s has an attribute of action type", name)
		}
	}
	for name, a := range actions {
		if a.AppliesTo != nil && hasActionType(a.AppliesTo.Context) {
			return fmt.Errorf("action %s has a context attribute of action type", name)
		}
	}
	return nil
}

func hasActionType(t sast.IsType) bool {
	switch t := t.(type) {
	case sast.TypeRef:
		return actionTypeName(string(t))
	case sast.EntityTypeRef:
		return actionTypeName(string(t))
	case sast.SetType:
		return hasActionType(t.Element)
	case sast.RecordType:
		for _, attr := range t {
			if hasActionType(attr.Type) {
				return true
			}
		}
	}
	return false
}

func actionTypeName(name string) bool { return name == "Action" || strings.HasSuffix(name, "::Action") }
