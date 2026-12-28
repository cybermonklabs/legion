package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

type stalledStore struct {
	failingStore
	mu       sync.Mutex
	stalled  bool
	bound    time.Duration
	refused  int
	recorded map[uint64]int
}

func (s *stalledStore) RecordHeld(ctx context.Context, observation contracts.CIObservation) ([]contracts.CIHead, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.stalled {
		s.stalled = true
		if until, bounded := ctx.Deadline(); bounded {
			s.bound = time.Until(until)
			<-ctx.Done()
		}
	}
	if err := ctx.Err(); err != nil {
		s.refused++
		return nil, err
	}
	s.recorded[observation.CheckRunID]++
	return nil, nil
}

// A store that holds up the first answer of a batch uses up the batch's time. The answers behind it
// go back to the stream with it, and each is folded once the stream hands it out again.
func TestTheRepairAnswersABatchDoesNotReachAreFoldedLater(t *testing.T) {
	t.Parallel()
	client := setupTestNATS(t)
	store := &stalledStore{recorded: map[uint64]int{}}
	const batch = 50 * time.Millisecond
	r := &ciRepairs{client: client, store: store, verdictAppID: "77", logger: slog.New(slog.NewTextHandler(io.Discard, nil)), retry: 10 * time.Millisecond, batch: batch}
	if err := r.bind(t.Context()); err != nil {
		t.Fatalf("create the durable: %v", err)
	}
	const answers = 5
	for id := 1; id <= answers; id++ {
		envelope := contracts.GithubCIRepairEnvelope(contracts.RepairInput{
			Kind: contracts.GithubCheckRun, Repo: repairRepo, ObjectID: int64(id), Attempt: 1, HeadSHA: repairHeldCommit, Reason: contracts.RepairSuiteShort,
			Boundary: 1, BoundaryEpoch: 1, ReadAt: time.Date(2026, 12, 20, 1, 10, 0, 0, time.UTC), Status: 200, Phase: contracts.RepairPhaseObject,
			ListingLast: true, ListingResult: contracts.ListingChanged,
			Body: json.RawMessage(fmt.Sprintf(`{"id":%d,"name":"build-%d","head_sha":%q,"status":"completed","conclusion":"success",`+
				`"started_at":"2026-12-20T01:00:00Z","completed_at":"2026-12-20T01:04:00Z","app":{"id":15368},"check_suite":{"id":900}}`, id, id, repairHeldCommit)),
		})
		data, err := json.Marshal(envelope)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.JS().Publish(envelope.Topic, data); err != nil {
			t.Fatalf("publish answer %d: %v", id, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.run(ctx)
	}()
	testwait.Until(t, "each answer to be folded", func() (string, bool) {
		store.mu.Lock()
		defer store.mu.Unlock()
		return fmt.Sprint(store.recorded), len(store.recorded) == answers
	})
	cancel()
	testwait.Receive(t, "the loop to end", done)
	if store.bound <= 0 || store.bound > batch || store.refused != answers {
		t.Fatalf("the first batch had %v and handed back %d answers, want at most %v and all %d", store.bound, store.refused, batch, answers)
	}
	for id, times := range store.recorded {
		if times != 1 {
			t.Errorf("answer %d was folded %d times, want once", id, times)
		}
	}
}
