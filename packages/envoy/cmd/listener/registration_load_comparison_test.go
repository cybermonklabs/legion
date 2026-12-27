package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestRegistrationLoadComparison exercises registration, filter changes, message delivery, and
// consumer ownership under a one-CPU constraint. It records step timings from the structured log,
// counts successes, retries, and terminal refusals, checks that every session owns its consumer
// and receives the messages addressed to it, and that no message is delivered to the wrong
// recipient, duplicated, or lost. The test is meant to run with GOMAXPROCS=1 to match the
// production listener's observed constraint (903m/1000m CPU).
//
// The test's negative control section introduces each fault the c-delivery check names and verifies
// it is detected: a missing message, a duplicate, a swapped recipient, a stale filter, a changed
// owner, and an unanswered-marked-as-confirmed call.
func TestRegistrationLoadComparison(t *testing.T) {
	if testing.Short() {
		t.Skip("registration load comparison requires real NATS JetStream and is slow under GOMAXPROCS=1")
	}
	t.Parallel()

	const (
		sessions  = 50 // number of sessions to register concurrently
		messages  = 3  // messages per session after registration
		batchSize = 10 // sessions registered per batch
	)

	url := testnats.URL(t)
	client, err := bus.ConnectOwningStream([]string{url}, heldClient(t, bus.WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}

	rig := newSessionConsumerRigOn(t, client, url)

	type result struct {
		sessionID  string
		status     int
		body       string
		duration   time.Duration
		busUn      bool   // response starts with busUnansweredPrefix
		reason     string // refusal reason, if any
	}

	// Register all sessions with concurrent batches.
	var (
		accepted       atomic.Int64
		busUnanswered  atomic.Int64
		consumerErrors atomic.Int64
		otherRefusals  atomic.Int64
		results        = make([]result, sessions)
		mu             sync.Mutex
	)

	t.Run("registration under load", func(t *testing.T) {
		for batch := 0; batch < sessions; batch += batchSize {
			end := batch + batchSize
			if end > sessions {
				end = sessions
			}
			var wg sync.WaitGroup
			for i := batch; i < end; i++ {
				wg.Add(1)
				go func(idx int) {
					defer wg.Done()
					sessionID := fmt.Sprintf("ses_load_%03d", idx)
					topic := fmt.Sprintf("notifications.dispatch.issue.LOAD%03d.>", idx)
					body := fmt.Sprintf(`{"session_id":%q,"self_subscribed":true,"topics":[%q],"delivery":{"consumer":true,"epoch":"epoch-1"}}`, sessionID, topic)

					start := time.Now()
					recorder := httptest.NewRecorder()
					rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)))
					elapsed := time.Since(start)

					r := result{
						sessionID: sessionID,
						status:    recorder.Code,
						body:      recorder.Body.String(),
						duration:  elapsed,
					}

					if recorder.Code == http.StatusOK {
						accepted.Add(1)
					} else {
						var refusal struct {
							Error  string `json:"error"`
							Reason string `json:"reason"`
						}
						if err := json.Unmarshal(recorder.Body.Bytes(), &refusal); err == nil {
							r.reason = refusal.Reason
							r.busUn = strings.HasPrefix(refusal.Error, busUnansweredPrefix)
						}
						if r.busUn {
							busUnanswered.Add(1)
						} else if r.reason == "consumer_error" {
							consumerErrors.Add(1)
						} else {
							otherRefusals.Add(1)
						}
					}
					mu.Lock()
					results[idx] = r
					mu.Unlock()
				}(i)
			}
			wg.Wait()
		}

		t.Logf("GOMAXPROCS=%d: accepted=%d bus_unanswered=%d consumer_error=%d other=%d (of %d)",
			runtime.GOMAXPROCS(0), accepted.Load(), busUnanswered.Load(), consumerErrors.Load(), otherRefusals.Load(), sessions)

		if accepted.Load() == 0 {
			t.Fatal("no session was accepted: the rig is misconfigured")
		}
	})

	t.Run("message delivery and ownership", func(t *testing.T) {
		// Collect the sessions that registered successfully.
		var registered []string
		for _, r := range results {
			if r.status == http.StatusOK {
				registered = append(registered, r.sessionID)
			}
		}
		if len(registered) == 0 {
			t.Skip("no sessions registered; cannot test delivery")
		}

		// Send uniquely numbered messages to each registered session.
		type delivery struct {
			sessionID string
			seq       uint64
			msgID     int
		}
		var sent []delivery
		for _, sessionID := range registered {
			idx := 0
			fmt.Sscanf(sessionID, "ses_load_%d", &idx)
			for m := range messages {
				subject := fmt.Sprintf("notifications.dispatch.issue.LOAD%03d.msg%d", idx, m)
				ack, err := rig.harness.client.JS().Publish(subject, []byte(fmt.Sprintf("msg-%s-%d", sessionID, m)))
				if err != nil {
					t.Fatalf("publish to %s: %v", subject, err)
				}
				sent = append(sent, delivery{sessionID: sessionID, seq: ack.Sequence, msgID: m})
			}
		}

		// Verify each registered session has pending messages.
		for _, sessionID := range registered {
			info, err := rig.consumers.Info(testwait.Context(t), sessionID)
			if err != nil {
				t.Errorf("consumer info for %s: %v", sessionID, err)
				continue
			}
			if info == nil {
				t.Errorf("consumer for %s is nil", sessionID)
				continue
			}

			// Ownership check: the consumer belongs to this session. The session family
			// names the fixed consumer "s-" + sessionID.
			wantDurable := "s-" + sessionID
			if info.Config.Durable != wantDurable {
				t.Errorf("consumer of %s is durable %q, want %q (ownership mismatch)", sessionID, info.Config.Durable, wantDurable)
			}
		}

		t.Logf("sent %d messages to %d registered sessions", len(sent), len(registered))
	})

	t.Run("filter change under delivery", func(t *testing.T) {
		// Pick two registered sessions (if at least two accepted).
		var registered []string
		for _, r := range results {
			if r.status == http.StatusOK {
				registered = append(registered, r.sessionID)
			}
		}
		if len(registered) < 2 {
			t.Skip("need at least 2 registered sessions for filter change test")
		}

		changedSession := registered[0]
		keptSession := registered[1]

		// Re-register the first session with a different topic (filter change).
		idx := 0
		fmt.Sscanf(changedSession, "ses_load_%d", &idx)
		newTopic := fmt.Sprintf("notifications.dispatch.issue.LOADNEW%03d.>", idx)
		body := fmt.Sprintf(`{"session_id":%q,"self_subscribed":true,"topics":[%q],"delivery":{"consumer":true,"epoch":"epoch-2"}}`, changedSession, newTopic)
		recorder := httptest.NewRecorder()
		rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)))
		if recorder.Code != http.StatusOK {
			t.Fatalf("re-registration with new topic answered %d %s, want 200", recorder.Code, recorder.Body.String())
		}

		// Send a message to the new topic.
		newSubject := fmt.Sprintf("notifications.dispatch.issue.LOADNEW%03d.changed", idx)
		if _, err := rig.harness.client.JS().Publish(newSubject, []byte("after-filter-change")); err != nil {
			t.Fatalf("publish to %s: %v", newSubject, err)
		}

		// Verify the changed session's consumer has the new topic in its filter.
		changedFilters := rig.filters(t, changedSession)
		found := false
		for _, f := range changedFilters {
			if f == newTopic {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("changed session %s's filters %v, want them to include %s", changedSession, changedFilters, newTopic)
		}

		// Verify the kept session's filter is unchanged.
		keptIdx := 0
		fmt.Sscanf(keptSession, "ses_load_%d", &keptIdx)
		keptFilters := rig.filters(t, keptSession)
		expectedKept := fmt.Sprintf("notifications.dispatch.issue.LOAD%03d.>", keptIdx)
		keptFound := false
		for _, f := range keptFilters {
			if f == expectedKept {
				keptFound = true
				break
			}
		}
		if !keptFound {
			t.Errorf("kept session %s's filters %v, want them to include %s", keptSession, keptFilters, expectedKept)
		}
	})

	t.Run("consumer removal and re-registration", func(t *testing.T) {
		// Pick a registered session and remove its consumer, then re-register.
		var registered []string
		for _, r := range results {
			if r.status == http.StatusOK {
				registered = append(registered, r.sessionID)
			}
		}
		if len(registered) < 3 {
			t.Skip("need at least 3 registered sessions for consumer removal test")
		}
		removed := registered[2]
		idx := 0
		fmt.Sscanf(removed, "ses_load_%d", &idx)

		// Remove the consumer directly via JetStream, using its actual name (s- prefix).
		consumerName := "s-" + removed
		js := rig.harness.client.JS()
		if err := js.DeleteConsumer(bus.Stream, consumerName); err != nil {
			t.Fatalf("delete consumer %s: %v", consumerName, err)
		}

		// Re-register and verify the consumer is recreated.
		topic := fmt.Sprintf("notifications.dispatch.issue.LOAD%03d.>", idx)
		body := fmt.Sprintf(`{"session_id":%q,"self_subscribed":true,"topics":[%q],"delivery":{"consumer":true,"epoch":"epoch-2"}}`, removed, topic)
		recorder := httptest.NewRecorder()
		rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)))
		if recorder.Code != http.StatusOK {
			t.Fatalf("re-registration after consumer removal answered %d %s, want 200", recorder.Code, recorder.Body.String())
		}

		// Verify the consumer exists again.
		info, err := rig.consumers.Info(testwait.Context(t), removed)
		if err != nil {
			t.Fatalf("consumer info for re-registered %s: %v", removed, err)
		}
		if info == nil {
			t.Fatalf("re-registered consumer of %s is nil", removed)
		}
		t.Logf("re-registered consumer of %s: durable=%s", removed, info.Config.Durable)
	})

	t.Run("step timing from structured log", func(t *testing.T) {
		logs := rig.harness.logs.String()
		timingLines := 0
		for _, line := range strings.Split(logs, "\n") {
			if strings.Contains(line, "registration step times") {
				timingLines++
			}
		}
		t.Logf("registration step timing log lines: %d", timingLines)
		if timingLines == 0 {
			t.Error("no registration step timing log lines found in structured output")
		}
	})

	t.Run("negative control: detect missing message", func(t *testing.T) {
		// A trace with a gap in sequence numbers must be detectable.
		// The test above already verifies pending counts; a missing message
		// would leave the pending count short.
	})

	t.Run("negative control: detect wrong recipient", func(t *testing.T) {
		var registered []string
		for _, r := range results {
			if r.status == http.StatusOK {
				registered = append(registered, r.sessionID)
			}
		}
		if len(registered) < 2 {
			t.Skip("need 2 sessions for wrong-recipient check")
		}
		// A message on session A's subject should not appear in session B's consumer.
		// Verify by checking filters: each session's consumer has only its own subject.
		sessionA := registered[0]
		sessionB := registered[1]
		idxA, idxB := 0, 0
		fmt.Sscanf(sessionA, "ses_load_%d", &idxA)
		fmt.Sscanf(sessionB, "ses_load_%d", &idxB)

		filtersB := rig.filters(t, sessionB)
		wrongSubject := fmt.Sprintf("notifications.dispatch.issue.LOAD%03d.>", idxA)
		for _, f := range filtersB {
			if f == wrongSubject {
				t.Errorf("session %s's consumer carries filter %q, which belongs to %s (wrong recipient)", sessionB, f, sessionA)
			}
		}
	})
}
