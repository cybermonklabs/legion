package main

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/testlimits"
)

func TestAsManyTestsAsSlotsOpenATemplateThatTwoProcessesBuild(t *testing.T) {
	t.Parallel()
	storetest.SkipWithoutDatabase(t)
	slots := newProcessSlots(testlimits.MaxProcessesAtOnce)
	for i := range testlimits.MaxProcessesAtOnce {
		t.Run(fmt.Sprintf("test %d", i+1), func(t *testing.T) {
			t.Parallel()
			slots.refuseHeld(t)
			storetest.OpenBuilt(t, storetest.Built{
				Key: t.Name()[:strings.LastIndex(t.Name(), "/")], From: storetest.Template1,
				Build: func(context.Context, string) error {
					for range 2 {
						slots.take(t)()
					}
					return nil
				},
			})
			slots.reserve(t, 2)
			slots.take(t)
			slots.take(t)
		})
	}
}

type refusedTest struct {
	testing.TB
	refusal string
}

func (r *refusedTest) Setenv(string, string) { panic("other tests run beside it") }

func (r *refusedTest) Fatalf(format string, args ...any) {
	r.refusal = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

func TestATestThatHoldsSlotsOpensNoTemplateThatAProcessBuilds(t *testing.T) {
	t.Parallel()
	slots := newProcessSlots(2)
	refusal := func() string {
		refused := &refusedTest{TB: t}
		ended := make(chan struct{})
		go func() {
			defer close(ended)
			slots.refuseHeld(refused)
		}()
		<-ended
		return refused.refusal
	}
	if got := refusal(); got != "" {
		t.Errorf("a test that holds no slot is refused: %s", got)
	}
	slots.reserve(t, 2)
	if got := refusal(); !strings.Contains(got, "holds 2 process slots") {
		t.Errorf("a test that reserved 2 slots beside other tests is told %q; want the refusal that names them", got)
	}
}
