package store

import "sync"

// InFlight counts the holders of each operation in one daemon. Its zero value is ready to use.
// A nil *InFlight tracks no operations.
// An InFlight must not be copied after first use.
type InFlight struct {
	mu         sync.Mutex
	operations map[string]int
}

// Begin holds operation until done is called. Concurrent holders each keep it active, and each
// release takes effect only once.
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

// Active reports whether any holder of operation remains. A nil registry has no active operation.
func (f *InFlight) Active(operation string) bool {
	if f == nil {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.operations[operation] > 0
}
