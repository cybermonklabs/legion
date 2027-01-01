//go:build testhooks

package apitest

import (
	"encoding/json"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/goingtools"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

var GoingAsker = model.Actor{Kind: "user", ID: "alice"}

// GoingArguments is a call's arguments as its JSON gives them.
func GoingArguments(t testing.TB, arguments map[string]any) goingtools.Arguments {
	t.Helper()
	encoded := make(goingtools.Arguments, len(arguments))
	for name, value := range arguments {
		if err := encoded.Put(name, value); err != nil {
			t.Fatalf("encode the argument %s: %v", name, err)
		}
	}
	return encoded
}

func JsonEqual(t *testing.T, got json.RawMessage, want string) bool {
	t.Helper()
	var a, b any
	if err := json.Unmarshal(got, &a); err != nil {
		t.Fatalf("payload %q is not JSON: %v", got, err)
	}
	if err := json.Unmarshal([]byte(want), &b); err != nil {
		t.Fatalf("want %q is not JSON: %v", want, err)
	}
	gotJSON, _ := json.Marshal(a)
	wantJSON, _ := json.Marshal(b)
	return string(gotJSON) == string(wantJSON)
}
