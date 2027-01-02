package pmdoc

import (
	"math"
	"reflect"
	"slices"
	"testing"

	"github.com/reearth/ygo/crdt"
	yencoding "github.com/reearth/ygo/encoding"
)

func valued(value any) Mark {
	return Mark{Type: "emphasis", Attrs: MarkAttrs{carried: carriedAttrs{"x": value}}}
}

func strongCore(core StrongAttrs) Mark {
	return Mark{Type: "strong", Attrs: MarkAttrs{Core: core}}
}

// identityPairs is each equality sameMark makes between marks whose parts are written differently,
// beside its near miss: two marks that differ in the same part where sameMark tells them apart.
var identityPairs = []struct {
	name            string
	equal, nearMiss [2]Mark
}{
	{"a nil value against an absent key", [2]Mark{valued(nil), {Type: "emphasis"}}, [2]Mark{valued([]any(nil)), {Type: "emphasis"}}},
	{"int64 1 against float64 1 at the top level", [2]Mark{valued(int64(1)), valued(1.0)}, [2]Mark{valued(int64(1)), valued(yencoding.BigInt(1))}},
	{"int64 1 against float64 1 in a list", [2]Mark{valued([]any{int64(1)}), valued([]any{1.0})}, [2]Mark{valued([]any{int64(1)}), valued([]any{"1"})}},
	{"-0 against 0 in a nested map, where int64 1 and float64 1 differ", [2]Mark{valued(map[string]any{"n": math.Copysign(0, -1)}), valued(map[string]any{"n": 0.0})}, [2]Mark{valued(map[string]any{"n": int64(1)}), valued(map[string]any{"n": 1.0})}},
	{"-0 against 0", [2]Mark{valued(math.Copysign(0, -1)), valued(0.0)}, [2]Mark{valued(math.Copysign(0, -1)), valued(-math.SmallestNonzeroFloat64)}},
	{"NaN against NaN", [2]Mark{valued(math.NaN()), valued(float32(math.NaN()))}, [2]Mark{valued(math.NaN()), valued(math.Inf(1))}},
	{"float32 against float64", [2]Mark{valued(float32(0.5)), valued(0.5)}, [2]Mark{valued(map[string]any{"n": float32(0.5)}), valued(map[string]any{"n": 0.5})}},
	{`[]any{"a"} against []string{"a"}`, [2]Mark{valued([]any{"a"}), valued([]string{"a"})}, [2]Mark{valued([]any{"a"}), valued([]string{"a", "a"})}},
	{"a nil list against an empty one", [2]Mark{valued([]any(nil)), valued([]string{})}, [2]Mark{valued(map[string]any{"l": []any(nil)}), valued(map[string]any{"l": []any{}})}},
	{"a nil value in a nested map against an absent key", [2]Mark{valued(map[string]any{"n": nil}), valued(map[string]any{"n": nil})}, [2]Mark{valued(map[string]any{"n": nil}), valued(map[string]any{})}},
	{"a map against attributes", [2]Mark{valued(crdt.Attributes{"n": math.Copysign(0, -1)}), valued(crdt.Attributes{"n": 0.0})}, [2]Mark{valued(crdt.Attributes{"n": 0.0}), valued(map[string]any{"n": 0.0})}},
	{"a held empty field against an unheld one", [2]Mark{strongCore(StrongAttrs{Marker: Null[string]()}), strongCore(StrongAttrs{})}, [2]Mark{strongCore(StrongAttrs{Marker: Some("")}), strongCore(StrongAttrs{})}},
	{"a nil Core against a zero Core", [2]Mark{{Type: "strong"}, strongCore(StrongAttrs{})}, [2]Mark{{Type: "strong"}, strongCore(StrongAttrs{Marker: Some("*")})}},
	{"a record mark's By", [2]Mark{{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("c1"), By: Null[string]()}}}, {Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("c1")}}}}, [2]Mark{{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("c1"), By: Some("p")}}}, {Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("c1")}}}}},
	{"a strike_through's values", [2]Mark{{Type: "strike_through", Attrs: MarkAttrs{carried: carriedAttrs{"x": int64(2)}}}, {Type: "strike_through", Attrs: MarkAttrs{carried: carriedAttrs{"x": 2.0}}}}, [2]Mark{{Type: "strike_through", Attrs: MarkAttrs{carried: carriedAttrs{"x": int64(2)}}}, {Type: "strike_through", Attrs: MarkAttrs{carried: carriedAttrs{"x": int64(3)}}}}},
}

// carriedValues is a value of each kind a reader gives, with values that sameMark finds equal
// although they are written differently, and values that differ only in what one of its
// comparisons reads.
var carriedValues = []any{
	nil, true, false, "", "a", "1", int64(1), 1.0, float32(1), 1, int32(1), int64(0), 0.0, math.Copysign(0, -1),
	float32(math.Copysign(0, -1)), math.NaN(), math.Inf(-1), yencoding.BigInt(1), []byte(nil), []byte{},
	[]byte("a"), []any(nil), []any{}, []string(nil), []string{}, []any{"a"}, []string{"a"}, []any{1.0},
	[]any{int64(1)}, []any{nil}, []any{[]string{"a"}}, []any{[]any{"a"}}, []float64(nil), []float64{},
	[]float64{math.Copysign(0, -1)}, []float64{0}, map[string]any(nil), map[string]any{},
	map[string]any{"n": nil}, map[string]any{"n": int64(1)}, map[string]any{"n": 1.0}, map[string]any{"m": 1.0},
	map[string]any{"n": 1.0, "m": 1.0}, map[string]any{"n": float32(1)}, map[string]any{"l": []any(nil)},
	map[string]any{"l": []any{}}, map[string]any{"l": []string(nil)}, map[string]any{"l": []string{}},
	crdt.Attributes{"n": 1.0}, crdt.Attributes(nil), []any{map[string]any{"n": int64(1)}}, []any{map[string]any{"n": 1.0}},
}

// coreVariants is, for each mark type that has typed fields (markAttrCodecs), a mark with no core,
// one with a zero core, and one for each field held with a value, held empty and set null, so
// that a field added to a core is compared here without a change to this test.
func coreVariants(t *testing.T) []Mark {
	t.Helper()
	types := make([]string, 0, len(markAttrCodecs))
	for typ := range markAttrCodecs {
		types = append(types, typ)
	}
	slices.Sort(types)
	var marks []Mark
	for _, typ := range types {
		core := reflect.TypeOf(decodeMarkAttrs(typ, map[string]any{}, false).Core)
		if core == nil {
			t.Fatalf("mark type %s decodes with no core", typ)
		}
		zero := reflect.Zero(core).Interface().(CoreMarkAttrs)
		marks = append(marks, Mark{Type: typ}, Mark{Type: typ, Attrs: MarkAttrs{Core: zero}})
		for field := range core.NumField() {
			var values []any
			switch core.Field(field).Type {
			case reflect.TypeFor[Attr[string]]():
				values = []any{Some("v"), Some(""), Null[string]()}
			case reflect.TypeFor[Attr[bool]]():
				values = []any{Some(true), Some(false), Null[bool]()}
			default:
				t.Fatalf("%s's field %s is a %s, which this test does not set", core, core.Field(field).Name, core.Field(field).Type)
			}
			for _, value := range values {
				variant := reflect.New(core).Elem()
				variant.Field(field).Set(reflect.ValueOf(value))
				marks = append(marks, Mark{Type: typ, Attrs: MarkAttrs{Core: variant.Interface().(CoreMarkAttrs)}})
			}
		}
	}
	return marks
}

// Two marks get one identity key exactly when sameMark finds them equal, for every pair of
// generated marks: each equality sameMark makes beside its near miss, each typed field of each
// mark type, and an unrecognized value of each kind a reader gives under a mark with typed fields,
// one without and one the manifest does not name, under one name and under a second name beside
// another value, and nested maps holding one value under two names. A lookup then answers
// containsSameMark by keys alone.
func TestMarkIdentityKeysEqualExactlyWhenSameMarkDoes(t *testing.T) {
	t.Parallel()
	for _, pair := range identityPairs {
		if !sameMark(pair.equal[0], pair.equal[1]) || sameMark(pair.nearMiss[0], pair.nearMiss[1]) {
			t.Fatalf("%s: sameMark finds the equal pair equal %v and the near miss equal %v; want true and false", pair.name, sameMark(pair.equal[0], pair.equal[1]), sameMark(pair.nearMiss[0], pair.nearMiss[1]))
		}
	}
	marks := coreVariants(t)
	for _, pair := range identityPairs {
		marks = append(marks, pair.equal[0], pair.equal[1], pair.nearMiss[0], pair.nearMiss[1])
	}
	for _, value := range carriedValues {
		for _, typ := range []string{"emphasis", "strike_through", "highlight"} {
			marks = append(marks, Mark{Type: typ, Attrs: MarkAttrs{carried: carriedAttrs{"x": value}}})
		}
		marks = append(marks,
			Mark{Type: "emphasis", Attrs: MarkAttrs{carried: carriedAttrs{"y": value}}},
			Mark{Type: "emphasis", Attrs: MarkAttrs{carried: carriedAttrs{"x": "a", "y": value}}},
			Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("https://a.example")}, carried: carriedAttrs{"x": value, "y": "b"}}})
	}
	ids := make([]markIdentity, len(marks))
	for i, mark := range marks {
		if ids[i] = identityOf(mark); !ids[i].exact {
			t.Fatalf("%v's key is not exact", mark)
		}
	}
	equal := 0
	for i := range marks {
		for j := range marks {
			same := sameMark(marks[i], marks[j])
			if (ids[i].key == ids[j].key) != same {
				t.Fatalf("%v and %v: keys equal %v, sameMark %v", marks[i], marks[j], ids[i].key == ids[j].key, same)
			}
			if same && i != j {
				equal++
			}
		}
	}
	if equal == 0 {
		t.Fatal("no two generated marks are equal, so no equality is tested")
	}
	keyed := keyedMarks(marks)
	lookup := lookupOf(keyed)
	if lookup.keys == nil {
		t.Fatalf("a lookup of %d marks scans them", len(marks))
	}
	for i := range keyed {
		if !lookup.has(&keyed[i]) {
			t.Fatalf("the lookup does not hold %v", marks[i])
		}
	}
	for _, mark := range []Mark{{Type: "underline"}, valued(-1.0), {Type: "strong", Attrs: MarkAttrs{Core: StrongAttrs{Marker: Some("+")}}}} {
		if lookup.has(&keyedMark{Mark: mark}) {
			t.Fatalf("the lookup holds %v, which none of its marks equals", mark)
		}
	}
}

// A mark holding a value of a kind no reader gives, or of a named type that is not Yjs's BigInt,
// or a core of another type than its mark type's codec decodes, has a key that is not exact, and a
// lookup of a list holding such a mark, or one seeking it, answers as containsSameMark does.
func TestMarkLookupScansWhereAKeyIsNotExact(t *testing.T) {
	t.Parallel()
	type local string
	inexact := make([]Mark, 0, 2*scannedMarks+1)
	for i := range 2 * scannedMarks {
		inexact = append(inexact, valued([]int{i}))
	}
	inexact = append(inexact, Mark{Type: "strong", Attrs: MarkAttrs{Core: LinkAttrs{}}})
	for _, mark := range []Mark{inexact[0], inexact[len(inexact)-1], {Type: "strong", Attrs: MarkAttrs{Core: &StrongAttrs{}}}, valued(local("a"))} {
		if identityOf(mark).exact {
			t.Fatalf("%v's key is exact", mark)
		}
	}
	exact := make([]Mark, 0, 2*scannedMarks)
	for i := range 2 * scannedMarks {
		exact = append(exact, valued(int64(i)))
	}
	sought := []Mark{valued([]int{3}), valued([]int{-1}), {Type: "strong"}, strongCore(StrongAttrs{}),
		{Type: "strong", Attrs: MarkAttrs{Core: LinkAttrs{}}}, valued(int64(3)), valued(3.0), valued(int64(-1))}
	for _, list := range [][]Mark{inexact, exact} {
		lookup := lookupOf(keyedMarks(list))
		for _, mark := range sought {
			if got, want := lookup.has(&keyedMark{Mark: mark}), containsSameMark(list, mark); got != want {
				t.Fatalf("the lookup of %v holds %v: %v, containsSameMark %v", list[0], mark, got, want)
			}
		}
	}
}
