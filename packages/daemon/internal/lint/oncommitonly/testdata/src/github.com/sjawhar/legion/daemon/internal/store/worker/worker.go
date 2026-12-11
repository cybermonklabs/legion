package worker

import "github.com/sjawhar/legion/daemon/internal/store"

func forbidden() {
	store.OnCommit(func() {}) // want ".+"
}
