package backends

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
)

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

func All() []secretstore.Backend {
	all := make([]secretstore.Backend, 0, len(registry))
	for _, b := range registry {
		all = append(all, b)
	}
	slices.SortFunc(all, func(a, b secretstore.Backend) int { return cmp.Compare(a.Name(), b.Name()) })
	return all
}

// Holding is All without each store that holds no secret (secretstore.Empty).
func Holding() []secretstore.Backend {
	return slices.DeleteFunc(All(), func(b secretstore.Backend) bool {
		_, empty := b.(secretstore.Empty)
		return empty
	})
}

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
