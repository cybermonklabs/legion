//go:build linux

package helper

import (
	"log/slog"
	"testing"
	"time"
)

func TestADrainWithNoBoundSetEndsAMinuteAfterItBegan(t *testing.T) {
	t.Parallel()
	r := newLoggedRigOn(t, "", slog.New(slog.DiscardHandler))
	r.login(t)
	if d := r.call(t, Request{Op: "drain"}); !d.OK || len(d.Sessions) != 0 {
		t.Fatalf("drain: %+v", d)
	}
	r.clock.Advance(time.Minute - time.Millisecond)
	if !r.srv.Registry.Draining() {
		t.Fatal("a drain with no bound set ended before its minute")
	}
	r.clock.Advance(time.Millisecond)
	if r.srv.Registry.Draining() {
		t.Fatal("a drain with no bound set still holds after its minute")
	}
}
