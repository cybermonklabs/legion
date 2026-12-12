package intake

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// loseGitHub has r's GitHub durable apply pull requests 1 to through, lose its durable, and miss
// pull requests through+1 to last to retention.
func loseGitHub(t *testing.T, r *lossRig, through, last int) string {
	t.Helper()
	name := githubConsumerName(r.spec.Project)
	r.checkpoint(t, name, factMarks(), func() uint64 {
		var seq uint64
		for n := 1; n <= through; n++ {
			seq = publish(t, r.js, fmt.Sprintf("notifications.github.sjawhar.legion.pr.%d", n), pullRequestOpenedEnvelope(t, n)).Sequence
		}
		return seq
	})
	r.lose(t, name, func() uint64 {
		var seq uint64
		for n := through + 1; n <= last; n++ {
			seq = publish(t, r.js, fmt.Sprintf("notifications.github.sjawhar.legion.pr.%d", n), pullRequestOpenedEnvelope(t, n)).Sequence
		}
		return seq
	})
	return name
}

// A GitHub repair whose start read keeps failing waits the delay a failed message waits before each
// next try (retryDelay, doubling from NakDelay), not a flat NakDelay, and is given up at the bound
// a failed message is given up at: the gap resolves as given up, with a record of the give-up, and
// no further try is made. The state shows the given-up gap with its note for a day after it closed,
// and not after.
func TestAGitHubRepairThatKeepsFailingBacksOffAndGivesUpWithARecord(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newLossRig(t)
	r.spec.NakDelay, r.spec.NakDelayCap = 200*time.Millisecond, 10*time.Second
	r.spec.GiveUpDeliveries, r.spec.GiveUpAfter = 3, time.Nanosecond
	name := loseGitHub(t, r, 3, 9)
	var mu sync.Mutex
	var calls []time.Time
	r.spec.RepairGitHub = func(context.Context) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, time.Now())
		return "", errors.New("GitHub answered GET /repos/acme/widgets/pulls/10 with 502")
	}
	consumers := r.open(t)
	defer runConsumers(t, consumers, factMarks())()
	testwait.Eventually(t, "the GitHub gap given up", func() bool { return openGaps(t, r.pool, name) == 0 })
	mu.Lock()
	tries := append([]time.Time(nil), calls...)
	mu.Unlock()
	if len(tries) != r.spec.GiveUpDeliveries {
		t.Fatalf("the GitHub repair was tried %d times, want the give-up bound, %d", len(tries), r.spec.GiveUpDeliveries)
	}
	for i := 1; i < len(tries); i++ {
		want, _ := retryDelay(uint64(i), r.spec, nil)
		if waited := tries[i].Sub(tries[i-1]); waited < want {
			t.Fatalf("try %d came %v after the one before, want at least retryDelay(%d) = %v", i+1, waited, i, want)
		}
	}
	note, givenUp := latestGap(t, r.pool, name)
	if !givenUp || !strings.Contains(note, "gave up") || !strings.Contains(note, "502") || !strings.Contains(note, "the 5 stream messages of the gap were not read again") {
		t.Fatalf("the gap closed with note %q, given up %t; want it given up, its note saying why and how much was not read", note, givenUp)
	}
	lag := consumers.Lag(ctx)[githubDurable]
	if lag.Gap != nil || lag.GivenUpGap == nil || lag.GivenUpGap.Note != note || lag.GivenUpGap.ResolvedAt.IsZero() {
		t.Fatalf("the state's gaps = %+v open and %+v given up, want none open and the given-up gap with note %q", lag.Gap, lag.GivenUpGap, note)
	}
	if _, err := r.pool.Exec(ctx, `update intake_epochs set gap_resolved_at = gap_resolved_at - interval '25 hours' where consumer = $1`, name); err != nil {
		t.Fatal(err)
	}
	if lag := consumers.Lag(ctx)[githubDurable]; lag.GivenUpGap != nil {
		t.Fatalf("the state shows %+v, a gap given up 25 hours ago, want it shown for a day only", lag.GivenUpGap)
	}
}

// A GitHub repair that finds pull requests GitHub answers 404 or 410 for counts them as covered:
// nothing is left to read of a pull request GitHub no longer has. The gap resolves at the first
// try, not given up, and its record names what was not found.
func TestAGitHubRepairCountsMissingPullRequestsAsCoveredWithARecord(t *testing.T) {
	t.Parallel()
	r := newLossRig(t)
	name := loseGitHub(t, r, 1, 4)
	var mu sync.Mutex
	tries := 0
	r.spec.RepairGitHub = func(context.Context) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		tries++
		return "covered: INFRA-3530's pull request oh-my-pi#10 answered 404", nil
	}
	consumers := r.open(t)
	defer runConsumers(t, consumers, factMarks())()
	testwait.Eventually(t, "the GitHub gap resolved", func() bool { return openGaps(t, r.pool, name) == 0 })
	note, givenUp := latestGap(t, r.pool, name)
	mu.Lock()
	defer mu.Unlock()
	if tries != 1 || !strings.Contains(note, "oh-my-pi#10") || givenUp {
		t.Fatalf("the repair was tried %d times and recorded %q, given up %t; want one try whose record names the missing pull request, not given up", tries, note, givenUp)
	}
	if lag := consumers.Lag(t.Context())[githubDurable]; lag.GivenUpGap != nil {
		t.Fatalf("the state shows %+v given up, want no given-up gap", lag.GivenUpGap)
	}
}
