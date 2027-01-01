package topology

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"

	reconcile "github.com/cybermonklabs/legion/packages/envoy/internal/topology"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

const newStoresEnv = "ENVOY_NEW_STORES_IN_GLOBAL"

const globalAccount = "$G"

const newStoresAll = "all"

type newStores struct {
	all   bool
	named []string
}

func readNewStores(lookup func(string) (string, bool)) (newStores, error) {
	value, _ := lookup(newStoresEnv)
	switch value {
	case "":
		return newStores{}, nil
	case newStoresAll:
		return newStores{all: true}, nil
	}
	named, declared := strings.Split(value, ","), topology.Declared()
	for _, name := range named {
		if !slices.ContainsFunc(declared, func(store topology.Store) bool { return store.Name() == name }) {
			return newStores{}, fmt.Errorf("%s is %q: the table declares no stream %q; want all, or stream names of the table, such as KV_%s, with a comma between them", newStoresEnv, value, name, topology.SessionRecordsBucket)
		}
	}
	return newStores{named: named}, nil
}

func (n newStores) awaiting(ctx context.Context, conn reconcile.Requester, stderr io.Writer) (func(topology.Store) bool, error) {
	if n.all {
		return nil, nil
	}
	account, err := reconcile.OwnAccount(ctx, conn)
	switch {
	case err != nil && ctx.Err() != nil:
		return nil, err
	case err != nil:
		stderrf(stderr, "%v; the run treats this account as %s\n", err, globalAccount)
	case account != globalAccount:
		return nil, nil
	}
	return func(store topology.Store) bool {
		return store.Global == topology.NotInGlobal && !slices.Contains(n.named, store.Name())
	}, nil
}
