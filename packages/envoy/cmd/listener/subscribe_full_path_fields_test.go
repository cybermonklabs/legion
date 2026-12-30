package main

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
)

const subscribeFullPathFieldsFixture = "../../../contracts/fixtures/subscribe-full-path-fields.json"

// The subscribe fields of the full-path class, less interest_order, are the ones the contracts
// fixture subscribe-full-path-fields.json lists, so a client that numbers its calls can read there
// which changed fields make a subscribe take the full path and so draw a new interest order.
func TestTheFullPathSubscribeFieldsAreTheOnesTheContractsFixtureLists(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(subscribeFullPathFieldsFixture)
	if err != nil {
		t.Fatalf("read the full-path field fixture: %v", err)
	}
	var fixture struct {
		FullPathFields []string `json:"full_path_fields"`
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatalf("decode the full-path field fixture: %v", err)
	}
	listed := slices.Sorted(slices.Values(fixture.FullPathFields))
	var classed []string
	for field, class := range subscribeFieldClasses {
		if class == fieldFullPathCause && field != "interest_order" {
			classed = append(classed, field)
		}
	}
	slices.Sort(classed)
	if slices.Equal(classed, listed) {
		return
	}
	var unlisted, unclassed []string
	for _, field := range classed {
		if !slices.Contains(listed, field) {
			unlisted = append(unlisted, field)
		}
	}
	for _, field := range listed {
		if !slices.Contains(classed, field) {
			unclassed = append(unclassed, field)
		}
	}
	t.Fatalf("subscribeFieldClasses classes %v as full-path fields, less interest_order, and %s lists %v: classed and not listed %v, listed and not classed %v",
		classed, subscribeFullPathFieldsFixture, listed, unlisted, unclassed)
}
