package secretstore

import "fmt"

type StoreOptions interface {
	StoreID() string
}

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
