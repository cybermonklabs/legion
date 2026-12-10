package main

import (
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// heldLensKindKey is the lock of lens kind id that lens-kind-add's transaction takes first
// (graphstore.LensKindKey), which the rows of lens_kind_hold_test.go hold in another session.
func heldLensKindKey(id string) store.AdvisoryKey {
	return graphstore.LensKindKey(id)
}
