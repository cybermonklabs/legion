package store

import (
	"context"

	"github.com/sjawhar/envoy/topology"
)

// declaredStoresKey carries a package test's own rows on its context. No command, flag, archive,
// server answer or exported setter supplies this key, so the production path always uses the
// build's topology declaration. A test must not change its rows while a command reads them.
type declaredStoresKey struct{}

func declaredStores(ctx context.Context) []topology.Store {
	if rows, ok := ctx.Value(declaredStoresKey{}).([]topology.Store); ok {
		return rows
	}
	return topology.Declared()
}

func backedUpStores(rows []topology.Store) []string {
	var stores []string
	for _, row := range rows {
		if row.BackedUp {
			stores = append(stores, row.Name())
		}
	}
	return stores
}

// sourcePairContains reports whether name is the destination or origin of a declared consumer
// source. No production row declares one in this build.
func sourcePairContains(rows []topology.Store, name string) bool {
	for _, row := range rows {
		if row.ConsumerSource != nil && (row.Name() == name || row.ConsumerSource.Origin == name) {
			return true
		}
	}
	return false
}
