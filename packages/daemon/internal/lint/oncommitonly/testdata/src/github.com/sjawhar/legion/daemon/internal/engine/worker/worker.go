package worker

import "github.com/sjawhar/legion/daemon/internal/store"

func allowed() {
	store.OnCommit(func() {})
}
