package store

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

func TestMomentOnHandsNoMomentWithoutAClockAndTheClocksReadingWithOne(t *testing.T) {
	t.Parallel()
	if at := MomentOn(nil); at != nil {
		t.Fatalf("MomentOn(nil) = %s, want nil, so the statement's own now() stamps and judges", at)
	}
	fake := clocktest.New(time.Date(2026, time.November, 22, 3, 4, 5, 123456789, time.UTC))
	want := time.Date(2026, time.November, 22, 3, 4, 5, 123456000, time.UTC)
	if at := MomentOn(fake); at == nil || !at.Equal(want) {
		t.Fatalf("MomentOn(a fake at %s) = %v, want %s, its reading cut to the microsecond", fake.Now(), at, want)
	}
}
