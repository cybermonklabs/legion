package writerhold

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
)

// The writer census is read again after a pause only while another reading follows: a census that
// is never whole, here one whose step-1 read found a stream STREAM.LIST does not hold, is read
// censusReadings times with a pause between each two, and is UNKNOWN at once after its last
// reading. The control is a wholeCensusIn that pauses after its last reading too, and so
// censusReadings times.
func TestTheWholeCensusPausesOnlyBetweenReadings(t *testing.T) {
	_, url := testnats.Start(t)
	nc := testnats.Connect(t, url)
	t.Cleanup(nc.Close)
	pauses := 0
	err := wholeCensusIn(t.Context(), nc, StepCensus, repliesWindow, []string{"KV_never_listed"}, nil, func(context.Context, time.Duration) error {
		pauses++
		return nil
	})
	requireUnknown(t, err, StepCensus, "KV_never_listed")
	require.Equal(t, censusReadings-1, pauses)
}
