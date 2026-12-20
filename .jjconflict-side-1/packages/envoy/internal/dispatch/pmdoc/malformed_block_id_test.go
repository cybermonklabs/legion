package pmdoc

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
)

func TestSetIDRepairsATypedBlocksMalformedID(t *testing.T) {
	t.Parallel()
	element := crdt.NewYXmlElement("callout")
	element.SetAttributeValue(nil, BlockIDAttr, 42)
	element.SetAttributeValue(nil, "kind", "note")
	element.SetAttributeValue(nil, "title", "")
	element.InsertElement(nil, 0, crdt.NewYXmlElement("paragraph"))
	doc := crdt.New()
	frag := doc.GetXmlFragment("prosemirror")
	doc.Transact(func(txn *crdt.Transaction) { frag.InsertElement(txn, 0, element) })

	const refusal = `typed block "callout" blockId must be a string`
	if _, err := Read(frag); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), refusal) || len(UnknownElements(err)) != 0 {
		t.Errorf("Read = %v, unknown elements %v; want only %q", err, UnknownElements(err), refusal)
	}
	// Read refuses the document; read the block without validation to exercise SetID.
	block, err := ReadBlockForRendering(element)
	if err != nil {
		t.Fatal(err)
	}
	if err := block.Validate(); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), refusal) {
		t.Errorf("Validate = %v; want ErrSchema with %q", err, refusal)
	}
	if !equalYElementAttrs(element.GetAttributeValues(), block) {
		t.Error("the decoded attributes do not match the stored attributes")
	}

	const id = "repaired"
	block.SetID(id)
	if got := block.ID(); got != id {
		t.Errorf("repaired ID = %q, want %q", got, id)
	}
	count := 0
	for _, entry := range block.Attrs.appendEntries(nil, block.Type, false) {
		if entry.name == BlockIDAttr {
			count++
			if entry.value != id {
				t.Errorf("blockId entry = %v, want %q", entry.value, id)
			}
		}
	}
	if count != 1 {
		t.Errorf("repaired block has %d blockId entries, want one", count)
	}
	if err := block.Validate(); err != nil {
		t.Fatalf("validate after SetID: %v", err)
	}
	data, err := block.JSON()
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Attrs map[string]any `json:"attrs"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	if got := decoded.Attrs[BlockIDAttr]; got != id {
		t.Errorf("JSON blockId = %v, want %q", got, id)
	}
}
