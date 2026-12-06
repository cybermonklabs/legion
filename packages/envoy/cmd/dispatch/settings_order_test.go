package main

import (
	"slices"
	"testing"
)

func TestOrderedSettingsKeepsGroupAndRowOrder(t *testing.T) {
	t.Parallel()
	got := orderedSettings([]settingGroup{
		{Order: 20, Settings: []setting{{Name: "THIRD"}}},
		{Order: 10, Settings: []setting{{Name: "FIRST"}, {Name: "SECOND"}}},
	})
	want := []setting{{Name: "FIRST"}, {Name: "SECOND"}, {Name: "THIRD"}}
	if !slices.Equal(got, want) {
		t.Errorf("orderedSettings = %v, want %v", got, want)
	}
}

func TestOrderedSettingsRefusesDuplicateGroupOrder(t *testing.T) {
	t.Parallel()
	defer func() {
		if recovered := recover(); recovered == nil {
			t.Fatal("orderedSettings accepted duplicate group orders")
		}
	}()
	orderedSettings([]settingGroup{{Order: 10}, {Order: 10}})
}
