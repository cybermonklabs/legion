package pmdoc

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"
)

func TestAWaitingTypeAcceptsAChoiceANewerReleaseAdds(t *testing.T) {
	t.Parallel()
	schema := embedded.schema
	newer := schema.Version + 1
	schema.Version = newer
	schema.Types = slices.Clone(schema.Types)
	found := false
	for i := range schema.Types {
		if schema.Types[i].Name != "ask" {
			continue
		}
		attrs := slices.Clone(schema.Types[i].Attributes)
		for j := range attrs {
			if attrs[j].Name != "state" {
				continue
			}
			attrs[j].Choices = append(slices.Clone(attrs[j].Choices), "withdrawn")
			attrs[j].ChoiceVersions = maps.Clone(attrs[j].ChoiceVersions)
			if attrs[j].ChoiceVersions == nil {
				attrs[j].ChoiceVersions = map[string]BlockElementVersions{}
			}
			attrs[j].ChoiceVersions["withdrawn"] = BlockElementVersions{Since: newer, CreatableSince: newer + 1}
			found = true
		}
		schema.Types[i].Attributes = attrs
	}
	if !found {
		t.Fatal("the embedded ask has no state attribute")
	}
	raw, err := json.Marshal(schema)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := compileManifest(raw); err != nil {
		t.Fatalf("a store at version %d whose ask state adds a choice read from %d: %v; want it installed", newer, newer, err)
	}
}
