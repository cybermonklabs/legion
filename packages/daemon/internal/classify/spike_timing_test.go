package classify

import (
	"math/rand/v2"
	"os"
	"testing"
	"time"
)

// TestSpikeTiming times runSpikeSequence on random byte strings (spike measurement only).
func TestSpikeTiming(t *testing.T) {
	if os.Getenv("SPIKE_TIMING") == "" || classifyModelPath() == "" {
		t.Skip("SPIKE_TIMING or CLASSIFY_MODEL unset")
	}
	rng := rand.New(rand.NewPCG(1, 2))
	var worst time.Duration
	total, steps := time.Duration(0), 0
	for i := range 200 {
		b := make([]byte, 50+rng.IntN(1500))
		for k := range b {
			b[k] = byte(rng.IntN(256))
		}
		start := time.Now()
		n := runSpikeSequence(t, b)
		d := time.Since(start)
		total, steps = total+d, steps+n
		if d > worst {
			worst = d
			t.Logf("input %d: %d bytes, %d steps, %v", i, len(b), n, d)
		}
	}
	t.Logf("total %v for %d steps (%v a step), worst %v", total, steps, total/time.Duration(max(steps, 1)), worst)
}
