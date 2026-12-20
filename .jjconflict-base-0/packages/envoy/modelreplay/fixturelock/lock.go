// Package fixturelock implements the sequential lock in tests/models/fixture/fixture.qnt.
package fixturelock

// Lock is a single-holder lock for the model fixture. Its zero value is empty.
// It is not a synchronization primitive.
type Lock struct {
	holder string
	held   bool
}

func (l *Lock) Acquire(client string) bool {
	if l.held {
		return false
	}
	l.holder, l.held = client, true
	return true
}

func (l *Lock) Release(client string) bool {
	if !l.held || l.holder != client {
		return false
	}
	*l = Lock{}
	return true
}

// Holder returns the client and whether it holds the lock.
func (l Lock) Holder() (client string, held bool) {
	return l.holder, l.held
}
