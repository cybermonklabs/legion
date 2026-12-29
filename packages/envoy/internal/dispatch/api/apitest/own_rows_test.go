//go:build testhooks

package apitest

import (
	"slices"
	"testing"
)

func TestAStrayRowIsNamedAndAFrozenOneIsNot(t *testing.T) {
	t.Parallel()
	frozen := map[string]bool{"GET /api/v1/held": true, "PUT /api/v1/held": true}
	rows := []string{"PUT /api/v2/held", "GET /api/v1/held", "PUT /api/v1/held, on a child", "DELETE /api/v1/held", "PUT /api/v1/held retracted"}
	if got, want := StrayRows(frozen, rows), []string{"DELETE /api/v1/held", "PUT /api/v2/held"}; !slices.Equal(got, want) {
		t.Errorf("the stray rows are %v, want %v", got, want)
	}
}

func TestOwnRowsAreThoseThatNoModuleAdded(t *testing.T) {
	t.Parallel()
	keyed := map[string]int{"GET /own": 1}
	AddRows(keyed, "ownKeyedRows", map[string]int{"GET /first": 2})
	AddRows(keyed, "ownKeyedRows", map[string]int{"GET /second": 3})
	if got := OwnKeys("ownKeyedRows"); !slices.Equal(got, []string{"GET /own"}) {
		t.Errorf("the map's own rows are %v, want GET /own alone", got)
	}

	rows := []string{"GET /own"}
	AppendRows(&rows, []string{"GET /first"})
	AppendRows(&rows, []string{"GET /second"})
	if got := OwnPart(&rows); !slices.Equal(got, []string{"GET /own"}) {
		t.Errorf("the slice's own rows are %v, want GET /own alone", got)
	}

	byModule := map[string]func() []string{
		"asks":  func() []string { return []string{"GET /first"} },
		"posts": func() []string { return []string{"GET /second"} },
	}
	if got := BeforeModules(rows, byModule, func(added func() []string) []string { return added() }); !slices.Equal(got, []string{"GET /own"}) {
		t.Errorf("the built slice's own rows are %v, want GET /own alone", got)
	}
}

func TestAListThatNoModuleAddsToHasNoOwnRowsToAskFor(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Error("OwnKeys answered for a list that it does not know, so a misspelled name would guard nothing")
		}
	}()
	OwnKeys("noSuchRows")
}
