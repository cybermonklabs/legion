package store

import "sync"

type InFlight struct {
	mu         sync.Mutex
	operations map[string]int
}

func (f *InFlight) Begin(operation string) (done func()) {
	if f == nil {
		return func() {}
	}
	f.mu.Lock()
	if f.operations == nil {
		f.operations = make(map[string]int)
	}
	f.operations[operation]++
	f.mu.Unlock()
	return sync.OnceFunc(func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.operations[operation]--; f.operations[operation] == 0 {
			delete(f.operations, operation)
		}
	})
}

func (f *InFlight) Active(operation string) bool {
	if f == nil {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.operations[operation] > 0
}
