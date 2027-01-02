package graphkinds

import (
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/graphstore"
	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc"
	"github.com/cybermonklabs/legion/dispatch/internal/refs"
)

func TestEachFieldOfTheBlockSchemaThatMakesLinksIsADeclaredLink(t *testing.T) {
	pointers := pmdoc.LinkKinds()
	attributes, _ := pmdoc.BlockTypeAttributes(refs.DecisionSupertag)
	ties := refs.TieFields(attributes)
	if len(pointers) == 0 || len(ties) == 0 {
		t.Fatalf("the block schema has %d fields that name blocks, and its decision %d that name an ask or a person: want some of each",
			len(pointers), len(ties))
	}
	fields := pointers
	for _, tie := range ties {
		fields = append(fields, tie.Name)
	}
	for _, field := range fields {
		if _, declared := graphstore.DeclaredLink(field); !declared {
			t.Errorf("the block schema's field %q makes links, and internal/dispatch/graphstore/kinds.go declares no link of that name", field)
		}
	}
}
