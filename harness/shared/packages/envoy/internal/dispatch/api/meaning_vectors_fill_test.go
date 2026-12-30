package api

import (
	"math"
	"testing"
	"time"
)

func TestMeaningVectorFillPacing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		pacing  MeaningVectorsPacing
		elapsed time.Duration
		wal     int64
		want    time.Duration
	}{
		{"duty controls", MeaningVectorsPacing{Duty: 0.25, WALBytesPerSecond: 1 << 20}, time.Second, 0, 3 * time.Second},
		{"WAL controls", MeaningVectorsPacing{Duty: 1, WALBytesPerSecond: 1 << 20}, time.Second, 4 << 20, 3 * time.Second},
		{"no wait", MeaningVectorsPacing{Duty: 1, WALBytesPerSecond: 1 << 20}, time.Second, 0, 0},
		{"saturates", MeaningVectorsPacing{Duty: 0.001, WALBytesPerSecond: 1}, time.Second, math.MaxInt64, time.Duration(math.MaxInt64)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.pacing.pause(tc.elapsed, tc.wal); got != tc.want {
				t.Fatalf("pause = %s, want %s", got, tc.want)
			}
		})
	}
}
