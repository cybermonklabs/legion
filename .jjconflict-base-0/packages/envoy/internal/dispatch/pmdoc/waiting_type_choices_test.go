package pmdoc

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"
)

//nolint:paralleltest // substitutes the reference manifest that compileManifest reads.
func TestAWaitingTypeRequiresChoicesAsOfTheStoreVersion(t *testing.T) {
	original := embedded
	store := original.schema
	since := store.Version + 1
	const added = "withdrawn"

	reference := *original
	reference.schema.Version = since
	reference.types = maps.Clone(original.types)
	ask := reference.types["ask"]
	ask.Attributes = slices.Clone(ask.Attributes)
	for i := range ask.Attributes {
		if state := &ask.Attributes[i]; state.Name == "state" {
			state.Choices = slices.Insert(slices.Clone(state.Choices), 1, added)
			state.ChoiceVersions = maps.Clone(state.ChoiceVersions)
			state.ChoiceVersions[added] = BlockElementVersions{Since: since, CreatableSince: since + 1}
		}
	}
	reference.types["ask"] = ask
	embedded = &reference
	t.Cleanup(func() { embedded = original })

	for _, row := range []struct {
		name    string
		version int
		wantErr bool
	}{
		{"older store without the new choice", since - 1, false},
		{"store at the choice version without it", since, true},
		{"newer store without the choice", since + 1, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			store.Version = row.version
			raw, err := json.Marshal(store)
			if err != nil {
				t.Fatal(err)
			}
			compiled, err := compileManifest(raw)
			if row.wantErr {
				if err == nil || !strings.Contains(err.Error(), `waiting type "ask" attribute "state" must have choices`) {
					t.Fatalf("compile store version %d: %v; want refusal for missing %q choice", store.Version, err, added)
				}
			} else if err != nil {
				t.Fatalf("compile store version %d without choice introduced in %d: %v", store.Version, since, err)
			} else if !compiled.waitingTypes["ask"] {
				t.Fatal("the compiled store did not retain ask as a waiting type")
			}
		})
	}
}
