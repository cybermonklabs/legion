//go:build testhooks

package apitest

import (
	"fmt"
	"runtime"
	"testing"
)

type stoppedTest struct {
	testing.TB
	failure string
}

func (s *stoppedTest) Helper() {}

func (s *stoppedTest) Fatalf(format string, args ...any) {
	s.failure = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

// WordsThatStop is the words with which the helper that act calls stops its test, and no words where it
// lets the test go on. The test of t goes on in both cases.
func WordsThatStop(t testing.TB, act func(testing.TB)) string {
	stopped := &stoppedTest{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		act(stopped)
	}()
	<-done
	return stopped.failure
}
