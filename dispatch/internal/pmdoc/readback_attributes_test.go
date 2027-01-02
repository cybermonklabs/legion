package pmdoc

import (
	"math"
	"reflect"
	"testing"
)

func attributeValues(t *testing.T, name string, typ reflect.Type) []reflect.Value {
	t.Helper()
	var values []any
	switch reflect.Zero(typ).Interface().(type) {
	case Attr[string]:
		values = []any{Some("left"), Attr[string]{}, Null[string](), Some(""), Some("middle")}
	case Attr[float64]:
		values = []any{Some(1.0), Attr[float64]{}, Null[float64](), Some(0.0), Some(math.Copysign(0, -1)), Some(math.NaN())}
	case Attr[bool]:
		values = []any{Some(true), Attr[bool]{}, Null[bool](), Some(false)}
	case Attr[[]float64]:
		values = []any{Some([]float64{1, math.NaN()}), Attr[[]float64]{}, Null[[]float64](), Some([]float64{}), Some([]float64{1, 2})}
	default:
		t.Fatalf("%s has the type %s, of which this test has no values", name, typ)
	}
	out := make([]reflect.Value, len(values))
	for index, value := range values {
		out[index] = reflect.ValueOf(value)
	}
	return out
}

func nodesOfEachAttribute(t *testing.T, nodeType string) []*Node {
	t.Helper()
	empty, _ := nodeAttrCodecs[nodeType].decode(map[string]any{}, false, false, true)
	core := reflect.TypeOf(empty)
	nodes := []*Node{{Type: nodeType}}
	for _, othersHeld := range []bool{false, true} {
		for field := range core.NumField() {
			for _, value := range attributeValues(t, core.Name()+"."+core.Field(field).Name, core.Field(field).Type) {
				attrs := reflect.New(core).Elem()
				for other := range core.NumField() {
					if othersHeld {
						attrs.Field(other).Set(attributeValues(t, core.Field(other).Name, core.Field(other).Type)[0])
					}
				}
				attrs.Field(field).Set(value)
				nodes = append(nodes, &Node{Type: nodeType, Attrs: Attrs{Core: attrs.Interface().(CoreAttrs)}})
			}
		}
	}
	return nodes
}

func TestNodesWhoseAttributesAreAlikeHoldNoDifference(t *testing.T) {
	t.Parallel()
	differs := func(want, got *Node) bool {
		return !sameRawAttrMap(writtenAttrs(want), tokenAttrs(got.Type, got.Attrs))
	}
	for nodeType := range nodeAttrCodecs {
		nodes := nodesOfEachAttribute(t, nodeType)
		for _, want := range nodes {
			if again := cloneNode(want); attributesAlike(want, again) == differs(want, again) {
				t.Errorf("a %s with %+v is alike to its copy: %t", nodeType, want.Attrs, attributesAlike(want, again))
			}
			for _, got := range nodes {
				if attributesAlike(want, got) && differs(want, got) {
					t.Errorf("a %s with %+v is alike to one with %+v, and they differ", nodeType, want.Attrs, got.Attrs)
				}
			}
		}
	}
	for _, held := range []Attrs{{Block: BlockValues{"state": "open"}}, {carried: carriedAttrs{"state": "open"}}} {
		for _, pair := range [][2]Attrs{{held, {}}, {{}, held}} {
			if attributesAlike(&Node{Type: "ask", Attrs: pair[0]}, &Node{Type: "ask", Attrs: pair[1]}) {
				t.Errorf("an ask with %+v is alike to one with %+v", pair[0], pair[1])
			}
		}
	}
}
