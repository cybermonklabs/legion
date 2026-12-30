//go:build testhooks

package apitest

import (
	"context"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
)

var lostReaders struct {
	sync.Mutex
	asked map[string]bool
}

type ExpectsLostReader struct{}

func RecordLostReader(ctx context.Context, asked, reason string) {
	if expected, _ := ctx.Value(ExpectsLostReader{}).(*atomic.Pointer[string]); expected != nil {
		expected.Store(new(asked + ": " + reason))
		return
	}
	lostReaders.Lock()
	defer lostReaders.Unlock()
	if lostReaders.asked == nil {
		lostReaders.asked = map[string]bool{}
	}
	lostReaders.asked[asked+": "+reason] = true
}

func AskedWithNoReader() []string {
	lostReaders.Lock()
	defer lostReaders.Unlock()
	return slices.Sorted(maps.Keys(lostReaders.asked))
}
