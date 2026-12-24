package daemon

import (
	"sync"
	"testing"
)

func subtestsAtOnce(t *testing.T) (run func(name string, f func(t *testing.T)), wait func()) {
	var running sync.WaitGroup
	return func(name string, f func(t *testing.T)) {
		running.Go(func() { t.Run(name, f) })
	}, running.Wait
}
