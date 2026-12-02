package leakguard

//ci:reads packages/envoy/internal/cipher/placeholder/placeholder.go TestTheAirlocksPlaceholderPrefixIsTheBrokersOwn parses its Prefix

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"testing"
)

// placeholderPrefix, by which TokenChildKeeps tells a gh directory's placeholder, is the secrets
// broker's own Prefix, which opens every placeholder it mints
// (packages/envoy/internal/cipher/placeholder). This module cannot import that package (Go's
// internal-package rule), so the test reads the constant from the broker's file: a change of
// either fails here until the other follows.
func TestTheAirlocksPlaceholderPrefixIsTheBrokersOwn(t *testing.T) {
	path := filepath.Join("..", "..", "..", "envoy", "internal", "cipher", "placeholder", "placeholder.go")
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse the broker's placeholder package: %v", err)
	}
	var brokers []string
	for _, decl := range file.Decls {
		group, ok := decl.(*ast.GenDecl)
		if !ok || group.Tok != token.CONST {
			continue
		}
		for _, spec := range group.Specs {
			value := spec.(*ast.ValueSpec)
			for i, name := range value.Names {
				if name.Name != "Prefix" {
					continue
				}
				if len(value.Values) != len(value.Names) {
					t.Fatalf("%s declares Prefix with no value of its own", path)
				}
				literal, ok := value.Values[i].(*ast.BasicLit)
				if !ok || literal.Kind != token.STRING {
					t.Fatalf("%s declares Prefix as %T, want a string literal", path, value.Values[i])
				}
				prefix, err := strconv.Unquote(literal.Value)
				if err != nil {
					t.Fatalf("unquote the Prefix of %s: %v", path, err)
				}
				brokers = append(brokers, prefix)
			}
		}
	}
	if len(brokers) != 1 || brokers[0] != placeholderPrefix {
		t.Fatalf("%s declares Prefix as %q, want one constant, the guard's %q", path, brokers, placeholderPrefix)
	}
}
