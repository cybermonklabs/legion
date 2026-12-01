// Package waytest holds the check that a shared type of the airlock holds no field of one way: a
// struct's whole field list held to an inventory a test writes out, with the fields of the ways
// it must no longer hold banned by name. An inventory rather than a ban alone, so a field a later
// change adds is read and reasoned about where the inventory lists it, not let through because
// its name is new.
package waytest

import (
	"reflect"
	"slices"
	"testing"
)

// Field is one field of a struct type as reflect reads it: its name, and reflect.Type.String()
// of its type.
type Field struct{ Name, Type string }

// FieldsOf is every field of the struct type t, in declaration order.
func FieldsOf(t reflect.Type) []Field {
	fields := make([]Field, 0, t.NumField())
	for i := range t.NumField() {
		f := t.Field(i)
		fields = append(fields, Field{Name: f.Name, Type: f.Type.String()})
	}
	return fields
}

// HoldsNoFieldOfOneWay fails tb for each field of t whose name banned holds, for each field of t
// that inventory does not hold, and for each field of inventory that t does not hold, naming
// each. A struct type of no field fails as "UNKNOWN: <type> read no field".
func HoldsNoFieldOfOneWay(tb testing.TB, t reflect.Type, inventory []Field, banned []string) {
	tb.Helper()
	fields := FieldsOf(t)
	if len(fields) == 0 {
		tb.Errorf("UNKNOWN: %s read no field, so nothing says it holds no field of one way", t)
		return
	}
	for _, f := range fields {
		if slices.Contains(banned, f.Name) {
			tb.Errorf("%s holds %s %s, a field of one way: it belongs to that way's row of the airlock's table", t, f.Name, f.Type)
			continue
		}
		if !slices.Contains(inventory, f) {
			tb.Errorf("%s holds %s %s, which its inventory does not list: list it with why it holds for every way, or move it into the row that reads it", t, f.Name, f.Type)
		}
	}
	for _, f := range inventory {
		if !slices.Contains(fields, f) && !slices.Contains(banned, f.Name) {
			tb.Errorf("%s holds no %s %s, which its inventory lists: take it off the inventory", t, f.Name, f.Type)
		}
	}
}
