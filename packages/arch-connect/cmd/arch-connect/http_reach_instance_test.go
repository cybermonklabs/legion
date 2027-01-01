package main

import (
	"strings"
	"testing"
)

// One instance of a generic function serves identical type arguments, and the SSA builder names it
// after the spelling it meets first: an alias, or the type the alias stands for. Two runs at one
// commit named slices.Clone's instance for encoding/json.RawMessage (an alias of jsontext.Value)
// each way. reach_by_function names every instance with its type arguments spelled without
// aliases, here where the code spells only the alias, directly and inside other types.
func TestHTTPReachNamesGenericInstancesWithoutAliases(t *testing.T) {
	const bus = `package bus

type Value []byte

type Raw = Value

type Box[T any] struct{ v T }

func Clone[T any](x T) T { return x }

func Use() {
	_ = Clone[Raw](nil)
	_ = Clone[[]Raw](nil)
	_ = Clone[map[string]*Raw](nil)
	_ = Clone[Box[Raw]](Box[Raw]{})
}
`
	_, worlds := reachWorlds(t, map[string]string{
		"packages/envoy/go.mod":               reachEnvoyMod,
		"packages/envoy/bus/bus.go":           bus,
		"packages/envoy/cmd/dispatch/main.go": "package main\n\nimport \"github.com/sjawhar/envoy/bus\"\n\nfunc main() {\n\tbus.Use()\n}\n",
	})
	got := reachCompute(document{Commit: "0123456789abcdef0123456789abcdef01234567"}, worlds...).document().ReachByFunction
	const pkg = "github.com/sjawhar/envoy/bus."
	for _, want := range []string{
		pkg + "Clone[" + pkg + "Value]",
		pkg + "Clone[[]" + pkg + "Value]",
		pkg + "Clone[map[string]*" + pkg + "Value]",
		pkg + "Clone[" + pkg + "Box[" + pkg + "Value]]",
	} {
		if _, ok := got[want]; !ok {
			t.Errorf("reach_by_function lacks the instance %s", want)
		}
	}
	for symbol := range got {
		if strings.Contains(symbol, pkg+"Raw") {
			t.Errorf("an instance named with the alias: %s", symbol)
		}
	}
}
