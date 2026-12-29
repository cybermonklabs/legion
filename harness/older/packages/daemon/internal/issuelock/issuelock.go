package issuelock

import "sync"

type Locks struct {
	Waiting func(issue string)

	mu    sync.Mutex
	locks map[string]*lock
}

type lock struct {
	sync.Mutex
	users     int
	accepting bool
}

func (l *Locks) Lock(issue string) (unlock func()) {
	return l.take(issue, false)
}

func (l *Locks) Accept(issue string) (unlock func()) {
	return l.take(issue, true)
}

func (l *Locks) Accepting(issue string) bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	held, ok := l.locks[issue]
	return ok && held.accepting
}

func (l *Locks) take(issue string, accepting bool) func() {
	if l == nil {
		return func() {}
	}
	l.mu.Lock()
	if l.locks == nil {
		l.locks = map[string]*lock{}
	}
	held, ok := l.locks[issue]
	if !ok {
		held = &lock{}
		l.locks[issue] = held
	}
	held.users++
	l.mu.Unlock()
	if !held.TryLock() {
		if l.Waiting != nil {
			l.Waiting(issue)
		}
		held.Lock()
	}
	l.mu.Lock()
	held.accepting = accepting
	l.mu.Unlock()
	return func() {
		l.mu.Lock()
		held.accepting = false
		if held.users--; held.users == 0 {
			delete(l.locks, issue)
		}
		l.mu.Unlock()
		held.Unlock()
	}
}
