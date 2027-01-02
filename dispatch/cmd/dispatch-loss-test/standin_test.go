package main

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/testwait"
)

func TestAWaitThatGivesUpFailsItsCallAlone(t *testing.T) {
	p := newProcess()
	beside := p.run(func(*standIn) {
		err := p.run(func(call *standIn) {
			testwait.Fail(call, "no note came", testwait.Wait{What: "a note", Began: time.Now(), End: time.Now()})
		})
		if err == nil || !strings.Contains(err.Error(), "no note came") {
			t.Errorf("the call whose wait gave up answers %v, want the reason of the wait", err)
		}
	})
	if err := errors.Join(beside, p.end()); err != nil {
		t.Errorf("the call beside it, or the end of the program, fails with it: %v", err)
	}
}
