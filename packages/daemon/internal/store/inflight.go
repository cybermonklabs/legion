package store

import "sync"

// InFlight counts the holders of each operation in one daemon. Its zero value is ready to use.
// A nil *InFlight tracks no operations, as for an API server with no store.
// An InFlight must not be copied after first use.
type InFlight struct {
	mu         sync.Mutex
	operations map[string]int
}

// Begin holds key until done is called. Concurrent holders each keep it active, and each release
// takes effect only once. Own-write callers begin before recording intent and release only after
// keeping what Dispatch's answer settled.
func (f *InFlight) Begin(key string) (done func()) {
	if f == nil {
		return func() {}
	}
	f.mu.Lock()
	if f.operations == nil {
		f.operations = make(map[string]int)
	}
	f.operations[key]++
	f.mu.Unlock()
	return sync.OnceFunc(func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.operations[key]--; f.operations[key] == 0 {
			delete(f.operations, key)
		}
	})
}

// Active reports whether any holder of key remains. A nil registry has no active operation.
func (f *InFlight) Active(key string) bool {
	if f == nil {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.operations[key] > 0
}
