package tree

import commits "github.com/sjawhar/legion/daemon/internal/store"

func forbidden() {
	commits.OnCommit(func() {}) // want ".+"
}

func OnCommit(f func()) { f() }

func otherFunction() {
	OnCommit(func() {})
}
