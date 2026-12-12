//go:build !intake_memory_proof

package bus

// observeStoredKeysPage is an identity in ordinary builds. The compiler can
// inline it without allocating an observer or changing the listing's calls.
func observeStoredKeysPage(_ string, walk storedKeysWalk) storedKeysWalk { return walk }
