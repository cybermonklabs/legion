package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
)

// Each class of a step's failures doubles a wait of its own from refusedRetryFirst up to
// refusedRetryCap, so a refusal of one kind that follows another's waits from the first wait
// again: the main connect's grant refusal and its connection limit, which once shared one wait,
// and a later connection's grant refusal, release floor and other failures, which did too.
func TestEachStartClassBacksOffOnItsOwnWait(t *testing.T) {
	t.Parallel()
	backoff := newStartBackoff(clock.Real())
	for i, step := range []struct {
		class startClass
		want  time.Duration
	}{
		{classGrantRefused, time.Second},
		{classGrantRefused, 2 * time.Second},
		{classConnectionLimit, time.Second},
		{classGrantRefused, 4 * time.Second},
		{classOther, time.Second},
		{classReleaseRefused, time.Second},
	} {
		if got := backoff.take(step.class); got != step.want {
			t.Fatalf("wait %d, class %d = %s, want %s", i+1, step.class, got, step.want)
		}
	}
	capped := newRefusedBackoff(16 * time.Second)
	for _, want := range []time.Duration{16 * time.Second, refusedRetryCap, refusedRetryCap} {
		if got := capped.take(); got != want {
			t.Fatalf("a backoff from 16 s waits %s, want %s", got, want)
		}
	}
}
