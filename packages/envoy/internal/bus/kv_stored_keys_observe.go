//go:build !intake_memory_proof

package bus

import "context"

type storedKeysWalk func(context.Context, string, uint64, func(int) (subjectsPage, error), func(string) error) error

// observeStoredKeysPage is an identity in ordinary builds. The compiler can
// inline it without allocating an observer or changing the listing's calls.
func observeStoredKeysPage(_ string, walk storedKeysWalk) storedKeysWalk { return walk }
