package topology

import (
	"fmt"

	"github.com/sjawhar/envoy/topology"
)

// SelectStores resolves an explicit list of names to the corresponding declarations, in registry order.
func SelectStores(names []string) ([]topology.Store, error) {
	return selectStores(topology.Declared(), names)
}

func selectStores(declared []topology.Store, names []string) ([]topology.Store, error) {
	if len(names) == 0 {
		return nil, fmt.Errorf("name at least one declared store")
	}
	requested := make(map[string]bool, len(names))
	for _, name := range names {
		if name == "" || requested[name] {
			return nil, fmt.Errorf("store names must be nonempty and distinct")
		}
		requested[name] = true
	}
	rows := make([]topology.Store, 0, len(names))
	for _, row := range declared {
		if requested[row.Name()] {
			rows = append(rows, row)
			delete(requested, row.Name())
		}
	}
	for i, name := range names {
		if requested[name] {
			return nil, fmt.Errorf("store at position %d is not declared", i+1)
		}
	}
	return rows, nil
}
