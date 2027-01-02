package oidcissuer_test

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/oidcissuer"
)

func TestAPointerResolvesOnlyANonEmptyPrintableString(t *testing.T) {
	claims := map[string]any{
		"sub":           "actor/team-a/one",
		"actor.example": map[string]any{"space": "team-a", "uid": "019a0000-1234-7000-8000-000000000001", "empty": "", "number": float64(7)},
		"a/b":           map[string]any{"m~n": "escaped"},
		"list":          []any{"zero", "one"},
		"spaced":        "two words",
		"long":          strings.Repeat("x", 257),
		"control":       "nul\x00byte",
	}
	for text, want := range map[string]string{
		"/sub":                 "actor/team-a/one",
		"/actor.example/space": "team-a",
		"/a~1b/m~0n":           "escaped",
		"/list/1":              "one",
	} {
		pointer, err := oidcissuer.ParsePointer(text)
		if err != nil {
			t.Fatalf("ParsePointer(%q) = %v", text, err)
		}
		if got, ok := pointer.Resolve(claims); !ok || got != want {
			t.Errorf("%s resolves to %q, %t; want %q", text, got, ok, want)
		}
	}
	for _, text := range []string{
		"/missing", "/actor.example/missing", "/actor.example/empty", "/actor.example/number", "/actor.example",
		"/list/2", "/list/01", "/list/-1", "/sub/deeper", "/spaced", "/long", "/control",
	} {
		pointer, err := oidcissuer.ParsePointer(text)
		if err != nil {
			t.Fatalf("ParsePointer(%q) = %v", text, err)
		}
		if got, ok := pointer.Resolve(claims); ok {
			t.Errorf("%s resolves to %q, want nothing", text, got)
		}
	}
	for _, text := range []string{"", "sub", "/", "/a//b", "/a~", "/a~2"} {
		if _, err := oidcissuer.ParsePointer(text); err == nil {
			t.Errorf("ParsePointer(%q) took it, want a refusal", text)
		}
	}
}
