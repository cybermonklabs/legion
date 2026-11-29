package secretstore

import "fmt"

// StoreOptions are one store's collaborators, as its writer reaches through them (the clients it
// dials, the credential sources it reads, the clock of a call), each an interface or function
// field whose zero value is the store's production default. A store's OpenWriter takes its own
// from WriterOptions.Stores by its ID (OptionsFor).
type StoreOptions interface {
	// StoreID is the ID of the store these options are for (Backend.ID).
	StoreID() string
}

// OptionsFor answers the options opts holds for T's store, as T, the store's own options type: the
// zero T, the store's production defaults, where opts holds none. The store is the one T names
// (T's StoreID), so the key a store reads by is its own options type's and cannot drift from it.
// It refuses, naming what it was given, options under that ID that are not a T and more than one
// entry for it: a lookup never ignores what it was handed, so options a caller meant for a store
// reach it or stop the open.
func OptionsFor[T StoreOptions](opts WriterOptions) (T, error) {
	var found T
	id := found.StoreID()
	n := 0
	for _, o := range opts.Stores {
		if o == nil || o.StoreID() != id {
			continue
		}
		n++
		typed, ok := o.(T)
		if !ok {
			return found, fmt.Errorf("the writer options for the %s store are a %T, not the %T that store takes", id, o, found)
		}
		found = typed
	}
	if n > 1 {
		return found, fmt.Errorf("the writer options hold %d entries for the %s store; give it one", n, id)
	}
	return found, nil
}
