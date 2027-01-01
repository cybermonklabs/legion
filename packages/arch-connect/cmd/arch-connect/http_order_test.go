package main

import (
	"cmp"
	"go/token"
	"slices"
	"testing"
)

// The calls the generator reads come in the order the code writes them, so two runs over the
// same commit give the same rows with the same texts: the order of the candidate routes and of the
// functions that mount a route table is part of a row.
func TestHTTPCallsInSourceOrder(t *testing.T) {
	w := fixture(t, "", `
import "net/http"
func a() { http.Get("http://a/1") }
func b() { http.Get("http://b/2") }
func c() { http.Get("http://c/3") }
func d() { http.Get("http://d/4") }
func e() { http.Get("http://e/5") }
func f() { http.Get("http://f/6") }
func g() { http.Get("http://g/7") }
func h() { http.Get("http://h/8") }
func i() { http.Get("http://i/9") }
func j() { http.Get("http://j/10") }
`)
	type at struct {
		file      string
		line, col int
	}
	var seen []at
	for _, call := range w.calls {
		p := w.fset.Position(call.Pos())
		seen = append(seen, at{p.Filename, p.Line, p.Column})
	}
	if len(seen) < 10 {
		t.Fatalf("the fixture's ten calls are read: %d", len(seen))
	}
	if !slices.IsSortedFunc(seen, func(x, y at) int {
		return cmp.Or(cmp.Compare(x.file, y.file), cmp.Compare(x.line, y.line), cmp.Compare(x.col, y.col))
	}) {
		t.Fatalf("the calls come in source order: %v", seen)
	}
}

// The indexes of field stores, field loads and global stores list their entries in the order the
// code writes them, so a field's first value - the one a row's how names when several stores
// give the same URL, as telemetry's NewClient and NewClientAt do - is the same on every run.
func TestHTTPIndexesInSourceOrder(t *testing.T) {
	w := fixture(t, "", `
type T struct{ url string }
var g string
func a(s string) *T { g = s; return &T{url: s + "/a"} }
func b(s string) *T { g = s; return &T{url: s + "/b"} }
func c(s string) *T { g = s; return &T{url: s + "/c"} }
func d(s string) *T { g = s; return &T{url: s + "/d"} }
func e(s string) *T { g = s; return &T{url: s + "/e"} }
func f(s string) *T { g = s; return &T{url: s + "/f"} }
func h(s string) *T { g = s; return &T{url: s + "/h"} }
func i(s string) *T { g = s; return &T{url: s + "/i"} }
func j(s string) *T { g = s; return &T{url: s + "/j"} }
func k(s string) *T { g = s; return &T{url: s + "/k"} }
func (t *T) l() string { return t.url }
func (t *T) m() string { return t.url }
func (t *T) n() string { return t.url }
func (t *T) o() string { return t.url }
func (t *T) p() string { return t.url }
func (t *T) q() string { return t.url }
func (t *T) r() string { return t.url }
func (t *T) u() string { return t.url }
`)
	key := fieldKey{"*example.org/fixture.T", 0}
	lines := func(what string, positions []token.Pos) {
		t.Helper()
		var got []int
		for _, p := range positions {
			got = append(got, w.fset.Position(p).Line)
		}
		if len(got) < 8 || !slices.IsSorted(got) {
			t.Errorf("%s come in source order: lines %v", what, got)
		}
	}
	var sites, values, loads, globals []token.Pos
	for _, s := range w.fieldStoreSites()[key] {
		sites = append(sites, s.Pos())
	}
	for _, v := range w.fieldStores()[key] {
		values = append(values, v.Parent().Pos())
	}
	for _, v := range w.fieldLoads()[key] {
		loads = append(loads, v.Parent().Pos())
	}
	for g, stores := range w.globalStores() {
		if g.Name() == "g" {
			for _, s := range stores {
				globals = append(globals, s.Pos())
			}
		}
	}
	lines("the stores of field url", sites)
	lines("the values stored in field url", values)
	lines("the reads of field url", loads)
	lines("the stores of global g", globals)
}
