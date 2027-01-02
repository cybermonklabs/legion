package storetest

import (
	"fmt"
	"runtime"
	"testing"
)

type stopsOnFatal struct {
	*testing.T
	failed   chan<- string
	returned <-chan struct{}
}

func (s stopsOnFatal) Fatalf(format string, args ...any) {
	select {
	case <-s.returned:
		s.T.Helper()
		s.T.Fatalf(format, args...)
	default:
	}
	s.failed <- fmt.Sprintf(format, args...)
	runtime.Goexit()
}

func (s stopsOnFatal) Fatal(args ...any) {
	select {
	case <-s.returned:
		s.T.Helper()
		s.T.Fatal(args...)
	default:
	}
	s.failed <- fmt.Sprint(args...)
	runtime.Goexit()
}

func fatalOf(t *testing.T, call func(t testing.TB)) string {
	failed := make(chan string, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		call(stopsOnFatal{T: t, failed: failed, returned: done})
	}()
	<-done
	select {
	case message := <-failed:
		return message
	default:
		return ""
	}
}
