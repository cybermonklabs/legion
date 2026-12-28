package testfifo

import (
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

var ErrUnsupported = errors.New("testfifo: the kernel keeps no record of what each thread of this process is asleep in (/proc/self/task/<tid>/syscall), as gVisor and darwin keep none")

type Watch struct {
	Path string
	seen bool
}

func WatchBeside(start <-chan struct{}, paths ...string) (stop func() (string, error)) {
	type answer struct {
		opened string
		err    error
	}
	quit := make(chan struct{})
	answered := make(chan answer, 1)
	go func() {
		watches := make([]*Watch, len(paths))
		for i, path := range paths {
			watches[i] = &Watch{Path: path}
		}
		poll := time.NewTicker(testwait.Poll)
		defer poll.Stop()
		for started := start == nil; ; {
			select {
			case <-quit:
				answered <- answer{}
				return
			case <-poll.C:
			}
			if !started {
				select {
				case <-start:
					started = true
				default:
					continue
				}
			}
			for _, watch := range watches {
				opened, err := watch.Opened()
				if err != nil || opened {
					seen := answer{err: err}
					if opened {
						seen.opened = watch.Path
					}
					answered <- seen
					return
				}
			}
		}
	}()
	var once sync.Once
	var seen answer
	return func() (string, error) {
		once.Do(func() {
			close(quit)
			seen = <-answered
		})
		return seen.opened, seen.err
	}
}

func RequireWatch(t testing.TB) {
	t.Helper()
	err := supported()
	switch {
	case err == nil:
		return
	case errors.Is(err, ErrUnsupported):
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Fatalf("%v: CI's runners keep it, so this runner is broken", err)
		}
		t.Skipf("%v: this row cannot tell a plain open of its fifo from a correct one here", err)
	default:
		t.Fatalf("cannot tell whether the kernel keeps a record of what each thread is asleep in: %v", err)
	}
}
