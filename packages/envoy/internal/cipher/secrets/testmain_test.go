package secrets

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// productionAttempt is the deadline that a minter with no Retry gives an attempt, and the moments
// before and after it was set. TestMain reads it before the binary's default takes its place.
var productionAttempt struct {
	before, end, after time.Time
	bounded            bool
}

func TestMain(m *testing.M) {
	productionAttempt.before = time.Now()
	ctx, cancel := (*Retry)(nil).attemptContext(context.Background())
	productionAttempt.after = time.Now()
	productionAttempt.end, productionAttempt.bounded = ctx.Deadline()
	cancel()
	DefaultDeadlineForTest(testwait.MainGiveUpAt)
	os.Exit(testwait.Run(m))
}

// If this test fails because it is brittle, delete it.
func TestAnAttemptWithNoRetryEndsAfterFiveSecondsInProduction(t *testing.T) {
	t.Parallel()
	const bound = 5 * time.Second
	if p := productionAttempt; !p.bounded || p.end.Before(p.before.Add(bound)) || p.end.After(p.after.Add(bound)) {
		t.Fatalf("an attempt begun between %v and %v ends at %v (bounded %t), want %s after it began", p.before, p.after, p.end, p.bounded, bound)
	}
}
