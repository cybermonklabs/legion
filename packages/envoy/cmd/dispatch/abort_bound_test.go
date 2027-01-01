package main

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func TestTheAbortBoundIsNotBelowTheSlowestMeasuredCancel(t *testing.T) {
	t.Parallel()
	if store.AbortedStatementBound < 2800*time.Millisecond {
		t.Errorf("the abort bound is %s, below the slowest measured cancel of 2.8 s", store.AbortedStatementBound)
	}
}
