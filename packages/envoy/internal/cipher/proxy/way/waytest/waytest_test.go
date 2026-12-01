// packages/envoy/internal/cipher/proxy/way/waytest/waytest_test.go
package waytest_test

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/proxy/way/waytest"
)

// recording is a testing.TB that keeps each failure the check reports, rather than failing the
// test that drives it.
type recording struct {
	testing.TB
	errors []string
}

func (r *recording) Helper() {}

func (r *recording) Errorf(format string, args ...any) {
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

// reported is whether one of the failures r kept names every word of words.
func (r *recording) reported(words ...string) bool {
	return slices.ContainsFunc(r.errors, func(e string) bool {
		for _, w := range words {
			if !strings.Contains(e, w) {
				return false
			}
		}
		return true
	})
}

type shared struct {
	Grant string
	Slots map[string]string
}

type keepsAzure struct {
	Grant string
	Azure int
}

type grew struct {
	Grant string
	Slots map[string]string
	Extra bool
}

// TestHoldsNoFieldOfOneWayNamesWhatItFinds: a field of a banned name is reported by that name,
// whatever its type; a field the inventory lacks and an inventory field the type lacks are each
// reported by name; a struct of no field is UNKNOWN; and a type equal to its inventory reports
// nothing.
func TestHoldsNoFieldOfOneWayNamesWhatItFinds(t *testing.T) {
	inventory := waytest.FieldsOf(reflect.TypeFor[shared]())
	if want := []waytest.Field{{"Grant", "string"}, {"Slots", "map[string]string"}}; !reflect.DeepEqual(inventory, want) {
		t.Fatalf("FieldsOf(shared) = %v; want %v", inventory, want)
	}

	clean := &recording{}
	waytest.HoldsNoFieldOfOneWay(clean, reflect.TypeFor[shared](), inventory, []string{"Azure"})
	if len(clean.errors) != 0 {
		t.Errorf("a type equal to its inventory reported %v; want nothing", clean.errors)
	}

	banned := &recording{}
	waytest.HoldsNoFieldOfOneWay(banned, reflect.TypeFor[keepsAzure](), []waytest.Field{{"Grant", "string"}, {"Azure", "int"}}, []string{"Azure"})
	if !banned.reported("Azure") || len(banned.errors) != 1 {
		t.Errorf("a type holding the banned field Azure, of another type than the original's, reported %v; want one failure naming Azure", banned.errors)
	}

	drifted := &recording{}
	waytest.HoldsNoFieldOfOneWay(drifted, reflect.TypeFor[grew](), []waytest.Field{{"Grant", "string"}, {"Slots", "map[string]string"}, {"Gone", "string"}}, nil)
	if !drifted.reported("Extra") || !drifted.reported("Gone") || len(drifted.errors) != 2 {
		t.Errorf("a type with a field the inventory lacks (Extra) and lacking an inventory field (Gone) reported %v; want one failure naming each", drifted.errors)
	}

	empty := &recording{}
	waytest.HoldsNoFieldOfOneWay(empty, reflect.TypeFor[struct{}](), nil, []string{"Azure"})
	if !empty.reported("UNKNOWN:", "read no field") || len(empty.errors) != 1 {
		t.Errorf("struct{} reported %v; want one UNKNOWN failure, since it read no field", empty.errors)
	}
}
