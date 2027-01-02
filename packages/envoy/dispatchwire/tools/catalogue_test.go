package tools

import "testing"

func TestTheCatalogueHoldsOnlyValidDeclarations(t *testing.T) {
	decls := All()
	for _, err := range Validate(decls) {
		t.Error(err)
	}
	t.Logf("checked %d declarations", len(decls))
}

func TestLookupFindsEachDeclarationOfTheCatalogue(t *testing.T) {
	decls := All()
	if len(decls) == 0 {
		t.Fatal("UNKNOWN: the catalogue holds zero declarations, so no lookup was checked")
	}
	for _, decl := range decls {
		found, ok := Lookup(decl.Tool)
		if !ok || found.Tool != decl.Tool {
			t.Errorf("Lookup(%q) = %q, %v", decl.Tool, found.Tool, ok)
		}
	}
	if _, ok := Lookup("dispatch_no_such_tool"); ok {
		t.Error("Lookup found a tool that no declaration names")
	}
}
