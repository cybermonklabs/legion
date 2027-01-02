package testdb

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

type cloneWait struct {
	testing.TB
	deadline time.Time
	failure  string
}

func (w *cloneWait) Deadline() (time.Time, bool) { return w.deadline, true }

func (w *cloneWait) Fatal(args ...any) { w.failure = fmt.Sprint(args...); runtime.Goexit() }

func (w *cloneWait) Fatalf(format string, args ...any) {
	w.failure = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

// idleTemplate is a Template whose template database counts as made and whose spare makers count
// as started, so a Clone of its prefix waits for a spare that never comes, with no server.
func idleTemplate(prefix string) *Template {
	s := &Template{
		prefix:  prefix,
		migrate: func(context.Context, string) error { return nil },
		spare:   make(chan spareClone),
	}
	s.once.Do(func() {})
	s.startSpares.Do(func() {})
	return s
}

func TestACloneWaitNamesTheEndThatStoppedIt(t *testing.T) {
	t.Setenv(dsnName, "postgres://example@127.0.0.1:5433/example")
	const prefix = "legion_wait_test"
	for _, tc := range []struct {
		name        string
		left        time.Duration
		waits       time.Duration
		want        []string
		mustNotName string
		whyNotNamed string
	}{
		{
			name:        "the test binary's deadline less testwait.Margin ends the wait",
			left:        time.Second,
			waits:       time.Second,
			want:        []string{prefix, "after 1s", "the test binary's deadline less " + testwait.Margin().String()},
			mustNotName: "no spare maker",
			whyNotNamed: "the deadline, not a missing maker, ended this wait",
		},
		{
			name:        "the wait's own span ends with time left and no clone made",
			left:        time.Hour,
			waits:       testwait.DefaultSpan,
			want:        []string{"no spare maker had made a clone of " + prefix, "after 5m0s"},
			mustNotName: "deadline",
			whyNotNamed: "the binary's deadline less testwait.Margin was still an hour away when the wait began",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := idleTemplate(prefix)
				began := time.Now()
				wait := &cloneWait{TB: t, deadline: began.Add(testwait.Margin() + tc.left)}
				done := make(chan struct{})
				go func() {
					defer close(done)
					s.Clone(wait, prefix)
				}()
				<-done
				if waited := time.Since(began); waited != tc.waits {
					t.Errorf("Clone waited %s, want %s", waited, tc.waits)
				}
				if wait.failure == "" {
					t.Fatal("Clone returned with no clone made and no failure")
				}
				for _, want := range tc.want {
					if !strings.Contains(wait.failure, want) {
						t.Errorf("the failure does not say %q:\n%s", want, wait.failure)
					}
				}
				if strings.Contains(wait.failure, tc.mustNotName) {
					t.Errorf("the failure names %q, but %s:\n%s", tc.mustNotName, tc.whyNotNamed, wait.failure)
				}
			})
		})
	}
}
