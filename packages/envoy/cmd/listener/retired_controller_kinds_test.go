package main

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

// The pi-envoy plugin keeps its own copy of these kinds, and its test compares that copy with the
// same fixture, so the plugin settles unseen exactly the notices this listener retires.
const retiredControllerKindsFixturePath = "../../../contracts/fixtures/retired-controller-notice-kinds.json"

func TestTheRetiredControllerKindsAreTheSharedFixture(t *testing.T) {
	data, err := os.ReadFile(retiredControllerKindsFixturePath)
	require.NoError(t, err)
	var fixture map[string]string
	require.NoError(t, json.Unmarshal(data, &fixture))
	require.NotEmpty(t, fixture, "the fixture names no kind, so it can check nothing")

	require.Equal(t, fixture, legacyControllerClasses)
	for kind, class := range fixture {
		require.Equal(t, class, legacyControllerClass(kind), kind)
	}
	require.Empty(t, legacyControllerClass("tree-stalled"))
}
