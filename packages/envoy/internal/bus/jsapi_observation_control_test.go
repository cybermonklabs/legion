//go:build envoy_observation_test

package bus

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// An outcome that a call running aside counts after its operation gave up on the call and counted
// its own outcome links no answer, and leaves the answer kept under the operation's goroutine to
// that goroutine's next operation. The test's goroutine runs an operation through boundedBeside,
// whose call counts the operation's answer, ends its ctx and is held, so boundedBeside gives up on
// it. The operation counts its outcome, a cut is copied, the goroutine's next operation counts its
// answer, and a second cut is copied. The call, released, then counts a late answer and its own
// outcome, as KeptRoleForLaneSubjectsBy's call does, and the next operation counts its outcome
// last: its outcome reports its own answer, counted after the first cut.
func TestAnOutcomeCountedAsideAfterItsOperationSettledLinksNoAnswer(t *testing.T) {
	// Not parallel: it installs the observation hook, which every bank of the process reports to
	// (SetAPIObservation).
	bank := NewJetStreamAPIBank(metrics.NewProcessIdentity())
	var mu sync.Mutex
	var settled []string
	SetAPIObservation(func(event APIObservation) {
		if event.Bank != bank || event.Boundary != "api-operation-settled" {
			return
		}
		answered := "none"
		if event.AnsweredEpoch != nil {
			answered = fmt.Sprint(*event.AnsweredEpoch)
		}
		mu.Lock()
		settled = append(settled, fmt.Sprintf("%s: epoch %d, answered epoch %s", event.Caller, event.Epoch, answered))
		mu.Unlock()
	})
	t.Cleanup(func() { SetAPIObservation(nil) })

	const info = "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS"
	answer := []byte(`{"type":"io.nats.jetstream.api.v1.stream_info_response"}`)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	held, counted := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(held) })
	t.Cleanup(release)
	_, answered, err := boundedBeside(ctx, func() connWatch { return connWatch{} }, func() (int, error) {
		bank.SDKAnswer(info, answer, nil)
		cancel()
		<-held
		bank.SDKAnswer(info, answer, nil)
		value, err := countedOperation(bank, CallerStreamSubjects, 7, nil)
		close(counted)
		return value, err
	})
	if answered || !errors.Is(err, context.Canceled) {
		t.Fatalf("boundedBeside answered %t, %v; want it to give up on the held call with ctx's error", answered, err)
	}
	bank.OperationReturnedError(CallerKeptLane, OperationAPI)
	bank.cut()
	bank.SDKAnswer(info, answer, nil)
	bank.cut()
	release()
	testwait.Receive(t, "the call aside to count its outcome", counted)
	bank.OperationSucceeded(CallerStoredRead, OperationAPI)

	mu.Lock()
	got := slices.Clone(settled)
	mu.Unlock()
	// The operation's answer, counted aside before it gave up, is its own; the late outcome links
	// none; the next operation's outcome links its answer, counted after the first cut.
	want := []string{
		"kept_lane: epoch 0, answered epoch 0",
		"stream_subjects: epoch 2, answered epoch none",
		"stored_read: epoch 2, answered epoch 1",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the outcomes settled as\n\t%s\nwant\n\t%s", strings.Join(got, "\n\t"), strings.Join(want, "\n\t"))
	}
}
