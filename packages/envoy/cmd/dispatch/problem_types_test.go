package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
)

// The docs site's page of problem types is generated from what `envoy-dispatch problem-types`
// prints: every field a string, as the generator's readTable takes them.
func TestProblemTypesPrintsAnEntryForEachV2Code(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code := runSubcommand(t.Context(), []string{"problem-types"}, envGetter(nil), &stdout, &stderr); code != 0 {
		t.Fatalf("envoy-dispatch problem-types: exit %d, stderr %q", code, stderr.String())
	}
	var printed struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &printed); err != nil {
		t.Fatalf("read problem types: %v", err)
	}
	if len(printed.Items) == 0 {
		t.Fatal("envoy-dispatch problem-types printed no items")
	}
	seen := map[string]bool{}
	for _, item := range printed.Items {
		for _, field := range []string{"code", "status", "title", "type", "meaning"} {
			if value, ok := item[field].(string); !ok || value == "" {
				t.Errorf("%v has no %s string", item, field)
			}
		}
		code, _ := item["code"].(string)
		if seen[code] {
			t.Errorf("%s is printed twice", code)
		}
		seen[code] = true
		if item["type"] != dispatchwire.ProblemType(code) {
			t.Errorf("%s's type = %v, want %s", code, item["type"], dispatchwire.ProblemType(code))
		}
	}
	for _, code := range apicode.All() {
		if code.InV2() && !seen[code.Name()] {
			t.Errorf("envoy-dispatch problem-types names no %s", code.Name())
		}
	}
}

func TestProblemTypesRefusesAnArgument(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	code := runSubcommand(t.Context(), []string{"problem-types", "extra"}, envGetter(nil), &stdout, &stderr)
	if code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), `"extra"`) {
		t.Errorf("envoy-dispatch problem-types extra: exit %d, stdout %q, stderr %q; want exit 2 naming the argument", code, stdout.String(), stderr.String())
	}
}
