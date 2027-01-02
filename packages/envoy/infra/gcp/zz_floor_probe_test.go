package gcp

import (
	"math/big"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/topology"
)

// Scratch probe for dispatch://INFRA-9487: each set's memory floor with and without the two stores of
// rowsINFRA9487, at the declared ENVOY_NOTIFICATIONS limit and at production's notificationsMaxMiB.
func TestZZFloorProbe(t *testing.T) {
	ours := func(s topology.Store) bool {
		return s.Name() == topology.ControllerFeedReceiptsStream || s.Name() == topology.KeptNoticesStream
	}
	prod := 78508 << 20
	gib := func(r *big.Rat) string { return new(big.Rat).Quo(r, big.NewRat(1<<30, 1)).FloatString(4) }
	for _, set := range []string{topology.TodaySet, topology.OneSet, topology.NativeSet} {
		table, err := readClusteredHubTable(set)
		if err != nil {
			t.Fatalf("%s: %v", set, err)
		}
		stores, err := clusteredHubStores(set)
		if err != nil {
			t.Fatalf("%s: %v", set, err)
		}
		held := slices.ContainsFunc(stores, ours)
		base, err := readClusteredHubTableMemory(slices.DeleteFunc(clusteredHubMemoryStores(stores), ours))
		if err != nil {
			t.Fatalf("%s: %v", set, err)
		}
		for _, limit := range []*int{nil, &prod} {
			with := clusteredHubMemoryFloor(table.notificationsLimit(limit), table.memory)
			without := clusteredHubMemoryFloor(table.notificationsLimit(limit), base)
			delta := new(big.Rat).Sub(with, without)
			t.Logf("FLOOR set=%s streamMaxBytes=%v holdsOurs=%v with=%s B (%s GiB) without=%s B (%s GiB) delta=%s B (%s GiB) subjectsWith=%s idsWith=%s windows=%v owed=%d",
				set, limit != nil, held, with.FloatString(1), gib(with), without.FloatString(1), gib(without), delta.FloatString(1), gib(delta),
				table.memory.subjects.FloatString(0), table.memory.messageIDs.FloatString(1), table.memory.windows, len(table.memory.subjectsOwed))
		}
	}
}
