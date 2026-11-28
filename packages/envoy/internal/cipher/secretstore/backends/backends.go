// Package backends is the registry of secret stores: the one map cipherd and agent-secrets choose
// a store from, by the name BROKER_SECRETS_STORE and GET /v1/settings carry. Each store is one
// file here, <id>.go, which starts //go:build !cipher_no_<id> and registers the store's Backend,
// so this directory lists the stores of a build and a build tag leaves one out with its SDK. No
// store registers itself from an init function.
//
// A new store is one package, internal/cipher/secretstore/<id>, and one file here, <id>.go, that
// starts //go:build !cipher_no_<id> and registers the store's Backend with
// var _ = register(<id>.Backend{}). Its rows of this package's storeRigs and writerRigs, keyed by
// its ID, run the store contract and the writer contract on it against its fake. Only the
// store's own package tree, this registry and the test-support packages (a name ending in test)
// may import the store or its ServiceSDKs(). A store with a live service puts its live tests
// behind a tag of its own and runs them with scripts/store-live-check.sh <id>. This package's
// tests hold each of these rules, and cmd/cipher's onEachStore needs a rig for the new store in
// that package's own storeRigs.
package backends

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
)

// registry is every store this build holds, by name.
var registry = map[string]secretstore.Backend{}

// register adds b to the registry; each store's file calls it once, as var _ = register(...). A
// second store of one name is a programming error.
func register(b secretstore.Backend) struct{} {
	if _, held := registry[b.Name()]; held {
		panic("secretstore/backends: two stores are named " + b.Name())
	}
	registry[b.Name()] = b
	return struct{}{}
}

// All is every store this build holds, sorted by name.
func All() []secretstore.Backend {
	all := make([]secretstore.Backend, 0, len(registry))
	for _, b := range registry {
		all = append(all, b)
	}
	slices.SortFunc(all, func(a, b secretstore.Backend) int { return cmp.Compare(a.Name(), b.Name()) })
	return all
}

// IDs is the ID of every store this build holds (Backend.ID), in All's order: the keys a writer's
// options may name (secretstore.WriterOptions.CheckStores).
func IDs() []string {
	all := All()
	ids := make([]string, 0, len(all))
	for _, b := range all {
		ids = append(ids, b.ID())
	}
	return ids
}

// Lookup answers the store named name, or an error naming every store this build holds.
func Lookup(name string) (secretstore.Backend, error) {
	if b, ok := registry[name]; ok {
		return b, nil
	}
	names := make([]string, 0, len(registry))
	for _, b := range All() {
		names = append(names, b.Name())
	}
	return nil, fmt.Errorf("BROKER_SECRETS_STORE must be one of %s, got %s", strings.Join(names, ", "), strconv.Quote(name))
}
