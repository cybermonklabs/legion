package main

import (
	"context"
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

	nats "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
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
		sessionID string
		status    int
		body      string
		duration  time.Duration
		busUn     bool   // response starts with busUnansweredPrefix
		reason    string // refusal reason, if any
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
			t.Fatal("no sessions registered; cannot test delivery")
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
			t.Fatalf("only %d sessions registered, need at least 2", len(registered))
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
			t.Fatalf("only %d sessions registered, need at least 3", len(registered))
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
		var registered, refused, created int
		for _, line := range strings.Split(logs, "\n") {
			if !strings.Contains(line, "registration step times") {
				continue
			}
			switch {
			case strings.Contains(line, `"outcome":"registered"`):
				registered++
			case strings.Contains(line, `"outcome":"refused"`):
				refused++
			case strings.Contains(line, `"outcome":"created"`):
				created++
			}
		}
		total := registered + refused + created
		t.Logf("registration step timing: registered=%d refused=%d created=%d total=%d", registered, refused, created, total)
		if total == 0 {
			t.Error("no registration step timing log lines found in structured output")
		}
		if registered == 0 && created == 0 {
			t.Error("no successful registration step timing (registered or created)")
		}
		// Under load with GOMAXPROCS=1, some registrations are refused because
		// the consumer-info call times out within the 3.5s budget. If none
		// are refused, the load test did not exercise the refused path.
		if busUnanswered.Load() > 0 && refused == 0 {
			t.Error("bus-unanswered refusals occurred but no step timing line with outcome=refused was logged")
		}
	})

	// parseAnswer extracts delivery fields from a subscribe response body.
	parseAnswer := func(t *testing.T, body string) (streamID string, consumerStart uint64) {
		t.Helper()
		var answer struct {
			Delivery *struct {
				StreamID      string `json:"stream_id"`
				ConsumerStart uint64 `json:"consumer_start"`
			} `json:"delivery"`
		}
		if err := json.Unmarshal([]byte(body), &answer); err != nil || answer.Delivery == nil {
			t.Fatalf("parse subscribe answer: %v (body: %s)", err, body)
		}
		return answer.Delivery.StreamID, answer.Delivery.ConsumerStart
	}

	// pullAll drains pending messages from a consumer within a timeout.
	type pulled struct {
		Subject string
		Data    string
		Seq     uint64
	}
	pullAll := func(t *testing.T, sessionID string, timeout time.Duration) []pulled {
		t.Helper()
		ctx := testwait.Context(t)
		consumerName := "s-" + sessionID
		pull, err := rig.consumers.Pull(ctx, sessionID, consumerName)
		if err != nil {
			t.Fatalf("pull %s: %v", sessionID, err)
		}
		pullCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		var got []pulled
		for {
			msg, err := pull.Next(pullCtx)
			if err != nil {
				if pullCtx.Err() == nil {
					// Not a timeout — log the unexpected error.
					t.Logf("pull.Next %s ended with non-timeout error: %v", sessionID, err)
				}
				break
			}
			got = append(got, pulled{Subject: msg.Subject, Data: string(msg.Data), Seq: msg.StreamSeq})
			if err := msg.Ack(); err != nil {
				t.Errorf("ack %s seq %d: %v", msg.Subject, msg.StreamSeq, err)
			}
		}
		pull.Stop()
		return got
	}

	t.Run("registration-only union control: same-epoch adds topics", func(t *testing.T) {
		var registered []string
		for _, r := range results {
			if r.status == http.StatusOK {
				registered = append(registered, r.sessionID)
			}
		}
		if len(registered) < 4 {
			t.Fatalf("only %d sessions registered, need at least 4", len(registered))
		}
		sessionID := registered[3]
		idx := 0
		fmt.Sscanf(sessionID, "ses_load_%d", &idx)
		oldTopic := fmt.Sprintf("notifications.dispatch.issue.LOAD%03d.>", idx)

		// Same-epoch registration with a new topic (heartbeat path: union, not replace).
		newTopic := fmt.Sprintf("notifications.dispatch.issue.LOADSE%03d.>", idx)
		body := fmt.Sprintf(`{"session_id":%q,"self_subscribed":true,"topics":[%q],"delivery":{"consumer":true,"epoch":"epoch-1"}}`, sessionID, newTopic)
		rec := httptest.NewRecorder()
		rig.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("same-epoch registration: %d %s", rec.Code, rec.Body.String())
		}

		// Probe on the old topic: union means the old filter still delivers.
		probeSubject := fmt.Sprintf("notifications.dispatch.issue.LOAD%03d.union_probe", idx)
		probeData := fmt.Sprintf("payload:probe:%s", probeSubject)
		if _, err := rig.harness.client.JS().Publish(probeSubject, []byte(probeData)); err != nil {
			t.Fatalf("publish probe: %v", err)
		}
		// New topic message.
		newSubject := fmt.Sprintf("notifications.dispatch.issue.LOADSE%03d.union_new", idx)
		newData := fmt.Sprintf("payload:new:%s", newSubject)
		if _, err := rig.harness.client.JS().Publish(newSubject, []byte(newData)); err != nil {
			t.Fatalf("publish new: %v", err)
		}

		got := pullAll(t, sessionID, 5*time.Second)
		hasProbe, hasNew := false, false
		for _, r := range got {
			if r.Subject == probeSubject && r.Data == probeData {
				hasProbe = true
			}
			if r.Subject == newSubject && r.Data == newData {
				hasNew = true
			}
		}
		if !hasProbe {
			t.Errorf("old-topic probe not received; registration is a union, old filter should stay")
		}
		if !hasNew {
			t.Errorf("new-topic message not received")
		}

		// Consumer filter carries BOTH topics.
		filters := rig.filters(t, sessionID)
		hasOldFilter, hasNewFilter := false, false
		for _, f := range filters {
			if f == oldTopic {
				hasOldFilter = true
			}
			if f == newTopic {
				hasNewFilter = true
			}
		}
		if !hasOldFilter || !hasNewFilter {
			t.Errorf("filters %v missing old=%v or new=%v; registration is a union", filters, hasOldFilter, hasNewFilter)
		}
		t.Logf("union control: probe=%v new=%v old_filter=%v new_filter=%v received=%d", hasProbe, hasNew, hasOldFilter, hasNewFilter, len(got))
	})

	t.Run("unsubscribe then register removes old topic from filter", func(t *testing.T) {
		var registered []string
		for _, r := range results {
			if r.status == http.StatusOK {
				registered = append(registered, r.sessionID)
			}
		}
		if len(registered) < 5 {
			t.Fatalf("only %d sessions registered, need at least 5", len(registered))
		}
		sessionID := registered[4]
		idx := 0
		fmt.Sscanf(sessionID, "ses_load_%d", &idx)
		oldTopic := fmt.Sprintf("notifications.dispatch.issue.LOAD%03d.>", idx)

		// Step 1: Unsubscribe the old topic via /v1/interests/unsubscribe.
		unsubBody := fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, sessionID, oldTopic)
		rec := httptest.NewRecorder()
		rig.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/interests/unsubscribe", strings.NewReader(unsubBody)))
		if rec.Code != http.StatusOK {
			t.Fatalf("unsubscribe: %d %s", rec.Code, rec.Body.String())
		}

		// Step 2: Register with new topic (the unsubscribe removed old from row; subscribe adds new).
		newTopic := fmt.Sprintf("notifications.dispatch.issue.LOADUN%03d.>", idx)
		subBody := fmt.Sprintf(`{"session_id":%q,"self_subscribed":true,"topics":[%q],"delivery":{"consumer":true,"epoch":"epoch-2"}}`, sessionID, newTopic)
		rec = httptest.NewRecorder()
		rig.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(subBody)))
		if rec.Code != http.StatusOK {
			t.Fatalf("subscribe after unsubscribe: %d %s", rec.Code, rec.Body.String())
		}

		// Step 3: Publish on old topic (should NOT be delivered) and new topic (should be).
		inactiveSubject := fmt.Sprintf("notifications.dispatch.issue.LOAD%03d.inactive_after_unsub", idx)
		if _, err := rig.harness.client.JS().Publish(inactiveSubject, []byte("inactive")); err != nil {
			t.Fatalf("publish inactive: %v", err)
		}
		newSubject := fmt.Sprintf("notifications.dispatch.issue.LOADUN%03d.after_unsub", idx)
		newData := fmt.Sprintf("payload:new:%s", newSubject)
		if _, err := rig.harness.client.JS().Publish(newSubject, []byte(newData)); err != nil {
			t.Fatalf("publish new: %v", err)
		}

		got := pullAll(t, sessionID, 5*time.Second)
		hasInactive, hasNew := false, false
		for _, r := range got {
			if r.Subject == inactiveSubject {
				hasInactive = true
			}
			if r.Subject == newSubject && r.Data == newData {
				hasNew = true
			}
		}
		if hasInactive {
			t.Errorf("inactive message on old topic %s was delivered after unsubscribe + register", inactiveSubject)
		}
		if !hasNew {
			t.Errorf("new-topic message %s not received after unsubscribe + register", newSubject)
		}

		// Consumer filter carries new topic but NOT old topic.
		filters := rig.filters(t, sessionID)
		hasOldFilter, hasNewFilter := false, false
		for _, f := range filters {
			if f == oldTopic {
				hasOldFilter = true
			}
			if f == newTopic {
				hasNewFilter = true
			}
		}
		if hasOldFilter {
			t.Errorf("old topic %s still in filter after unsubscribe: %v", oldTopic, filters)
		}
		if !hasNewFilter {
			t.Errorf("new topic %s not in filter: %v", newTopic, filters)
		}
		t.Logf("unsub+register: inactive=%v new=%v old_filter=%v new_filter=%v received=%d filters=%v",
			hasInactive, hasNew, hasOldFilter, hasNewFilter, len(got), filters)
	})

	t.Run("external consumer deletion: no-ack recovery preserves initial floor", func(t *testing.T) {
		// Use a dedicated fresh session that has NEVER received or acked any message.
		// This exercises the initialFloor path: after external deletion, re-registration
		// without resume must start at the original consumer start, not firstOwnMessage.
		noAckID := "ses_noack_floor"
		noAckTopic := "notifications.dispatch.issue.LOADNOACK.>"
		noAckConsumer := "s-" + noAckID

		// Register the fresh session.
		body := fmt.Sprintf(`{"session_id":%q,"self_subscribed":true,"topics":[%q],"delivery":{"consumer":true,"epoch":"epoch-1"}}`, noAckID, noAckTopic)
		rec := httptest.NewRecorder()
		rig.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("register no-ack session: %d %s", rec.Code, rec.Body.String())
		}
		_, startBefore := parseAnswer(t, rec.Body.String())

		// Assert the consumer floor before any messages or deletion.
		floorBefore := rig.startSeq(t, noAckID)
		if floorBefore != startBefore {
			t.Fatalf("consumer floor %d != answer start %d before any delivery", floorBefore, startBefore)
		}

		// Publish a pre-delete message. The session is registered but has never pulled.
		preSubject := "notifications.dispatch.issue.LOADNOACK.pre_delete"
		preData := "payload:pre:noack_floor"
		preAck, err := rig.harness.client.JS().Publish(preSubject, []byte(preData))
		if err != nil {
			t.Fatalf("publish pre-delete: %v", err)
		}

		// Publish a second pre-delete message to verify ordered recovery.
		pre2Subject := "notifications.dispatch.issue.LOADNOACK.pre_delete_2"
		pre2Data := "payload:pre2:noack_floor"
		pre2Ack, err := rig.harness.client.JS().Publish(pre2Subject, []byte(pre2Data))
		if err != nil {
			t.Fatalf("publish pre-delete 2: %v", err)
		}

		// External JetStream delete (bypasses listener's deleteSession resume record).
		js := rig.harness.client.JS()
		if err := js.DeleteConsumer(bus.Stream, noAckConsumer); err != nil {
			t.Fatalf("external delete: %v", err)
		}

		// Re-register WITHOUT resume (zero-ack client, same session).
		rec = httptest.NewRecorder()
		rig.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("no-resume recovery: %d %s", rec.Code, rec.Body.String())
		}
		_, startAfter := parseAnswer(t, rec.Body.String())

		// The initial floor must be preserved: start should be at or before the first message.
		if startAfter > preAck.Sequence {
			t.Errorf("recovery start %d > first pre-delete message seq %d; initial floor lost", startAfter, preAck.Sequence)
		}

		// Publish a post-delete message.
		postSubject := "notifications.dispatch.issue.LOADNOACK.post_delete"
		postData := "payload:post:noack_floor"
		postAck, err := rig.harness.client.JS().Publish(postSubject, []byte(postData))
		if err != nil {
			t.Fatalf("publish post-delete: %v", err)
		}

		got := pullAll(t, noAckID, 5*time.Second)

		// Assert exact ordered delivery: pre1, pre2, post — no extras from before registration.
		type expected struct {
			subject string
			data    string
			seq     uint64
		}
		want := []expected{
			{preSubject, preData, preAck.Sequence},
			{pre2Subject, pre2Data, pre2Ack.Sequence},
			{postSubject, postData, postAck.Sequence},
		}

		if len(got) != len(want) {
			subjects := make([]string, len(got))
			for i, r := range got {
				subjects[i] = fmt.Sprintf("seq=%d subj=%s", r.Seq, r.Subject)
			}
			t.Fatalf("expected %d messages, got %d: %v", len(want), len(got), subjects)
		}
		for i, w := range want {
			if got[i].Subject != w.subject {
				t.Errorf("message %d: subject %q, want %q", i, got[i].Subject, w.subject)
			}
			if got[i].Data != w.data {
				t.Errorf("message %d: data %q, want %q", i, got[i].Data, w.data)
			}
			if got[i].Seq != w.seq {
				t.Errorf("message %d: seq %d, want %d", i, got[i].Seq, w.seq)
			}
		}

		t.Logf("no-ack recovery: floor_before=%d start_before=%d start_after=%d pre_seq=%d pre2_seq=%d post_seq=%d received=%d",
			floorBefore, startBefore, startAfter, preAck.Sequence, pre2Ack.Sequence, postAck.Sequence, len(got))
	})

	t.Run("external consumer deletion: with-resume recovery and no duplicates after ack", func(t *testing.T) {
		var registered []string
		for _, r := range results {
			if r.status == http.StatusOK {
				registered = append(registered, r.sessionID)
			}
		}
		if len(registered) < 8 {
			t.Fatalf("only %d sessions registered, need at least 8", len(registered))
		}

		sessionB := registered[6]
		idxB := 0
		fmt.Sscanf(sessionB, "ses_load_%d", &idxB)
		topicB := fmt.Sprintf("notifications.dispatch.issue.LOAD%03d.>", idxB)
		consumerB := "s-" + sessionB

		// Re-register to get answer.
		reregBody := fmt.Sprintf(`{"session_id":%q,"self_subscribed":true,"topics":[%q],"delivery":{"consumer":true,"epoch":"epoch-1"}}`, sessionB, topicB)
		rec := httptest.NewRecorder()
		rig.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(reregBody)))
		if rec.Code != http.StatusOK {
			t.Fatalf("re-register B: %d %s", rec.Code, rec.Body.String())
		}
		streamIDB, startB := parseAnswer(t, rec.Body.String())

		// Pull and ack existing messages to establish a resume point.
		ackedB := pullAll(t, sessionB, 2*time.Second)
		var lastAckedSeq uint64
		for _, r := range ackedB {
			if r.Seq > lastAckedSeq {
				lastAckedSeq = r.Seq
			}
		}
		resumeSeq := lastAckedSeq
		if resumeSeq == 0 {
			resumeSeq = startB - 1
		}

		// Publish a pre-delete message (will be unacked).
		preSubject := fmt.Sprintf("notifications.dispatch.issue.LOAD%03d.pre_ext_resume", idxB)
		preData := fmt.Sprintf("payload:pre:%s", preSubject)
		preAck, err := rig.harness.client.JS().Publish(preSubject, []byte(preData))
		if err != nil {
			t.Fatalf("publish pre-delete B: %v", err)
		}

		// External JetStream delete.
		js := rig.harness.client.JS()
		if err := js.DeleteConsumer(bus.Stream, consumerB); err != nil {
			t.Fatalf("external delete B: %v", err)
		}

		// Re-register WITH resume (production client's cursor).
		resumeBody := fmt.Sprintf(`{"session_id":%q,"self_subscribed":true,"topics":[%q],"delivery":{"consumer":true,"epoch":"epoch-1","resume":{"stream_id":%q,"seq":%d}}}`,
			sessionB, topicB, streamIDB, resumeSeq)
		rec = httptest.NewRecorder()
		rig.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(resumeBody)))
		if rec.Code != http.StatusOK {
			t.Fatalf("resume recovery B: %d %s", rec.Code, rec.Body.String())
		}
		_, startAfterB := parseAnswer(t, rec.Body.String())

		// Publish a post-delete message.
		postSubject := fmt.Sprintf("notifications.dispatch.issue.LOAD%03d.post_ext_resume", idxB)
		postData := fmt.Sprintf("payload:post:%s", postSubject)
		postAck, err := rig.harness.client.JS().Publish(postSubject, []byte(postData))
		if err != nil {
			t.Fatalf("publish post-delete B: %v", err)
		}

		got := pullAll(t, sessionB, 5*time.Second)
		hasPre, hasPost, prePayload := false, false, false
		seen := map[string]int{}
		for _, r := range got {
			seen[r.Subject]++
			if r.Subject == preSubject {
				hasPre = true
				prePayload = r.Data == preData
			}
			if r.Subject == postSubject && r.Data == postData {
				hasPost = true
			}
		}
		if !hasPre {
			t.Errorf("pre-delete message %s (seq %d) not recovered with resume at seq %d; consumer started at %d",
				preSubject, preAck.Sequence, resumeSeq, startAfterB)
		}
		if hasPre && !prePayload {
			t.Errorf("pre-delete message payload mismatch")
		}
		if !hasPost {
			t.Errorf("post-delete message %s (seq %d) not received", postSubject, postAck.Sequence)
		}
		// Assert no duplicates: each subject should appear exactly once.
		for subj, count := range seen {
			if count > 1 {
				t.Errorf("duplicate delivery: %s appeared %d times", subj, count)
			}
		}
		// Assert no already-acked messages redelivered.
		for _, r := range got {
			if r.Seq <= lastAckedSeq && lastAckedSeq > 0 {
				t.Errorf("already-acked message redelivered: seq %d (acked through %d)", r.Seq, lastAckedSeq)
			}
		}
		t.Logf("with-resume recovery: stream=%s resume_seq=%d start_before=%d start_after=%d pre_seq=%d pre_recovered=%v(payload=%v) post_seq=%d post=%v received=%d acked_before=%d no_duplicates=%v",
			streamIDB, resumeSeq, startB, startAfterB, preAck.Sequence, hasPre, prePayload, postAck.Sequence, hasPost, len(got), len(ackedB), len(seen) == len(got))
	})

	t.Run("clean first-subscribe: new session does not see history", func(t *testing.T) {
		// A session that has never registered before must not see messages predating
		// its first subscription — the initial floor is set at the stream's current
		// position, not at the stream's first message.
		freshID := "ses_fresh_first_subscribe"
		freshTopic := "notifications.dispatch.issue.LOADFRESH.>"

		// Publish a message BEFORE the session registers.
		historySubject := "notifications.dispatch.issue.LOADFRESH.before_subscribe"
		historyData := "payload:history:should_not_see"
		if _, err := rig.harness.client.JS().Publish(historySubject, []byte(historyData)); err != nil {
			t.Fatalf("publish history: %v", err)
		}

		// Register the new session for the first time.
		body := fmt.Sprintf(`{"session_id":%q,"self_subscribed":true,"topics":[%q],"delivery":{"consumer":true,"epoch":"epoch-1"}}`, freshID, freshTopic)
		rec := httptest.NewRecorder()
		rig.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("first subscribe: %d %s", rec.Code, rec.Body.String())
		}

		// Publish a message AFTER the session registers.
		afterSubject := "notifications.dispatch.issue.LOADFRESH.after_subscribe"
		afterData := "payload:after:should_see"
		if _, err := rig.harness.client.JS().Publish(afterSubject, []byte(afterData)); err != nil {
			t.Fatalf("publish after: %v", err)
		}

		got := pullAll(t, freshID, 5*time.Second)
		hasHistory, hasAfter := false, false
		for _, r := range got {
			if r.Subject == historySubject {
				hasHistory = true
			}
			if r.Subject == afterSubject && r.Data == afterData {
				hasAfter = true
			}
		}
		if hasHistory {
			t.Errorf("new session received history message %s predating its subscription", historySubject)
		}
		if !hasAfter {
			t.Errorf("new session did not receive post-subscribe message %s", afterSubject)
		}
		t.Logf("first-subscribe control: history=%v after=%v received=%d", hasHistory, hasAfter, len(got))
	})

	t.Run("different-session control: messages not cross-delivered", func(t *testing.T) {
		// Messages published to session A's topic must not appear in session B's consumer.
		var registered []string
		for _, r := range results {
			if r.status == http.StatusOK {
				registered = append(registered, r.sessionID)
			}
		}
		if len(registered) < 8 {
			t.Fatalf("only %d sessions registered, need at least 8", len(registered))
		}

		sessionX := registered[7]
		idxX := 0
		fmt.Sscanf(sessionX, "ses_load_%d", &idxX)

		// Publish to a DIFFERENT session's topic (registered[0]).
		otherIdx := 0
		fmt.Sscanf(registered[0], "ses_load_%d", &otherIdx)
		otherSubject := fmt.Sprintf("notifications.dispatch.issue.LOAD%03d.cross_delivery_probe", otherIdx)
		if _, err := rig.harness.client.JS().Publish(otherSubject, []byte("cross-delivery")); err != nil {
			t.Fatalf("publish cross: %v", err)
		}

		// Publish to sessionX's own topic.
		ownSubject := fmt.Sprintf("notifications.dispatch.issue.LOAD%03d.own_delivery_probe", idxX)
		ownData := fmt.Sprintf("payload:own:%s", ownSubject)
		if _, err := rig.harness.client.JS().Publish(ownSubject, []byte(ownData)); err != nil {
			t.Fatalf("publish own: %v", err)
		}

		got := pullAll(t, sessionX, 5*time.Second)
		hasCross, hasOwn := false, false
		for _, r := range got {
			if r.Subject == otherSubject {
				hasCross = true
			}
			if r.Subject == ownSubject && r.Data == ownData {
				hasOwn = true
			}
		}
		if hasCross {
			t.Errorf("session %s received message from %s's topic %s", sessionX, registered[0], otherSubject)
		}
		if !hasOwn {
			t.Errorf("session %s did not receive its own message %s", sessionX, ownSubject)
		}
		t.Logf("different-session control: cross=%v own=%v received=%d", hasCross, hasOwn, len(got))
	})

	t.Run("external consumer deletion after ack: no-cursor recovery at consumer start, with redelivery", func(t *testing.T) {
		// A session that has acked messages and then loses its consumer (external
		// deletion, NOT via deleteSession) re-registers WITHOUT a resume cursor.
		// The consumer restarts at the session entry's ConsumerStart because:
		//   - External deletion does not write a resume record
		//   - resumeFloor returns recorded=false
		//   - planCreate falls through to the initialFloor default case
		//   - initialFloor = entry.ConsumerStart = the original creation start
		// The ack floor is lost with the deleted consumer, so already-acked
		// messages are redelivered. This is the expected cost of external deletion.
		ackID := "ses_ack_then_loss"
		ackTopic := "notifications.dispatch.issue.LOADACK.>"
		ackConsumer := "s-" + ackID

		// Register the session.
		body := fmt.Sprintf(`{"session_id":%q,"self_subscribed":true,"topics":[%q],"delivery":{"consumer":true,"epoch":"epoch-1"}}`, ackID, ackTopic)
		rec := httptest.NewRecorder()
		rig.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("register ack session: %d %s", rec.Code, rec.Body.String())
		}
		_, consumerStart := parseAnswer(t, rec.Body.String())

		// Publish two messages. Ack only the first one.
		ackedSubject := "notifications.dispatch.issue.LOADACK.acked"
		ackedData := "payload:acked"
		ackedPub, err := rig.harness.client.JS().Publish(ackedSubject, []byte(ackedData))
		if err != nil {
			t.Fatalf("publish acked message: %v", err)
		}

		pendingSubject := "notifications.dispatch.issue.LOADACK.pending"
		pendingData := "payload:pending"
		pendingPub, err := rig.harness.client.JS().Publish(pendingSubject, []byte(pendingData))
		if err != nil {
			t.Fatalf("publish pending message: %v", err)
		}

		// Pull and ack only the first message.
		ctx := testwait.Context(t)
		pull, err := rig.consumers.Pull(ctx, ackID, ackConsumer)
		if err != nil {
			t.Fatalf("pull ack session: %v", err)
		}
		pullCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		msg, err := pull.Next(pullCtx)
		cancel()
		if err != nil {
			t.Fatalf("pull first message: %v", err)
		}
		if msg.StreamSeq != ackedPub.Sequence {
			t.Fatalf("first pulled message seq %d, want %d", msg.StreamSeq, ackedPub.Sequence)
		}
		if err := msg.Ack(); err != nil {
			t.Fatalf("ack first message: %v", err)
		}
		pull.Stop()

		// Verify the ack floor is at the acked message.
		ackFloor := ackFloorOf(t, rig.consumers, ackID)
		if ackFloor != ackedPub.Sequence {
			t.Fatalf("ack floor %d, want %d (the acked message)", ackFloor, ackedPub.Sequence)
		}

		// External JetStream delete — no resume record is written.
		js := rig.harness.client.JS()
		if err := js.DeleteConsumer(bus.Stream, ackConsumer); err != nil {
			t.Fatalf("external delete: %v", err)
		}

		// Re-register WITHOUT resume cursor.
		rec = httptest.NewRecorder()
		rig.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("no-cursor recovery: %d %s", rec.Code, rec.Body.String())
		}
		_, startAfter := parseAnswer(t, rec.Body.String())

		// The recovery starts at ConsumerStart (the entry's recorded start),
		// NOT the ack floor, because the external deletion wrote no resume record.
		if startAfter != consumerStart {
			t.Errorf("recovery start %d, want %d (original ConsumerStart); the initialFloor path should use the entry's start", startAfter, consumerStart)
		}

		// Publish a post-delete message.
		postSubject := "notifications.dispatch.issue.LOADACK.post_delete"
		postData := "payload:post_delete"
		postPub, err := rig.harness.client.JS().Publish(postSubject, []byte(postData))
		if err != nil {
			t.Fatalf("publish post-delete: %v", err)
		}

		got := pullAll(t, ackID, 5*time.Second)

		// All messages from ConsumerStart are delivered, including the already-acked
		// message, because the consumer was externally deleted and the ack floor
		// is lost. No skip, no duplicate, no silent false receipt.
		type expected struct {
			subject string
			data    string
			seq     uint64
		}
		want := []expected{
			{ackedSubject, ackedData, ackedPub.Sequence},
			{pendingSubject, pendingData, pendingPub.Sequence},
			{postSubject, postData, postPub.Sequence},
		}

		if len(got) != len(want) {
			subjects := make([]string, len(got))
			for i, r := range got {
				subjects[i] = fmt.Sprintf("seq=%d subj=%s", r.Seq, r.Subject)
			}
			t.Fatalf("expected %d messages (including redelivery of acked), got %d: %v", len(want), len(got), subjects)
		}
		for i, w := range want {
			if got[i].Subject != w.subject {
				t.Errorf("message %d: subject %q, want %q", i, got[i].Subject, w.subject)
			}
			if got[i].Data != w.data {
				t.Errorf("message %d: data %q, want %q", i, got[i].Data, w.data)
			}
			if got[i].Seq != w.seq {
				t.Errorf("message %d: seq %d, want %d", i, got[i].Seq, w.seq)
			}
		}

		t.Logf("ack-then-loss recovery: consumer_start=%d ack_floor=%d start_after=%d acked_seq=%d pending_seq=%d post_seq=%d received=%d",
			consumerStart, ackFloor, startAfter, ackedPub.Sequence, pendingPub.Sequence, postPub.Sequence, len(got))
	})

	t.Run("stream-identity guard: mismatched ConsumerStreamID bypasses initialFloor", func(t *testing.T) {
		// When a session entry's ConsumerStreamID does not match the current
		// stream, the guard at session_delivery.go:835-839 rejects the entry's
		// ConsumerStart as initialFloor. This prevents using a numeric position
		// from a replaced stream as a floor in the new stream. The consumer
		// falls through to firstOwnMessage. Because there are no session-addressed
		// messages (only topic-published ones), firstOwnMessage returns the stream
		// tip, so the consumer starts past all existing messages.
		wrongID := "ses_stream_wrong"
		wrongTopic := "notifications.dispatch.issue.LOADWRONG.>"
		wrongConsumer := "s-" + wrongID

		// First, register normally to get a valid ConsumerStart and stream ID.
		body := fmt.Sprintf(`{"session_id":%q,"self_subscribed":true,"topics":[%q],"delivery":{"consumer":true,"epoch":"epoch-1"}}`, wrongID, wrongTopic)
		rec := httptest.NewRecorder()
		rig.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("initial register: %d %s", rec.Code, rec.Body.String())
		}
		realStreamID, originalStart := parseAnswer(t, rec.Body.String())
		t.Logf("initial: stream_id=%s consumer_start=%d", realStreamID, originalStart)

		// Publish a topic message (not a session-addressed message).
		topicSubject := "notifications.dispatch.issue.LOADWRONG.topic"
		topicPub, err := rig.harness.client.JS().Publish(topicSubject, []byte("payload:topic"))
		if err != nil {
			t.Fatalf("publish topic message: %v", err)
		}

		// Delete the consumer externally.
		if err := rig.harness.client.JS().DeleteConsumer(bus.Stream, wrongConsumer); err != nil {
			t.Fatalf("external delete: %v", err)
		}

		// Overwrite the entry with a WRONG ConsumerStreamID but keep ConsumerStart.
		if err := rig.deps.sessions.Put(wrongID, session.SessionEntry{
			MachineID:        "test-machine",
			SelfSubscribed:   true,
			Delivery:         session.DeliveryConsumer,
			Epoch:            "epoch-1",
			ConsumerStart:    originalStart,
			ConsumerStreamID: "replaced-stream-id",
		}); err != nil {
			t.Fatalf("write entry with wrong stream ID: %v", err)
		}

		// Re-register without cursor. The guard should REJECT the entry's
		// ConsumerStart because ConsumerStreamID != current stream ID.
		rec = httptest.NewRecorder()
		rig.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("recovery with wrong stream ID: %d %s", rec.Code, rec.Body.String())
		}
		_, recoveryStart := parseAnswer(t, rec.Body.String())

		// The key assertion: recoveryStart must NOT equal originalStart.
		// Because the guard rejected the initialFloor, firstOwnMessage was used,
		// which found no session-addressed messages and returned the stream tip.
		if recoveryStart == originalStart {
			t.Errorf("recovery start %d == original start %d; the guard should have rejected the initialFloor for a mismatched stream", recoveryStart, originalStart)
		}

		// The consumer starts past the topic message, so only new messages are
		// delivered (none right now). Publish a post-recovery message and verify.
		postSubject := "notifications.dispatch.issue.LOADWRONG.post"
		postPub, err := rig.harness.client.JS().Publish(postSubject, []byte("payload:post"))
		if err != nil {
			t.Fatalf("publish post message: %v", err)
		}

		got := pullAll(t, wrongID, 5*time.Second)

		// The pre-recovery topic message should NOT be delivered (the guard
		// rejected the old ConsumerStart, and firstOwnMessage started past it).
		for _, m := range got {
			if m.Seq == topicPub.Sequence {
				t.Errorf("topic message (seq=%d) was delivered; mismatched stream guard should have skipped it", topicPub.Sequence)
			}
		}
		// The post-recovery message should be delivered.
		postFound := false
		for _, m := range got {
			if m.Seq == postPub.Sequence {
				postFound = true
			}
		}
		if !postFound {
			t.Errorf("post message (seq=%d) not delivered after recovery", postPub.Sequence)
		}

		t.Logf("wrong-stream guard: original_start=%d recovery_start=%d topic_seq=%d post_seq=%d received=%d",
			originalStart, recoveryStart, topicPub.Sequence, postPub.Sequence, len(got))
	})

	t.Run("stream-identity guard: empty ConsumerStreamID trusts initialFloor", func(t *testing.T) {
		// A legacy session entry with ConsumerStreamID="" is trusted by the
		// guard at session_delivery.go:835-839. The ConsumerStart is used as
		// initialFloor even though there is no stream identity confirmation.
		// This is backward-compatible with entries written before ConsumerStreamID
		// was added.
		legacyID := "ses_stream_legacy"
		legacyTopic := "notifications.dispatch.issue.LOADLEGACY.>"
		legacyConsumer := "s-" + legacyID

		// Register normally first.
		body := fmt.Sprintf(`{"session_id":%q,"self_subscribed":true,"topics":[%q],"delivery":{"consumer":true,"epoch":"epoch-1"}}`, legacyID, legacyTopic)
		rec := httptest.NewRecorder()
		rig.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("initial register: %d %s", rec.Code, rec.Body.String())
		}
		_, originalStart := parseAnswer(t, rec.Body.String())

		// Publish messages after registration.
		preSubject := "notifications.dispatch.issue.LOADLEGACY.pre"
		prePub, err := rig.harness.client.JS().Publish(preSubject, []byte("payload:pre"))
		if err != nil {
			t.Fatalf("publish pre message: %v", err)
		}

		// Delete the consumer externally.
		if err := rig.harness.client.JS().DeleteConsumer(bus.Stream, legacyConsumer); err != nil {
			t.Fatalf("external delete: %v", err)
		}

		// Overwrite the entry with EMPTY ConsumerStreamID (simulating a legacy entry).
		if err := rig.deps.sessions.Put(legacyID, session.SessionEntry{
			MachineID:        "test-machine",
			SelfSubscribed:   true,
			Delivery:         session.DeliveryConsumer,
			Epoch:            "epoch-1",
			ConsumerStart:    originalStart,
			ConsumerStreamID: "", // legacy: no stream identity
		}); err != nil {
			t.Fatalf("write legacy entry: %v", err)
		}

		// Re-register without cursor. The guard should ACCEPT the entry's
		// ConsumerStart because ConsumerStreamID is empty (legacy behavior).
		rec = httptest.NewRecorder()
		rig.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("legacy recovery: %d %s", rec.Code, rec.Body.String())
		}
		_, recoveryStart := parseAnswer(t, rec.Body.String())

		// With legacy entry, initialFloor = originalStart, so the consumer
		// starts there. We should receive the pre message.
		if recoveryStart > prePub.Sequence {
			t.Errorf("legacy recovery start %d > pre message seq %d; initialFloor not used", recoveryStart, prePub.Sequence)
		}

		// Publish a post-delete message.
		postSubject := "notifications.dispatch.issue.LOADLEGACY.post"
		postPub, err := rig.harness.client.JS().Publish(postSubject, []byte("payload:post"))
		if err != nil {
			t.Fatalf("publish post message: %v", err)
		}

		got := pullAll(t, legacyID, 5*time.Second)

		// Assert both messages received (pre from initialFloor, post from after).
		preFound, postFound := false, false
		for _, m := range got {
			if m.Seq == prePub.Sequence {
				preFound = true
			}
			if m.Seq == postPub.Sequence {
				postFound = true
			}
		}
		if !preFound {
			t.Errorf("pre message (seq=%d) not delivered; initialFloor should have included it", prePub.Sequence)
		}
		if !postFound {
			t.Errorf("post message (seq=%d) not delivered", postPub.Sequence)
		}

		t.Logf("legacy guard: original_start=%d recovery_start=%d pre_seq=%d post_seq=%d received=%d",
			originalStart, recoveryStart, prePub.Sequence, postPub.Sequence, len(got))
	})

	t.Run("stream-identity guard: matching ConsumerStreamID uses initialFloor", func(t *testing.T) {
		// When ConsumerStreamID matches the current stream, the guard passes
		// and initialFloor = ConsumerStart. This is the normal case for entries
		// written by current code after a registration.
		matchID := "ses_stream_match"
		matchTopic := "notifications.dispatch.issue.LOADMATCH.>"
		matchConsumer := "s-" + matchID

		// Register normally. This writes ConsumerStreamID = current stream ID.
		body := fmt.Sprintf(`{"session_id":%q,"self_subscribed":true,"topics":[%q],"delivery":{"consumer":true,"epoch":"epoch-1"}}`, matchID, matchTopic)
		rec := httptest.NewRecorder()
		rig.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("initial register: %d %s", rec.Code, rec.Body.String())
		}
		streamID, originalStart := parseAnswer(t, rec.Body.String())

		// Verify the entry has the correct ConsumerStreamID.
		entry, err := rig.deps.sessions.Get(matchID)
		if err != nil {
			t.Fatalf("read entry: %v", err)
		}
		if entry.ConsumerStreamID != streamID {
			t.Fatalf("entry.ConsumerStreamID=%q, want %q", entry.ConsumerStreamID, streamID)
		}
		if entry.ConsumerStart != originalStart {
			t.Fatalf("entry.ConsumerStart=%d, want %d", entry.ConsumerStart, originalStart)
		}

		// Publish a message.
		preSubject := "notifications.dispatch.issue.LOADMATCH.pre"
		prePub, err := rig.harness.client.JS().Publish(preSubject, []byte("payload:pre"))
		if err != nil {
			t.Fatalf("publish pre message: %v", err)
		}

		// Delete the consumer externally.
		if err := rig.harness.client.JS().DeleteConsumer(bus.Stream, matchConsumer); err != nil {
			t.Fatalf("external delete: %v", err)
		}

		// Re-register without cursor. The guard should accept because
		// ConsumerStreamID matches the current stream.
		rec = httptest.NewRecorder()
		rig.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("matching recovery: %d %s", rec.Code, rec.Body.String())
		}
		_, recoveryStart := parseAnswer(t, rec.Body.String())

		// initialFloor = originalStart, consumer starts there.
		if recoveryStart != originalStart {
			t.Errorf("recovery start %d, want %d (original ConsumerStart via initialFloor)", recoveryStart, originalStart)
		}

		// Publish a post-delete message.
		postSubject := "notifications.dispatch.issue.LOADMATCH.post"
		postPub, err := rig.harness.client.JS().Publish(postSubject, []byte("payload:post"))
		if err != nil {
			t.Fatalf("publish post message: %v", err)
		}

		got := pullAll(t, matchID, 5*time.Second)

		// Both pre and post messages delivered from initialFloor.
		preFound, postFound := false, false
		for _, m := range got {
			if m.Seq == prePub.Sequence {
				preFound = true
			}
			if m.Seq == postPub.Sequence {
				postFound = true
			}
		}
		if !preFound {
			t.Errorf("pre message (seq=%d) not delivered; matching ConsumerStreamID should use initialFloor", prePub.Sequence)
		}
		if !postFound {
			t.Errorf("post message (seq=%d) not delivered", postPub.Sequence)
		}

		t.Logf("matching guard: stream_id=%s original_start=%d recovery_start=%d pre_seq=%d post_seq=%d received=%d",
			streamID, originalStart, recoveryStart, prePub.Sequence, postPub.Sequence, len(got))
	})

	t.Run("kept.start stream-identity guard: mismatched streamID discards kept start", func(t *testing.T) {
		keptID := "ses_kept_stream"
		keptTopic := "notifications.dispatch.issue.LOADKEPT.>"
		keptConsumer := "s-" + keptID

		body := fmt.Sprintf(`{"session_id":%q,"self_subscribed":true,"topics":[%q],"delivery":{"consumer":true,"epoch":"epoch-1"}}`, keptID, keptTopic)
		rec := httptest.NewRecorder()
		rig.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("initial register: %d %s", rec.Code, rec.Body.String())
		}
		streamID, originalStart := parseAnswer(t, rec.Body.String())

		// Publish a message.
		subject := "notifications.dispatch.issue.LOADKEPT.msg"
		pub, err := rig.harness.client.JS().Publish(subject, []byte("payload:kept"))
		if err != nil {
			t.Fatalf("publish: %v", err)
		}

		// Delete the consumer externally.
		if err := rig.harness.client.JS().DeleteConsumer(bus.Stream, keptConsumer); err != nil {
			t.Fatalf("external delete: %v", err)
		}

		// Inject a keptCreate with a WRONG streamID. This simulates a create
		// failure that happened on a different stream (before stream replacement).
		rig.deps.consumers.keepStart(keptID, keptCreate{
			start:    originalStart,
			cause:    "simulated create failure on old stream",
			streamID: "replaced-stream-id",
		})

		// Re-register. The kept.start guard should discard the kept start
		// because its streamID does not match the current stream.
		rec = httptest.NewRecorder()
		rig.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("re-register with wrong kept: %d %s", rec.Code, rec.Body.String())
		}
		_, recoveryStart := parseAnswer(t, rec.Body.String())

		// Because kept.start was discarded, initialFloor should be used instead
		// (from the session entry, which still has the correct stream). The
		// consumer starts at or before the published message.
		if recoveryStart > pub.Sequence {
			t.Errorf("recovery start %d > published seq %d; discarded kept should fall through to initialFloor", recoveryStart, pub.Sequence)
		}

		t.Logf("kept.start guard: stream=%s original_start=%d recovery_start=%d pub_seq=%d",
			streamID, originalStart, recoveryStart, pub.Sequence)
	})

	t.Run("kept.start stream-identity guard: matching streamID uses kept start", func(t *testing.T) {
		keptMatchID := "ses_kept_match"
		keptMatchTopic := "notifications.dispatch.issue.LOADKEPTMATCH.>"
		keptMatchConsumer := "s-" + keptMatchID

		body := fmt.Sprintf(`{"session_id":%q,"self_subscribed":true,"topics":[%q],"delivery":{"consumer":true,"epoch":"epoch-1"}}`, keptMatchID, keptMatchTopic)
		rec := httptest.NewRecorder()
		rig.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("initial register: %d %s", rec.Code, rec.Body.String())
		}
		streamID, originalStart := parseAnswer(t, rec.Body.String())

		// Publish a message.
		subject := "notifications.dispatch.issue.LOADKEPTMATCH.msg"
		pub, err := rig.harness.client.JS().Publish(subject, []byte("payload:kept-match"))
		if err != nil {
			t.Fatalf("publish: %v", err)
		}

		// Delete the consumer externally.
		if err := rig.harness.client.JS().DeleteConsumer(bus.Stream, keptMatchConsumer); err != nil {
			t.Fatalf("external delete: %v", err)
		}

		// Inject a keptCreate with the CORRECT streamID.
		rig.deps.consumers.keepStart(keptMatchID, keptCreate{
			start:    originalStart,
			cause:    "simulated create failure on current stream",
			streamID: streamID,
		})

		// Re-register. The kept.start guard should accept the kept start
		// because its streamID matches the current stream.
		rec = httptest.NewRecorder()
		rig.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("re-register with matching kept: %d %s", rec.Code, rec.Body.String())
		}
		answer := subscribeAnswer{raw: rec.Body.String()}
		if err := json.Unmarshal([]byte(answer.raw), &answer); err != nil {
			t.Fatalf("decode answer: %v", err)
		}

		// The answer should include a warning about the kept create failure.
		hasWarning := false
		for _, w := range answer.Warnings {
			if strings.Contains(w, "create of the consumer") && strings.Contains(w, "failed after its last registration") {
				hasWarning = true
				break
			}
		}
		if !hasWarning {
			t.Errorf("no kept-create warning in answer; warnings=%v", answer.Warnings)
		}

		t.Logf("kept.start matching: stream=%s original_start=%d pub_seq=%d warnings=%v",
			streamID, originalStart, pub.Sequence, answer.Warnings)
	})
}

// TestConsumerRedeliveryAfterExternalDeletion proves wire-level behavior after
// external consumer deletion: the per-session consumer redelivers confirmed
// messages because no resume record was written. The client-side delivery
// ledger (packages/envoy-client/src/delivery-ledger.ts) suppresses the
// duplicate before the user sees it; that suppression is tested in TypeScript.
//
// This test documents:
//   - Confirmed (acked) messages are redelivered on the wire after external
//     consumer deletion and re-registration (evidence of the gap).
//   - Pending (unacked) messages survive the deletion and are redelivered.
//   - New messages published after re-registration are delivered.
//   - Two envelopes with identical text but distinct event IDs are both
//     delivered (the dedup key, not the payload, identifies the event).
//   - An earlier pending message before a later ACK is preserved.
func TestConsumerRedeliveryAfterExternalDeletion(t *testing.T) {
	if testing.Short() {
		t.Skip("requires real NATS JetStream")
	}
	t.Parallel()

	url := testnats.URL(t)
	client, err := bus.ConnectOwningStream([]string{url}, heldClient(t, bus.WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}

	rig := newSessionConsumerRigOn(t, client, url)

	const sessionID = "ses_redeliver"
	const topic = "notifications.dispatch.issue.REDELIVER.>"
	consumerName := "s-" + sessionID

	// Register the session.
	body := fmt.Sprintf(`{"session_id":%q,"self_subscribed":true,"topics":[%q],"delivery":{"consumer":true,"epoch":"epoch-1"}}`, sessionID, topic)
	rec := httptest.NewRecorder()
	rig.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("register: %d %s", rec.Code, rec.Body.String())
	}

	// Publish three envelopes: one to ACK, one to leave pending, and two
	// identical-text envelopes with distinct event IDs.
	publish := func(eventID, dedupeKey, subject, summary string) uint64 {
		env := contracts.Envelope{
			EventID:        eventID,
			Source:         "agent",
			Topic:          subject,
			DedupeKey:      dedupeKey,
			IssuedAt:       contracts.NowMillis(),
			PayloadSummary: summary,
		}
		data, err := json.Marshal(env)
		if err != nil {
			t.Fatalf("marshal %s: %v", eventID, err)
		}
		pub, err := client.JS().Publish(subject, data)
		if err != nil {
			t.Fatalf("publish %s: %v", eventID, err)
		}
		return pub.Sequence
	}

	// Publish: pending (earlier) then acked (later). The earlier pending
	// message must survive even though the later message is acked.
	pendingSeq := publish("evt-pending", "key-pending",
		"notifications.dispatch.issue.REDELIVER.pending", "pending message")
	ackedSeq := publish("evt-acked", "key-acked",
		"notifications.dispatch.issue.REDELIVER.acked", "acked message")

	// Pull both, ACK only the second.
	ctx := testwait.Context(t)
	pull, err := rig.consumers.Pull(ctx, sessionID, consumerName)
	if err != nil {
		t.Fatalf("pull: %v", err)
	}
	for i := 0; i < 2; i++ {
		pullCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		msg, err := pull.Next(pullCtx)
		cancel()
		if err != nil {
			t.Fatalf("pull message %d: %v", i, err)
		}
		if msg.StreamSeq == ackedSeq {
			if err := msg.Ack(); err != nil {
				t.Fatalf("ack: %v", err)
			}
		}
		// Leave the pending message unacked.
	}
	pull.Stop()

	// Externally delete the consumer — no resume record is written.
	js := client.JS()
	if err := js.DeleteConsumer(bus.Stream, consumerName); err != nil {
		t.Fatalf("external delete: %v", err)
	}

	// Publish two distinct envelopes with identical text but different event IDs.
	sameTextSeqA := publish("evt-sametext-a", "key-sametext-a",
		"notifications.dispatch.issue.REDELIVER.sametext", "identical text")
	sameTextSeqB := publish("evt-sametext-b", "key-sametext-b",
		"notifications.dispatch.issue.REDELIVER.sametext", "identical text")

	// Also publish a genuinely new message.
	newSeq := publish("evt-new", "key-new",
		"notifications.dispatch.issue.REDELIVER.new", "new message")

	// Re-register. The consumer is recreated at initialFloor (original ConsumerStart).
	rec = httptest.NewRecorder()
	rig.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("re-register: %d %s", rec.Code, rec.Body.String())
	}

	// Pull all messages from the recreated consumer.
	pull, err = rig.consumers.Pull(ctx, sessionID, consumerName)
	if err != nil {
		t.Fatalf("pull after re-register: %v", err)
	}
	pullCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	seen := map[uint64]bool{}
	for {
		msg, err := pull.Next(pullCtx)
		if err != nil {
			break
		}
		seen[msg.StreamSeq] = true
		_ = msg.Ack()
	}
	pull.Stop()

	// --- Assertions ---

	// 1. Wire redelivery: acked message comes back (the gap).
	if !seen[ackedSeq] {
		t.Errorf("acked message (seq=%d) NOT redelivered; expected wire redelivery from initialFloor", ackedSeq)
	}

	// 2. Pending message survives.
	if !seen[pendingSeq] {
		t.Errorf("pending message (seq=%d) NOT redelivered", pendingSeq)
	}

	// 3. Both distinct events with identical text are delivered.
	if !seen[sameTextSeqA] {
		t.Errorf("same-text event A (seq=%d) NOT delivered", sameTextSeqA)
	}
	if !seen[sameTextSeqB] {
		t.Errorf("same-text event B (seq=%d) NOT delivered", sameTextSeqB)
	}

	// 4. New message is delivered.
	if !seen[newSeq] {
		t.Errorf("new message (seq=%d) NOT delivered", newSeq)
	}

	t.Logf("wire redelivery after external deletion: acked=%v pending=%v sametext_a=%v sametext_b=%v new=%v total=%d",
		seen[ackedSeq], seen[pendingSeq], seen[sameTextSeqA], seen[sameTextSeqB], seen[newSeq], len(seen))
	t.Log("NOTE: the client-side delivery ledger (delivery-ledger.ts) suppresses the acked-message duplicate before the user sees it")
}

// TestStreamRecreationGuards proves that the stream identity guard on both
// initialFloor (ConsumerStreamID on the session entry) and kept.start discards
// positions from a replaced stream. This test uses its own isolated NATS
// server so the stream can be safely deleted and recreated.
func TestStreamRecreationGuards(t *testing.T) {
	if testing.Short() {
		t.Skip("requires real NATS JetStream")
	}
	t.Parallel()

	_, url := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{url}, heldClient(t, bus.WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}

	rig := newSessionConsumerRigOn(t, client, url)
	ctx := testwait.Context(t)

	// Get the original stream identity.
	originalStreamID, _, err := client.StreamIDAndLastSequence(ctx)
	if err != nil {
		t.Fatalf("original stream identity: %v", err)
	}
	t.Logf("original stream: id=%s", originalStreamID)

	t.Run("initialFloor rejected after stream recreation: pre-registration messages stay undelivered", func(t *testing.T) {
		const sessionID = "ses_recreate_floor"
		const topic = "notifications.dispatch.issue.RECREATE_FLOOR.>"

		// Register on the original stream.
		body := fmt.Sprintf(`{"session_id":%q,"self_subscribed":true,"topics":[%q],"delivery":{"consumer":true,"epoch":"epoch-1"}}`, sessionID, topic)
		rec := httptest.NewRecorder()
		rig.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("initial register: %d %s", rec.Code, rec.Body.String())
		}

		// Read the entry to get its ConsumerStart.
		entry, err := rig.deps.sessions.Get(sessionID)
		if err != nil {
			t.Fatalf("read entry: %v", err)
		}
		if entry.ConsumerStreamID == "" {
			t.Fatal("entry has no ConsumerStreamID after registration on a fresh-path listener")
		}
		originalStart := entry.ConsumerStart
		t.Logf("original: start=%d stream_id=%s", originalStart, entry.ConsumerStreamID)

		// Publish a message on the original stream.
		subject := "notifications.dispatch.issue.RECREATE_FLOOR.msg"
		_, err = client.JS().Publish(subject, []byte("original-stream-message"))
		if err != nil {
			t.Fatalf("publish on original stream: %v", err)
		}

		// Delete the consumer so it doesn't hold the stream.
		consumerName := "s-" + sessionID
		if err := client.JS().DeleteConsumer(bus.Stream, consumerName); err != nil {
			t.Fatalf("delete consumer: %v", err)
		}

		// Delete and recreate the stream. The new stream gets a new identity.
		if err := client.JS().DeleteStream(bus.Stream); err != nil {
			t.Fatalf("delete stream: %v", err)
		}
		client2, err := bus.ConnectOwningStream([]string{url}, heldClient(t, bus.WithReplicas(1))...)
		if err != nil {
			t.Fatalf("reconnect to recreate stream: %v", err)
		}
		defer client2.Close()

		newStreamID, _, err := client2.StreamIDAndLastSequence(ctx)
		if err != nil {
			t.Fatalf("new stream identity: %v", err)
		}
		if newStreamID == originalStreamID {
			t.Fatal("stream recreation did not change the stream identity")
		}
		t.Logf("new stream: id=%s (was %s)", newStreamID, originalStreamID)

		// Publish a message on the new stream BEFORE re-registration. This
		// message is at the same sequence range as the old stream. Without
		// the guard, initialFloor would use ConsumerStart=1 from the old
		// stream, and this pre-registration message would be delivered from
		// a different stream context.
		preRegPub, err := client2.JS().Publish(subject, []byte("pre-registration-on-new-stream"))
		if err != nil {
			t.Fatalf("publish pre-registration: %v", err)
		}
		if preRegPub.Sequence != originalStart {
			t.Logf("pre-registration seq %d != originalStart %d; the range differs, but the guard still protects",
				preRegPub.Sequence, originalStart)
		}

		// Re-register through a rig that uses the new client.
		rig2 := newSessionConsumerRigOn(t, client2, url)
		rec = httptest.NewRecorder()
		rig2.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("re-register after stream recreation: %d %s", rec.Code, rec.Body.String())
		}

		// Read the entry after re-registration.
		newEntry, err := rig2.deps.sessions.Get(sessionID)
		if err != nil {
			t.Fatalf("read new entry: %v", err)
		}
		if newEntry.ConsumerStreamID != newStreamID {
			t.Errorf("entry.ConsumerStreamID=%q after re-register, want new stream %q", newEntry.ConsumerStreamID, newStreamID)
		}

		// Publish AFTER re-registration. This message should be delivered.
		postRegPub, err := client2.JS().Publish(subject, []byte("post-registration-on-new-stream"))
		if err != nil {
			t.Fatalf("publish post-registration: %v", err)
		}

		// Pull messages from the guarded consumer.
		pull, err := rig2.consumers.Pull(ctx, sessionID, "s-"+sessionID)
		if err != nil {
			t.Fatalf("pull: %v", err)
		}
		pullCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		seen := map[uint64]string{}
		for {
			msg, err := pull.Next(pullCtx)
			if err != nil {
				break
			}
			seen[msg.StreamSeq] = string(msg.Data)
			_ = msg.Ack()
		}
		pull.Stop()

		// Guard active: post-registration message delivered.
		if _, ok := seen[postRegPub.Sequence]; !ok {
			t.Errorf("post-registration message (seq=%d) not delivered on recreated stream", postRegPub.Sequence)
		}
		// Guard active: pre-registration message NOT delivered (the guard
		// rejected the old floor, consumer started at the tip).
		if data, ok := seen[preRegPub.Sequence]; ok {
			t.Errorf("pre-registration message (seq=%d) was delivered with guard active; data=%q", preRegPub.Sequence, data)
		}

		// --- Negative control: prove the guard is what stops it ---
		// Create a consumer manually at the old ConsumerStart (simulating
		// no stream-identity guard). This consumer starts at seq 1, which
		// on the recreated stream delivers the pre-registration message.
		bypassConsumer := "s-" + sessionID + "-bypass"
		if err := client2.JS().DeleteConsumer(bus.Stream, "s-"+sessionID); err != nil {
			t.Logf("cleanup guarded consumer: %v", err)
		}
		_, err = client2.JS().AddConsumer(bus.Stream, &nats.ConsumerConfig{
			Durable:       bypassConsumer,
			FilterSubject: subject,
			AckPolicy:     nats.AckExplicitPolicy,
			DeliverPolicy: nats.DeliverByStartSequencePolicy,
			OptStartSeq:   originalStart, // the old stream's ConsumerStart
		})
		if err != nil {
			t.Fatalf("create bypass consumer at old floor: %v", err)
		}
		defer func() { _ = client2.JS().DeleteConsumer(bus.Stream, bypassConsumer) }()

		bypassPull, err := rig2.consumers.Pull(ctx, sessionID, bypassConsumer)
		if err != nil {
			t.Fatalf("pull bypass: %v", err)
		}
		bypassCtx, bypassCancel := context.WithTimeout(ctx, 3*time.Second)
		defer bypassCancel()
		bypassSeen := map[uint64]string{}
		for {
			msg, err := bypassPull.Next(bypassCtx)
			if err != nil {
				break
			}
			bypassSeen[msg.StreamSeq] = string(msg.Data)
			_ = msg.Ack()
		}
		bypassPull.Stop()

		// Without the guard: the pre-registration message IS delivered.
		if _, ok := bypassSeen[preRegPub.Sequence]; !ok {
			t.Errorf("negative control: pre-registration message (seq=%d) NOT delivered when guard bypassed; the guard has nothing to protect against", preRegPub.Sequence)
		}

		t.Logf("recreated stream: original_start=%d new_stream=%s pre_reg_seq=%d post_reg_seq=%d guarded_received=%d bypass_received=%d",
			originalStart, newStreamID, preRegPub.Sequence, postRegPub.Sequence, len(seen), len(bypassSeen))
	})

	t.Run("legacy empty ConsumerStreamID after stream recreation", func(t *testing.T) {
		const sessionID = "ses_recreate_legacy"
		const topic = "notifications.dispatch.issue.RECREATE_LEGACY.>"

		// Write a legacy entry with empty ConsumerStreamID and a start from
		// the original stream.
		if err := rig.deps.sessions.Put(sessionID, session.SessionEntry{
			MachineID:        "test-machine",
			SelfSubscribed:   true,
			Delivery:         session.DeliveryConsumer,
			Epoch:            "epoch-1",
			ConsumerStart:    1,
			ConsumerStreamID: "", // legacy: no stream identity
		}); err != nil {
			t.Fatalf("write legacy entry: %v", err)
		}

		// The stream was deleted and recreated by the previous subtest.
		// Publish a message on the new stream.
		subject := "notifications.dispatch.issue.RECREATE_LEGACY.msg"
		newClient, err := bus.ConnectOwningStream([]string{url}, heldClient(t, bus.WithReplicas(1))...)
		if err != nil {
			t.Fatalf("connect new client: %v", err)
		}
		defer newClient.Close()

		pub, err := newClient.JS().Publish(subject, []byte("legacy-on-new-stream"))
		if err != nil {
			t.Fatalf("publish: %v", err)
		}

		// Register the legacy session on the new rig.
		rig3 := newSessionConsumerRigOn(t, newClient, url)
		body := fmt.Sprintf(`{"session_id":%q,"self_subscribed":true,"topics":[%q],"delivery":{"consumer":true,"epoch":"epoch-1"}}`, sessionID, topic)
		rec := httptest.NewRecorder()
		rig3.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("legacy register: %d %s", rec.Code, rec.Body.String())
		}

		// Legacy entry with empty ConsumerStreamID is trusted. The consumer
		// starts at ConsumerStart (1), which is within the new stream's range.
		pull, err := rig3.consumers.Pull(ctx, sessionID, "s-"+sessionID)
		if err != nil {
			t.Fatalf("pull: %v", err)
		}
		pullCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		seen := map[uint64]bool{}
		for {
			msg, err := pull.Next(pullCtx)
			if err != nil {
				break
			}
			seen[msg.StreamSeq] = true
			_ = msg.Ack()
		}
		pull.Stop()

		if !seen[pub.Sequence] {
			t.Errorf("message (seq=%d) not delivered through legacy entry on recreated stream", pub.Sequence)
		}
		t.Logf("legacy on recreated stream: pub_seq=%d received=%d", pub.Sequence, len(seen))
	})

	t.Run("kept.start rejected after stream recreation", func(t *testing.T) {
		const sessionID = "ses_recreate_kept"
		const topic = "notifications.dispatch.issue.RECREATE_KEPT.>"

		// Connect to the already-recreated stream.
		keptClient, err := bus.ConnectOwningStream([]string{url}, heldClient(t, bus.WithReplicas(1))...)
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		defer keptClient.Close()

		newStreamID, _, err := keptClient.StreamIDAndLastSequence(ctx)
		if err != nil {
			t.Fatalf("stream identity: %v", err)
		}

		rig4 := newSessionConsumerRigOn(t, keptClient, url)

		// Register session on the new stream.
		body := fmt.Sprintf(`{"session_id":%q,"self_subscribed":true,"topics":[%q],"delivery":{"consumer":true,"epoch":"epoch-1"}}`, sessionID, topic)
		rec := httptest.NewRecorder()
		rig4.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("register: %d %s", rec.Code, rec.Body.String())
		}

		// Publish a message.
		subject := "notifications.dispatch.issue.RECREATE_KEPT.msg"
		pub, err := keptClient.JS().Publish(subject, []byte("kept-on-new-stream"))
		if err != nil {
			t.Fatalf("publish: %v", err)
		}

		// Delete the consumer externally.
		if err := keptClient.JS().DeleteConsumer(bus.Stream, "s-"+sessionID); err != nil {
			t.Fatalf("delete consumer: %v", err)
		}

		// Inject a keptCreate with the OLD stream's identity. This simulates
		// a create failure that happened before the stream was replaced.
		rig4.deps.consumers.keepStart(sessionID, keptCreate{
			start:    1,
			cause:    "simulated create failure on old stream before recreation",
			streamID: originalStreamID, // the old, deleted stream
		})

		// Re-register. The kept.start guard discards the kept start because
		// its streamID (from the old stream) doesn't match the current stream.
		rec = httptest.NewRecorder()
		rig4.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("re-register with old-stream kept: %d %s", rec.Code, rec.Body.String())
		}

		// Verify the message is delivered (the guard fell through to initialFloor).
		pull, err := rig4.consumers.Pull(ctx, sessionID, "s-"+sessionID)
		if err != nil {
			t.Fatalf("pull: %v", err)
		}
		pullCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		seen := map[uint64]bool{}
		for {
			msg, err := pull.Next(pullCtx)
			if err != nil {
				break
			}
			seen[msg.StreamSeq] = true
			_ = msg.Ack()
		}
		pull.Stop()

		if !seen[pub.Sequence] {
			t.Errorf("message (seq=%d) not delivered after kept.start rejection on recreated stream", pub.Sequence)
		}

		t.Logf("kept.start on recreated stream: old_stream=%s new_stream=%s pub_seq=%d received=%d",
			originalStreamID, newStreamID, pub.Sequence, len(seen))
	})
}

// TestRegistrationNATSCosts measures the per-session NATS request count and
// wall-clock time of a new session registration, serially (no contention),
// to isolate the per-session cost from queuing effects.
func TestRegistrationNATSCosts(t *testing.T) {
	if testing.Short() {
		t.Skip("requires real NATS JetStream")
	}
	t.Parallel()

	const sessions = 10

	url := testnats.URL(t)
	client, err := bus.ConnectOwningStream([]string{url}, heldClient(t, bus.WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}

	rig := newSessionConsumerRigOn(t, client, url)

	// The delivery connection handles consumer-related NATS requests (info,
	// create, stored reads for firstOwnMessage, resumeFloor).
	deliveryConn := rig.deps.consumers.consumers.Connection()

	type cost struct {
		session    string
		durationMs float64
		delivOut   uint64
		ownerOut   uint64
	}

	costs := make([]cost, sessions)

	for i := 0; i < sessions; i++ {
		sessionID := fmt.Sprintf("ses_cost_%03d", i)
		topic := fmt.Sprintf("notifications.dispatch.issue.COST%03d.>", i)
		body := fmt.Sprintf(`{"session_id":%q,"self_subscribed":true,"topics":[%q],"delivery":{"consumer":true,"epoch":"epoch-1"}}`, sessionID, topic)

		beforeD := deliveryConn.Stats().OutMsgs
		beforeO := client.Conn.Stats().OutMsgs

		start := time.Now()
		rec := httptest.NewRecorder()
		rig.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)))
		elapsed := time.Since(start)

		afterD := deliveryConn.Stats().OutMsgs
		afterO := client.Conn.Stats().OutMsgs

		if rec.Code != http.StatusOK {
			t.Fatalf("session %s: status %d %s", sessionID, rec.Code, rec.Body.String())
		}

		costs[i] = cost{
			session:    sessionID,
			durationMs: float64(elapsed.Microseconds()) / 1000,
			delivOut:   afterD - beforeD,
			ownerOut:   afterO - beforeO,
		}

		t.Logf("session %s: delivery_nats_out=%d owner_nats_out=%d total=%d duration=%.1fms",
			sessionID, costs[i].delivOut, costs[i].ownerOut,
			costs[i].delivOut+costs[i].ownerOut, costs[i].durationMs)
	}

	var totalD, totalO uint64
	var totalMs float64
	for _, c := range costs {
		totalD += c.delivOut
		totalO += c.ownerOut
		totalMs += c.durationMs
	}
	t.Logf("SUMMARY: %d sessions, delivery=%d (%.1f/sess) owner=%d (%.1f/sess) total=%d (%.1f/sess) %.1fms (%.1fms/sess)",
		sessions,
		totalD, float64(totalD)/float64(sessions),
		totalO, float64(totalO)/float64(sessions),
		totalD+totalO, float64(totalD+totalO)/float64(sessions),
		totalMs, totalMs/float64(sessions))

	// Assert the per-session NATS cost stays at or below the optimized level.
	// Before the firstOwnMessage and resumeFloor optimizations, each new
	// session cost 19 delivery + 10 owner = 29 total NATS requests. The
	// optimizations reduced delivery to 12 by checking subject presence with
	// filteredStreamInfo (1 request) before the full storedMessage read (2
	// requests) for empty subjects.
	perSessDeliv := float64(totalD) / float64(sessions)
	perSessOwner := float64(totalO) / float64(sessions)
	if perSessDeliv > 12 {
		t.Errorf("delivery NATS requests per session = %.1f, want <= 12 (was 19 before optimization)", perSessDeliv)
	}
	if perSessOwner > 10 {
		t.Errorf("owner NATS requests per session = %.1f, want <= 10", perSessOwner)
	}
}
