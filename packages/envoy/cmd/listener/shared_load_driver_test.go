package main

// This file is a shared load-comparison driver that runs identically on both
// the baseline and candidate trees.  It is copied into each tree by the Job
// script and must compile against both.  Every helper it calls
// (newSessionConsumerRigOn, heldClient, consumerRegistration, fixedConsumerName,
// rig.consumers, testnats, testwait, bus) exists at the merge-base and head.
//
// Design: a fixed schedule of 1400 sessions registers in bursts of 100.
// After registration, 3 numbered messages are published to each in-budget
// session's topic.  The test then pulls each registered session's consumer,
// records every received message (session, subject, stream sequence, receive
// time, send time), acks it, and builds a trace.  A single checkSchedule
// function verifies the trace against the expected schedule.  The same function
// is then fed copies of the trace with each specified fault injected, and must
// reject each one.
//
// A session counts as delivered only if it registered within 3.5s AND the
// consumer pull returned all its expected messages.

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const registrationBudget = 3500 * time.Millisecond

type scheduleEntry struct {
	SessionID string
	Topics    []string // filter subjects for this session's consumer
	Messages  []string // expected message subjects (published on first topic)
}

type regResult struct {
	SessionID string        `json:"session_id"`
	Status    int           `json:"status"`
	Duration  time.Duration `json:"duration_ns"`
	InBudget  bool          `json:"in_budget"`
	BusUn     bool          `json:"bus_unanswered"`
	Reason    string        `json:"reason,omitempty"`
	Body      string        `json:"body,omitempty"`
	IsNew     bool          `json:"is_new"` // first registration (not returning)
}

type traceEntry struct {
	SessionID string    `json:"session_id"`
	Subject   string    `json:"subject"`
	StreamSeq uint64    `json:"stream_seq"`
	RecvTime  time.Time `json:"recv_time"`
	SendTime  time.Time `json:"send_time"`
	Data      string    `json:"data"`
	Latency   int64     `json:"latency_ms"` // send-to-receive
}

type checkResult struct {
	Missing        []string `json:"missing,omitempty"`
	Duplicates     []string `json:"duplicates,omitempty"`
	WrongRecipient []string `json:"wrong_recipient,omitempty"`
	ExtraMessages  []string `json:"extra,omitempty"`
	OutOfOrder     []string `json:"out_of_order,omitempty"`
	WrongPayload   []string `json:"wrong_payload,omitempty"`
}

func (r checkResult) ok() bool {
	return len(r.Missing) == 0 && len(r.Duplicates) == 0 &&
		len(r.WrongRecipient) == 0 && len(r.ExtraMessages) == 0 &&
		len(r.OutOfOrder) == 0 && len(r.WrongPayload) == 0
}

func (r checkResult) String() string {
	b, _ := json.Marshal(r)
	return string(b)
}

// checkSchedule verifies a trace against an expected schedule.
func checkSchedule(schedule []scheduleEntry, trace []traceEntry) checkResult {
	var result checkResult
	expected := make(map[string]map[string]bool)
	sessionOfSubject := make(map[string]string)
	for _, s := range schedule {
		set := make(map[string]bool)
		for _, msg := range s.Messages {
			set[msg] = true
			sessionOfSubject[msg] = s.SessionID
		}
		expected[s.SessionID] = set
	}
	seen := make(map[string]map[string]bool)
	seqOrder := make(map[string][]uint64)
	for _, t := range trace {
		if seen[t.SessionID] == nil {
			seen[t.SessionID] = make(map[string]bool)
		}
		owner, known := sessionOfSubject[t.Subject]
		if known && owner != t.SessionID {
			result.WrongRecipient = append(result.WrongRecipient,
				fmt.Sprintf("session %s received %s (belongs to %s)", t.SessionID, t.Subject, owner))
		}
		if seen[t.SessionID][t.Subject] {
			result.Duplicates = append(result.Duplicates,
				fmt.Sprintf("session %s received %s twice", t.SessionID, t.Subject))
		}
		seen[t.SessionID][t.Subject] = true
		if exp, ok := expected[t.SessionID]; ok {
			if !exp[t.Subject] {
				result.ExtraMessages = append(result.ExtraMessages,
					fmt.Sprintf("session %s received unexpected %s", t.SessionID, t.Subject))
			}
		} else {
			result.ExtraMessages = append(result.ExtraMessages,
				fmt.Sprintf("unknown session %s received %s", t.SessionID, t.Subject))
		}
		// Check payload: expected format is "data:<sessionID>:<subject>".
		expectedData := fmt.Sprintf("data:%s:%s", t.SessionID, t.Subject)
		if t.Data != expectedData {
			result.WrongPayload = append(result.WrongPayload,
				fmt.Sprintf("session %s subject %s: got %q, want %q", t.SessionID, t.Subject, t.Data, expectedData))
		}
		seqOrder[t.SessionID] = append(seqOrder[t.SessionID], t.StreamSeq)
	}
	for _, s := range schedule {
		for _, msg := range s.Messages {
			if !seen[s.SessionID][msg] {
				result.Missing = append(result.Missing,
					fmt.Sprintf("session %s missing %s", s.SessionID, msg))
			}
		}
	}
	for sid, seqs := range seqOrder {
		for i := 1; i < len(seqs); i++ {
			if seqs[i] < seqs[i-1] {
				result.OutOfOrder = append(result.OutOfOrder,
					fmt.Sprintf("session %s: seq %d after %d", sid, seqs[i], seqs[i-1]))
			}
		}
	}
	return result
}

// scheduledCall is one registration call at an absolute offset from origin.
type scheduledCall struct {
	Offset    time.Duration // absolute offset from T0
	SessionID string
	Epoch     string
	Topics    []string
	IsNew     bool // true for first registration, false for returning heartbeat
}

// callOutcome records what happened for one scheduled call.
type callOutcome struct {
	regResult
	PlannedNs int64 `json:"planned_ns"` // planned offset in nanoseconds
	ActualNs  int64 `json:"actual_ns"`  // actual offset in nanoseconds from T0
}

// registrationFunc is the handler called for each registration.
// It receives sessionID, epoch, and topics, and returns HTTP status and body.
type registrationFunc func(sessionID, epoch string, topics []string) (status int, body string)

// executeSchedule fires all calls concurrently from a single origin.
// Each goroutine sleeps until its absolute offset, then calls handler.
// No per-batch waits.  One final join.
// The handler is called once per scheduledCall; actual offset is measured
// at handler entry.
func executeSchedule(calls []scheduledCall, budget time.Duration, handler registrationFunc) []callOutcome {
	outcomes := make([]callOutcome, len(calls))
	var wg sync.WaitGroup
	t0 := time.Now()
	for i, c := range calls {
		wg.Add(1)
		go func(idx int, c scheduledCall) {
			defer wg.Done()
			// Sleep until planned offset.
			elapsed := time.Since(t0)
			if elapsed < c.Offset {
				time.Sleep(c.Offset - elapsed)
			}
			actualOffset := time.Since(t0)
			start := time.Now()
			status, body := handler(c.SessionID, c.Epoch, c.Topics)
			dur := time.Since(start)
			r := regResult{
				SessionID: c.SessionID,
				Status:    status,
				Duration:  dur,
				InBudget:  dur <= budget,
				IsNew:     c.IsNew,
			}
			if status != http.StatusOK {
				r.Body = body
				var refusal struct {
					Error  string `json:"error"`
					Reason string `json:"reason"`
				}
				if err := json.Unmarshal([]byte(body), &refusal); err == nil {
					r.Reason = refusal.Reason
					r.BusUn = strings.HasPrefix(refusal.Error, busUnansweredPrefix)
				}
			}
			outcomes[idx] = callOutcome{
				regResult: r,
				PlannedNs: c.Offset.Nanoseconds(),
				ActualNs:  actualOffset.Nanoseconds(),
			}
		}(i, c)
	}
	wg.Wait()
	return outcomes
}

// deliveryVerdict counts sessions as fully delivered.
// A session is fully delivered iff:
//  1. its new registration succeeded within budget
//  2. if returning (index < returningCount), returning registration also succeeded within budget
//  3. each expected message subject was received exactly once
//  4. no extra subjects were received (rejects triple + foreign extra)
//
// It returns (fullyDelivered, returningDelivered).
func deliveryVerdict(
	schedule []scheduleEntry,
	trace []traceEntry,
	newResults []callOutcome,
	retResults []callOutcome,
	returningCount int,
) (fullyDelivered, returningDelivered int) {
	receivedSubjects := make(map[string]map[string]bool)
	receivedCounts := make(map[string]map[string]int)
	// Track payload correctness: session -> subject -> has wrong payload.
	wrongPayload := make(map[string]map[string]bool)
	for _, e := range trace {
		if receivedSubjects[e.SessionID] == nil {
			receivedSubjects[e.SessionID] = make(map[string]bool)
			receivedCounts[e.SessionID] = make(map[string]int)
			wrongPayload[e.SessionID] = make(map[string]bool)
		}
		receivedSubjects[e.SessionID][e.Subject] = true
		receivedCounts[e.SessionID][e.Subject]++
		// Check payload: expected format is "data:<sessionID>:<subject>".
		// An empty Data where the publisher sent nonempty bytes is payload loss.
		expected := fmt.Sprintf("data:%s:%s", e.SessionID, e.Subject)
		if e.Data != expected {
			wrongPayload[e.SessionID][e.Subject] = true
		}
	}
	for i, s := range schedule {
		if i >= len(newResults) {
			continue
		}
		if newResults[i].Status != http.StatusOK || !newResults[i].InBudget {
			continue
		}
		if i < returningCount {
			if i >= len(retResults) || retResults[i].Status != http.StatusOK || !retResults[i].InBudget {
				continue
			}
		}
		allPresent := true
		hasDuplicate := false
		hasWrongPayload := false
		for _, msg := range s.Messages {
			if !receivedSubjects[s.SessionID][msg] {
				allPresent = false
				break
			}
			if receivedCounts[s.SessionID][msg] > 1 {
				hasDuplicate = true
			}
			if wrongPayload[s.SessionID][msg] {
				hasWrongPayload = true
			}
		}
		// Reject if any extra subjects were received (foreign messages).
		hasExtra := len(receivedSubjects[s.SessionID]) != len(s.Messages)
		if allPresent && !hasDuplicate && !hasExtra && !hasWrongPayload {
			fullyDelivered++
			if i < returningCount {
				returningDelivered++
			}
		}
	}
	return
}

func TestSharedLoadComparison(t *testing.T) {
	if testing.Short() {
		t.Skip("shared load comparison requires real NATS JetStream")
	}

	const (
		filterCountSessions = 650  // sessions per copy of the filter-count distribution
		controlSessions     = 100  // one-topic control arm
		totalSessions       = filterCountSessions*2 + controlSessions // 1400
		batchSize           = 100
		messagesEach        = 3
		returningCount      = 100 // reproducible subset that re-registers at +90s
		burstInterval       = 500 * time.Millisecond
		returningDelay      = 90 * time.Second
		returningSeed       = 20261228 // fixed seed for reproducible returning selection
	)
	traceDir := os.Getenv("TRACE_DIR")
	if traceDir == "" {
		traceDir = t.TempDir()
	}

	// Load the canonical 650 filter counts (12,090 total filters across 650
	// registrations).  Each count says how many topic subjects that session
	// subscribes to.  FILTER_COUNTS_FILE overrides the default path so the
	// Job script can place the file alongside the copied driver.
	countsPath := os.Getenv("FILTER_COUNTS_FILE")
	if countsPath == "" {
		countsPath = "testdata/registration-filter-counts.json"
	}
	countsBytes, err := os.ReadFile(countsPath)
	if err != nil {
		t.Fatalf("read filter counts from %s: %v", countsPath, err)
	}
	var filterCounts []int
	if err := json.Unmarshal(countsBytes, &filterCounts); err != nil {
		t.Fatalf("parse filter counts: %v", err)
	}
	if len(filterCounts) != filterCountSessions {
		t.Fatalf("filter counts file has %d entries, want %d", len(filterCounts), filterCountSessions)
	}
	var totalFilters int
	for _, c := range filterCounts {
		totalFilters += c
	}

	t.Logf("GOMAXPROCS=%d totalSessions=%d batchSize=%d filterCountSessions=%d controlSessions=%d totalFilters=%d traceDir=%s",
		runtime.GOMAXPROCS(0), totalSessions, batchSize, filterCountSessions, controlSessions, totalFilters, traceDir)

	url := testnats.URL(t)
	client, err := bus.ConnectOwningStream([]string{url}, heldClient(t, bus.WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	rig := newSessionConsumerRigOn(t, client, url)

	// Build the fixed schedule.
	// Sessions 0..649:    first copy of 650 filter counts.
	// Sessions 650..1299: second copy of 650 filter counts.
	// Sessions 1300..1399: one-topic control arm (1 topic each).
	// Each session's topics are distinct subjects so consumers never share.
	// Messages are published on the FIRST topic of each session.
	schedule := make([]scheduleEntry, totalSessions)
	for i := range totalSessions {
		sessionID := fmt.Sprintf("ses_load_%04d", i)
		var topicCount int
		if i < filterCountSessions {
			topicCount = filterCounts[i]
		} else if i < filterCountSessions*2 {
			topicCount = filterCounts[i-filterCountSessions]
		} else {
			topicCount = 1 // control arm
		}
		topics := make([]string, topicCount)
		for j := range topicCount {
			topics[j] = fmt.Sprintf("notifications.dispatch.issue.LOAD%04d_%03d.>", i, j)
		}
		var msgs []string
		for m := range messagesEach {
			// Messages use the first topic's prefix (without the trailing .>).
			msgs = append(msgs, fmt.Sprintf("notifications.dispatch.issue.LOAD%04d_%03d.msg%d", i, 0, m))
		}
		schedule[i] = scheduleEntry{SessionID: sessionID, Topics: topics, Messages: msgs}
	}

	// Predetermined returning IDs: a reproducible shuffled subset of 100
	// sessions from the full 1400.
	allIDs := make([]int, totalSessions)
	for i := range totalSessions {
		allIDs[i] = i
	}
	rng := rand.New(rand.NewPCG(returningSeed, 0))
	rng.Shuffle(len(allIDs), func(i, j int) { allIDs[i], allIDs[j] = allIDs[j], allIDs[i] })
	returningIDs := slices.Clone(allIDs[:returningCount])
	slices.Sort(returningIDs) // sort for deterministic burst offset calculation

	// --- Phases 1+2: unified schedule executor ---
	// Build one list of 1500 scheduled calls with absolute offsets from a single
	// origin.  Burst N's new sessions start at N*burstInterval.  Returning IDs
	// fire at their burst's planned start + returningDelay.  All calls launch as
	// goroutines from one T0, one final join.

	var calls []scheduledCall
	// Phase 1: new registrations.
	for i := range totalSessions {
		burstIdx := i / batchSize
		offset := time.Duration(burstIdx) * burstInterval
		calls = append(calls, scheduledCall{
			Offset:    offset,
			SessionID: schedule[i].SessionID,
			Epoch:     "epoch-1",
			Topics:    schedule[i].Topics,
			IsNew:     true,
		})
	}
	// Phase 2: returning heartbeats (same epoch exercises heartbeat path).
	for _, idx := range returningIDs {
		burstIdx := idx / batchSize
		firstOffset := time.Duration(burstIdx) * burstInterval
		calls = append(calls, scheduledCall{
			Offset:    firstOffset + returningDelay,
			SessionID: schedule[idx].SessionID,
			Epoch:     "epoch-1",
			Topics:    schedule[idx].Topics,
			IsNew:     false,
		})
	}

	// Execute all 1500 calls via the shared executor.
	handler := func(sessionID, epoch string, topics []string) (int, string) {
		body := consumerRegistration(sessionID, epoch, topics...)
		rec := httptest.NewRecorder()
		rig.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)))
		return rec.Code, rec.Body.String()
	}

	allOutcomes := executeSchedule(calls, registrationBudget, handler)

	// Split outcomes back into new and returning.
	newOutcomes := allOutcomes[:totalSessions]
	retOutcomes := allOutcomes[totalSessions:]

	// Legacy regResults/retResults views for downstream phases.
	regResults := make([]regResult, totalSessions)
	for i, o := range newOutcomes {
		regResults[i] = o.regResult
	}
	retResults := make([]regResult, returningCount)
	for i, o := range retOutcomes {
		retResults[i] = o.regResult
	}

	t.Run("01_registration", func(t *testing.T) {
		var accepted, inBudget, busUn, ce, other int
		for _, o := range newOutcomes {
			switch {
			case o.Status == http.StatusOK && o.InBudget:
				accepted++
				inBudget++
			case o.Status == http.StatusOK:
				accepted++
			case o.BusUn:
				busUn++
			case o.Reason == "consumer_error":
				ce++
			default:
				other++
			}
		}
		t.Logf("REGISTRATION NEW: accepted=%d (in_budget=%d) bus_unanswered=%d consumer_error=%d other=%d total=%d",
			accepted, inBudget, busUn, ce, other, totalSessions)

		// Per-call planned/actual offsets for evidence.
		type callOffset struct {
			SessionID string `json:"session_id"`
			PlannedNs int64  `json:"planned_ns"`
			ActualNs  int64  `json:"actual_ns"`
			Status    int    `json:"status"`
			DurationNs int64 `json:"duration_ns"`
			InBudget  bool   `json:"in_budget"`
		}
		offsets := make([]callOffset, len(newOutcomes))
		for i, o := range newOutcomes {
			offsets[i] = callOffset{
				SessionID:  o.SessionID,
				PlannedNs:  o.PlannedNs,
				ActualNs:   o.ActualNs,
				Status:     o.Status,
				DurationNs: o.Duration.Nanoseconds(),
				InBudget:   o.InBudget,
			}
		}
		writeTraceFile(t, traceDir, "01-registration.json", map[string]any{
			"gomaxprocs":         runtime.GOMAXPROCS(0),
			"total":              totalSessions,
			"accepted":           accepted,
			"accepted_in_budget": inBudget,
			"bus_unanswered":     busUn,
			"consumer_error":     ce,
			"other_refusals":     other,
			"kind":               "new",
			"burst_interval_ns":  burstInterval.Nanoseconds(),
			"offsets":            offsets,
		})
		if accepted == 0 {
			t.Fatal("no sessions accepted; rig is misconfigured")
		}
	})

	t.Run("02_returning_heartbeat", func(t *testing.T) {
		var retAccepted, retInBudget, retBusUn, retCE, retOther int
		for _, o := range retOutcomes {
			switch {
			case o.Status == http.StatusOK && o.InBudget:
				retAccepted++
				retInBudget++
			case o.Status == http.StatusOK:
				retAccepted++
			case o.BusUn:
				retBusUn++
			case o.Reason == "consumer_error":
				retCE++
			default:
				retOther++
			}
		}

		// Verify returning offsets: each should be ~returningDelay after its burst start.
		var intervalErrors int
		for j, idx := range returningIDs {
			newNs := newOutcomes[idx].ActualNs
			retNs := retOutcomes[j].ActualNs
			interval := time.Duration(retNs - newNs)
			tolerance := 5 * time.Second
			if interval < returningDelay-time.Second || interval > returningDelay+tolerance {
				t.Logf("returning interval drift: id=%d new_actual=%dns ret_actual=%dns interval=%s (want ~%s)",
					idx, newNs, retNs, interval, returningDelay)
				intervalErrors++
			}
		}

		t.Logf("REGISTRATION RETURNING: accepted=%d (in_budget=%d) bus_unanswered=%d consumer_error=%d other=%d total=%d interval_errors=%d",
			retAccepted, retInBudget, retBusUn, retCE, retOther, returningCount, intervalErrors)

		// Per-call planned/actual offsets for returning calls.
		type retOffset struct {
			SessionID   string `json:"session_id"`
			PlannedNs   int64  `json:"planned_ns"`
			ActualNs    int64  `json:"actual_ns"`
			Status      int    `json:"status"`
			DurationNs  int64  `json:"duration_ns"`
			InBudget    bool   `json:"in_budget"`
			NewActualNs int64  `json:"new_actual_ns"` // first registration's actual offset
			IntervalNs  int64  `json:"interval_ns"`   // ret - new actual
		}
		retOff := make([]retOffset, len(retOutcomes))
		for j, o := range retOutcomes {
			idx := returningIDs[j]
			newAct := newOutcomes[idx].ActualNs
			retOff[j] = retOffset{
				SessionID:   o.SessionID,
				PlannedNs:   o.PlannedNs,
				ActualNs:    o.ActualNs,
				Status:      o.Status,
				DurationNs:  o.Duration.Nanoseconds(),
				InBudget:    o.InBudget,
				NewActualNs: newAct,
				IntervalNs:  o.ActualNs - newAct,
			}
		}
		writeTraceFile(t, traceDir, "02-returning.json", map[string]any{
			"total":              returningCount,
			"accepted":           retAccepted,
			"accepted_in_budget": retInBudget,
			"bus_unanswered":     retBusUn,
			"consumer_error":     retCE,
			"other_refusals":     retOther,
			"kind":               "returning",
			"returning_delay_ns": returningDelay.Nanoseconds(),
			"interval_errors":    intervalErrors,
			"offsets":            retOff,
		})
	})

	// --- Phase 3: Filter change with messages before and after ----------

	t.Run("03_filter_change", func(t *testing.T) {
		// Use predetermined IDs: session 100 changes filter, session 101 is unchanged peer.
		changedIdx := 100
		peerIdx := 101
		changedS := schedule[changedIdx]
		peerS := schedule[peerIdx]

		// Need both to be registered.
		if regResults[changedIdx].Status != http.StatusOK {
			t.Skipf("session %s not registered (status %d)", changedS.SessionID, regResults[changedIdx].Status)
		}
		if regResults[peerIdx].Status != http.StatusOK {
			t.Skipf("session %s not registered (status %d)", peerS.SessionID, regResults[peerIdx].Status)
		}
		// Topic prefix extracts the subject root from "notifications.dispatch.issue.LOADNNNN_NNN.>".
		changedPrefix := strings.TrimSuffix(changedS.Topics[0], ".>")
		peerPrefix := strings.TrimSuffix(peerS.Topics[0], ".>")

		// Publish a message on the peer's topic (before any filter change).
		peerBeforeSubject := peerPrefix + ".peer_before"
		if _, err := rig.harness.client.JS().Publish(peerBeforeSubject, []byte("peer-before")); err != nil {
			t.Fatalf("publish to peer topic before change: %v", err)
		}

		// Publish a message on the changed session's OLD topic before the filter change.
		oldSubject := changedPrefix + ".before_change"
		if _, err := rig.harness.client.JS().Publish(oldSubject, []byte("before-filter-change")); err != nil {
			t.Fatalf("publish to old topic: %v", err)
		}

		// Change the filter.
		newTopic := fmt.Sprintf("notifications.dispatch.issue.LOADNEW%04d.>", changedIdx)
		body := consumerRegistration(changedS.SessionID, "epoch-filter", newTopic)
		rec := httptest.NewRecorder()
		rig.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("re-registration with new filter: %d %s", rec.Code, rec.Body.String())
		}

		// Publish a message on the NEW topic after the change.
		newSubject := fmt.Sprintf("notifications.dispatch.issue.LOADNEW%04d.after_change", changedIdx)
		if _, err := rig.harness.client.JS().Publish(newSubject, []byte("after-filter-change")); err != nil {
			t.Fatalf("publish to new topic: %v", err)
		}

		// Publish another message to the peer's topic (after the change).
		peerAfterSubject := peerPrefix + ".peer_after"
		if _, err := rig.harness.client.JS().Publish(peerAfterSubject, []byte("peer-after")); err != nil {
			t.Fatalf("publish to peer topic after change: %v", err)
		}

		// Pull changed session's consumer: should see old-topic message AND new-topic message.
		ctx := testwait.Context(t)
		changedConsumer := fixedConsumerName(t, changedS.SessionID)
		changedPull, err := rig.consumers.Pull(ctx, changedS.SessionID, changedConsumer)
		if err != nil {
			t.Fatalf("pull changed session: %v", err)
		}
		pullCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		var changedSubjects []string
		for {
			msg, pullErr := changedPull.Next(pullCtx)
			if pullErr != nil {
				break
			}
			changedSubjects = append(changedSubjects, msg.Subject)
			msg.Ack()
		}
		cancel()
		changedPull.Stop()

		// Changed session should have received the old-topic message (delivered before filter change)
		// and the new-topic message (delivered after filter change).
		changedHasOldMsg := false
		changedHasNewMsg := false
		for _, s := range changedSubjects {
			if s == oldSubject { changedHasOldMsg = true }
			if s == newSubject { changedHasNewMsg = true }
		}
		if !changedHasOldMsg {
			t.Errorf("changed session %s did not receive old-topic message %s", changedS.SessionID, oldSubject)
		}
		if !changedHasNewMsg {
			t.Errorf("changed session %s did not receive new-topic message %s", changedS.SessionID, newSubject)
		}

		// Pull peer's consumer: should see both before and after messages (filter unchanged).
		peerConsumer := fixedConsumerName(t, peerS.SessionID)
		peerPull, err := rig.consumers.Pull(ctx, peerS.SessionID, peerConsumer)
		if err != nil {
			t.Fatalf("pull peer session: %v", err)
		}
		pullCtx2, cancel2 := context.WithTimeout(ctx, 5*time.Second)
		var peerSubjects []string
		for {
			msg, pullErr := peerPull.Next(pullCtx2)
			if pullErr != nil {
				break
			}
			peerSubjects = append(peerSubjects, msg.Subject)
			msg.Ack()
		}
		cancel2()
		peerPull.Stop()

		peerHasBefore := false
		peerHasAfter := false
		for _, s := range peerSubjects {
			if s == peerBeforeSubject { peerHasBefore = true }
			if s == peerAfterSubject { peerHasAfter = true }
		}
		if !peerHasBefore {
			t.Errorf("peer %s did not receive before-change message %s", peerS.SessionID, peerBeforeSubject)
		}
		if !peerHasAfter {
			t.Errorf("peer %s did not receive after-change message %s", peerS.SessionID, peerAfterSubject)
		}

		// Verify filter state.
		changedFilters := rig.filters(t, changedS.SessionID)
		hasNew := false
		hasOld := false
		for _, f := range changedFilters {
			if f == newTopic { hasNew = true }
			for _, old := range changedS.Topics {
				if f == old { hasOld = true }
			}
		}
		if !hasNew {
			t.Errorf("changed session %s missing new filter %s, has %v", changedS.SessionID, newTopic, changedFilters)
		}
		if hasOld {
			t.Errorf("changed session %s still has old filter %s", changedS.SessionID, changedS.Topics[0])
		}
		peerFilters := rig.filters(t, peerS.SessionID)
		peerHasOwn := false
		for _, f := range peerFilters {
			if slices.Contains(peerS.Topics, f) { peerHasOwn = true }
		}
		if !peerHasOwn {
			t.Errorf("unchanged peer %s lost its filter %s, has %v", peerS.SessionID, peerS.Topics[0], peerFilters)
		}

		t.Logf("FILTER_CHANGE: changed=%s new_filter=%s peer=%s peer_ok=%v old_removed=%v new_present=%v changed_msgs=%v peer_msgs=%v",
			changedS.SessionID, newTopic, peerS.SessionID, peerHasOwn, !hasOld, hasNew, changedSubjects, peerSubjects)

		writeTraceFile(t, traceDir, "03-filter-change.json", map[string]any{
			"changed_session":      changedS.SessionID,
			"peer_session":         peerS.SessionID,
			"new_filter":           newTopic,
			"old_removed":          !hasOld,
			"new_present":          hasNew,
			"peer_filter_ok":       peerHasOwn,
			"changed_received":     changedSubjects,
			"changed_has_old_msg":  changedHasOldMsg,
			"changed_has_new_msg":  changedHasNewMsg,
			"peer_received":        peerSubjects,
			"peer_has_before":      peerHasBefore,
			"peer_has_after":       peerHasAfter,
		})
	})

	// Update the schedule for the changed session so phase 5 publishes to the
	// new filter, not the old one.  Without this, phase 5 sends LOAD0100 messages
	// but session 100's consumer now filters on LOADNEW0100.
	{
		changedIdx := 100
		newTopic := fmt.Sprintf("notifications.dispatch.issue.LOADNEW%04d.>", changedIdx)
		var newMsgs []string
		for m := range messagesEach {
			newMsgs = append(newMsgs, fmt.Sprintf("notifications.dispatch.issue.LOADNEW%04d.msg%d", changedIdx, m))
		}
		schedule[changedIdx] = scheduleEntry{
			SessionID: schedule[changedIdx].SessionID,
			Topics:    []string{newTopic},
			Messages:  newMsgs,
		}
	}

	t.Run("03b_union_control", func(t *testing.T) {
		// Same-epoch registration with a NEW topic adds to the filter (union)
		// rather than replacing the existing topics.  Session 103 keeps its
		// original topic and receives a new one.
		unionIdx := 103
		s := schedule[unionIdx]
		if regResults[unionIdx].Status != http.StatusOK {
			t.Skipf("session %s not registered (status %d)", s.SessionID, regResults[unionIdx].Status)
		}

		addedTopic := fmt.Sprintf("notifications.dispatch.issue.LOADUNI%04d.>", unionIdx)
		body := consumerRegistration(s.SessionID, "epoch-1", addedTopic)
		rec := httptest.NewRecorder()
		rig.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("same-epoch registration: %d %s", rec.Code, rec.Body.String())
		}

		// Publish on the original topic (should still deliver because union).
		originalPrefix := strings.TrimSuffix(s.Topics[0], ".>")
		probeSubject := originalPrefix + ".union_probe"
		if _, err := rig.harness.client.JS().Publish(probeSubject, []byte("union-probe")); err != nil {
			t.Fatalf("publish probe: %v", err)
		}
		// Publish on the added topic.
		addedSubject := fmt.Sprintf("notifications.dispatch.issue.LOADUNI%04d.union_added", unionIdx)
		if _, err := rig.harness.client.JS().Publish(addedSubject, []byte("union-added")); err != nil {
			t.Fatalf("publish added: %v", err)
		}

		ctx := testwait.Context(t)
		consumerName := fixedConsumerName(t, s.SessionID)
		pull, err := rig.consumers.Pull(ctx, s.SessionID, consumerName)
		if err != nil {
			t.Fatalf("pull: %v", err)
		}
		pullCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		var subjects []string
		for {
			msg, pullErr := pull.Next(pullCtx)
			if pullErr != nil {
				break
			}
			subjects = append(subjects, msg.Subject)
			msg.Ack()
		}
		cancel()
		pull.Stop()

		hasProbe, hasAdded := false, false
		for _, subj := range subjects {
			if subj == probeSubject { hasProbe = true }
			if subj == addedSubject { hasAdded = true }
		}
		if !hasProbe {
			t.Errorf("original topic probe not received; union should keep old filter")
		}
		if !hasAdded {
			t.Errorf("added topic message not received")
		}

		// Verify the consumer filter carries BOTH topics.
		filters := rig.filters(t, s.SessionID)
		hasOldFilter, hasNewFilter := false, false
		for _, f := range filters {
			if slices.Contains(s.Topics, f) { hasOldFilter = true }
			if f == addedTopic { hasNewFilter = true }
		}
		if !hasOldFilter || !hasNewFilter {
			t.Errorf("filters %v missing old=%v or new=%v; same-epoch is a union", filters, hasOldFilter, hasNewFilter)
		}

		t.Logf("UNION_CONTROL: session=%s probe=%v added=%v old_filter=%v new_filter=%v received=%d filters=%v",
			s.SessionID, hasProbe, hasAdded, hasOldFilter, hasNewFilter, len(subjects), filters)

		writeTraceFile(t, traceDir, "03b-union-control.json", map[string]any{
			"session":          s.SessionID,
			"probe_received":   hasProbe,
			"added_received":   hasAdded,
			"old_filter_kept":  hasOldFilter,
			"new_filter_added": hasNewFilter,
			"received":         subjects,
			"filters":          filters,
		})
	})

	// Update schedule so phase 5 publishes to both topics for the union session.
	{
		unionIdx := 103
		addedTopic := fmt.Sprintf("notifications.dispatch.issue.LOADUNI%04d.>", unionIdx)
		var msgs []string
		for m := range messagesEach {
			msgs = append(msgs, fmt.Sprintf("notifications.dispatch.issue.LOADUNI%04d.msg%d", unionIdx, m))
		}
		schedule[unionIdx] = scheduleEntry{
			SessionID: schedule[unionIdx].SessionID,
			Topics:    []string{addedTopic},
			Messages:  msgs,
		}
	}

	t.Run("03c_unsubscribe_then_register", func(t *testing.T) {
		// Explicit unsubscribe removes the old topic from the filter, then a
		// new-epoch registration adds the replacement.  The old topic must NOT
		// deliver after the unsubscribe.
		unsubIdx := 104
		s := schedule[unsubIdx]
		if regResults[unsubIdx].Status != http.StatusOK {
			t.Skipf("session %s not registered (status %d)", s.SessionID, regResults[unsubIdx].Status)
		}

		oldTopic := s.Topics[0]
		oldPrefix := strings.TrimSuffix(oldTopic, ".>")

		// Step 1: Unsubscribe the old topic via /v1/interests/unsubscribe.
		unsubBody := fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, s.SessionID, oldTopic)
		rec := httptest.NewRecorder()
		rig.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/interests/unsubscribe", strings.NewReader(unsubBody)))
		if rec.Code != http.StatusOK {
			t.Fatalf("unsubscribe: %d %s", rec.Code, rec.Body.String())
		}

		// Step 2: Register with new topic and new epoch.
		newTopic := fmt.Sprintf("notifications.dispatch.issue.LOADUNSUB%04d.>", unsubIdx)
		subBody := consumerRegistration(s.SessionID, "epoch-unsub", newTopic)
		rec = httptest.NewRecorder()
		rig.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(subBody)))
		if rec.Code != http.StatusOK {
			t.Fatalf("subscribe after unsubscribe: %d %s", rec.Code, rec.Body.String())
		}

		// Step 3: Publish on old topic (should NOT be delivered) and new topic (should be).
		inactiveSubject := oldPrefix + ".inactive_unsub"
		if _, err := rig.harness.client.JS().Publish(inactiveSubject, []byte("inactive")); err != nil {
			t.Fatalf("publish inactive: %v", err)
		}
		newSubject := fmt.Sprintf("notifications.dispatch.issue.LOADUNSUB%04d.after_unsub", unsubIdx)
		if _, err := rig.harness.client.JS().Publish(newSubject, []byte("after-unsub")); err != nil {
			t.Fatalf("publish new: %v", err)
		}

		ctx := testwait.Context(t)
		consumerName := fixedConsumerName(t, s.SessionID)
		pull, err := rig.consumers.Pull(ctx, s.SessionID, consumerName)
		if err != nil {
			t.Fatalf("pull: %v", err)
		}
		pullCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		var subjects []string
		for {
			msg, pullErr := pull.Next(pullCtx)
			if pullErr != nil {
				break
			}
			subjects = append(subjects, msg.Subject)
			msg.Ack()
		}
		cancel()
		pull.Stop()

		hasInactive, hasNew := false, false
		for _, subj := range subjects {
			if subj == inactiveSubject { hasInactive = true }
			if subj == newSubject { hasNew = true }
		}
		if hasInactive {
			t.Errorf("inactive message on old topic %s delivered after unsubscribe", inactiveSubject)
		}
		if !hasNew {
			t.Errorf("new-topic message %s not received after unsubscribe+register", newSubject)
		}

		// Consumer filter carries new topic but NOT old topic.
		filters := rig.filters(t, s.SessionID)
		hasOldFilter, hasNewFilter := false, false
		for _, f := range filters {
			if f == oldTopic { hasOldFilter = true }
			if f == newTopic { hasNewFilter = true }
		}
		if hasOldFilter {
			t.Errorf("old topic %s still in filter after unsubscribe: %v", oldTopic, filters)
		}
		if !hasNewFilter {
			t.Errorf("new topic %s not in filter: %v", newTopic, filters)
		}

		t.Logf("UNSUB_REGISTER: session=%s inactive=%v new=%v old_filter=%v new_filter=%v received=%d filters=%v",
			s.SessionID, hasInactive, hasNew, hasOldFilter, hasNewFilter, len(subjects), filters)

		writeTraceFile(t, traceDir, "03c-unsubscribe-register.json", map[string]any{
			"session":           s.SessionID,
			"old_topic":         oldTopic,
			"new_topic":         newTopic,
			"inactive_received": hasInactive,
			"new_received":      hasNew,
			"old_filter_gone":   !hasOldFilter,
			"new_filter_added":  hasNewFilter,
			"received":          subjects,
			"filters":           filters,
		})
	})

	// Update schedule for the unsubscribed session so phase 5 publishes to the new topic.
	{
		unsubIdx := 104
		newTopic := fmt.Sprintf("notifications.dispatch.issue.LOADUNSUB%04d.>", unsubIdx)
		var newMsgs []string
		for m := range messagesEach {
			newMsgs = append(newMsgs, fmt.Sprintf("notifications.dispatch.issue.LOADUNSUB%04d.msg%d", unsubIdx, m))
		}
		schedule[unsubIdx] = scheduleEntry{
			SessionID: schedule[unsubIdx].SessionID,
			Topics:    []string{newTopic},
			Messages:  newMsgs,
		}
	}

	// --- Phase 4: Missing consumer (delete, re-register, check ack position) ---

	t.Run("04_missing_consumer", func(t *testing.T) {
		targetIdx := 102
		s := schedule[targetIdx]
		if regResults[targetIdx].Status != http.StatusOK {
			t.Skipf("session %s not registered", s.SessionID)
		}
		// Publish a message before deleting the consumer.
		targetPrefix := strings.TrimSuffix(s.Topics[0], ".>")
		preSubject := targetPrefix + ".pre_delete"
		preAck, err := rig.harness.client.JS().Publish(preSubject, []byte("pre-delete"))
		if err != nil {
			t.Fatalf("publish pre-delete: %v", err)
		}

		// Delete the consumer.
		consumerName := fixedConsumerName(t, s.SessionID)
		js := rig.harness.client.JS()
		if err := js.DeleteConsumer(bus.Stream, consumerName); err != nil {
			t.Fatalf("delete consumer %s: %v", consumerName, err)
		}

		// Re-register.
		body := consumerRegistration(s.SessionID, "epoch-recovery", s.Topics...)
		rec := httptest.NewRecorder()
		rig.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("re-registration after consumer removal: %d %s", rec.Code, rec.Body.String())
		}

		// Publish a message after re-registration.
		postSubject := targetPrefix + ".post_delete"
		postAck, err := rig.harness.client.JS().Publish(postSubject, []byte("post-delete"))
		if err != nil {
			t.Fatalf("publish post-delete: %v", err)
		}

		// Pull the consumer and check ack positions.
		ctx := testwait.Context(t)
		pull, err := rig.consumers.Pull(ctx, s.SessionID, fixedConsumerName(t, s.SessionID))
		if err != nil {
			t.Fatalf("pull after recovery: %v", err)
		}
		pullCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		var receivedSeqs []uint64
		var receivedSubjects []string
		for {
			msg, err := pull.Next(pullCtx)
			if err != nil {
				break
			}
			receivedSeqs = append(receivedSeqs, msg.StreamSeq)
			receivedSubjects = append(receivedSubjects, msg.Subject)
			if err := msg.Ack(); err != nil {
				t.Errorf("ack seq %d: %v", msg.StreamSeq, err)
			}
		}
		pull.Stop()

		// The post-delete message MUST be received (the new consumer picks it up).
		hasPost := false
		for _, subj := range receivedSubjects {
			if subj == postSubject {
				hasPost = true
			}
		}
		if !hasPost {
			t.Errorf("post-delete message %s (seq %d) not received after recovery; got subjects %v",
				postSubject, postAck.Sequence, receivedSubjects)
		}

		// Also verify via ConsumerInfo that the ack floor is sane.
		info, err := rig.consumers.Info(ctx, s.SessionID)
		if err != nil {
			t.Errorf("consumer info after recovery: %v", err)
		} else {
			t.Logf("MISSING_CONSUMER: ack_floor_stream_seq=%d num_pending=%d",
				info.AckFloor.Stream, info.NumPending)
		}

		t.Logf("MISSING_CONSUMER: pre_seq=%d post_seq=%d received_seqs=%v received_subjects=%v consumer=%s has_post=%v",
			preAck.Sequence, postAck.Sequence, receivedSeqs, receivedSubjects, consumerName, hasPost)

		writeTraceFile(t, traceDir, "04-missing-consumer.json", map[string]any{
			"session":          s.SessionID,
			"consumer_name":    consumerName,
			"pre_delete_seq":   preAck.Sequence,
			"post_delete_seq":  postAck.Sequence,
			"received_seqs":    receivedSeqs,
			"received_subjects": receivedSubjects,
			"has_post_delete":  hasPost,
		})
	})

	// --- Phase 5: Publish messages to ALL sessions in the predetermined schedule ---
	// The same messages go to both arms regardless of per-arm registration results,
	// so the comparison measures the same workload.

	// deliveredSchedule is the full predetermined schedule.
	deliveredSchedule := schedule[:totalSessions]

	// sendTimes maps subject -> send time for latency calculation.
	sendTimes := make(map[string]time.Time)

	t.Run("05_publish", func(t *testing.T) {
		for _, s := range deliveredSchedule {
			for _, msg := range s.Messages {
				data := fmt.Sprintf("data:%s:%s", s.SessionID, msg)
				now := time.Now()
				if _, err := rig.harness.client.JS().Publish(msg, []byte(data)); err != nil {
					t.Fatalf("publish %s: %v", msg, err)
				}
				sendTimes[msg] = now
			}
		}
		t.Logf("PUBLISH: sent %d messages to %d sessions (predetermined schedule)",
			len(deliveredSchedule)*messagesEach, len(deliveredSchedule))

		writeTraceFile(t, traceDir, "05-publish.json", map[string]any{
			"messages_sent":        len(deliveredSchedule) * messagesEach,
			"delivered_sessions":   len(deliveredSchedule),
			"messages_per_session": messagesEach,
		})
	})

	// --- Phase 6: Pull consumers and build trace -------------------------

	var trace []traceEntry

	t.Run("06_pull_trace", func(t *testing.T) {
		ctx := testwait.Context(t)

		// Collect the indices of registered sessions so we can drain concurrently.
		var registered []int
		for i := range deliveredSchedule {
			if regResults[i].Status != http.StatusOK {
				continue
			}
			registered = append(registered, i)
		}

		// Concurrent drain: each goroutine pulls its consumer with a shared deadline.
		// A healthy consumer with 3 pending messages returns them in milliseconds; the
		// 10s bound is generous but avoids the 5s*1400 = 7000s serial trap.
		type sessionTrace struct {
			idx       int
			entries   []traceEntry
			err       error
			ackErrors int
		}
		results := make([]sessionTrace, len(registered))
		drainCtx, drainCancel := context.WithTimeout(ctx, 30*time.Second)
		defer drainCancel()

		var wg sync.WaitGroup
		for j, idx := range registered {
			wg.Add(1)
			go func(j, idx int) {
				defer wg.Done()
				s := deliveredSchedule[idx]
				consumerName := fixedConsumerName(t, s.SessionID)
				pull, err := rig.consumers.Pull(drainCtx, s.SessionID, consumerName)
				if err != nil {
					results[j] = sessionTrace{idx: idx, err: err}
					return
				}
				// Pull up to messagesEach+2 to catch trailing duplicates.
				pullCtx, cancel := context.WithTimeout(drainCtx, 10*time.Second)
				defer cancel()
				var entries []traceEntry
				var ackErrs int
				limit := messagesEach + 2
				for received := 0; received < limit; received++ {
					msg, err := pull.Next(pullCtx)
					if err != nil {
						break
					}
					recvTime := time.Now()
					sent := sendTimes[msg.Subject]
					var latencyMs int64
					if !sent.IsZero() {
						latencyMs = recvTime.Sub(sent).Milliseconds()
					}
					entries = append(entries, traceEntry{
						SessionID: s.SessionID,
						Subject:   msg.Subject,
						StreamSeq: msg.StreamSeq,
						RecvTime:  recvTime,
						SendTime:  sent,
						Data:      string(msg.Data),
						Latency:   latencyMs,
					})
					if err := msg.Ack(); err != nil {
						ackErrs++
					}
				}
				pull.Stop()
				results[j] = sessionTrace{idx: idx, entries: entries, ackErrors: ackErrs}
			}(j, idx)
		}
		wg.Wait()

		// Merge results into trace (order preserved by index).
		var totalAckErrors int
		for _, r := range results {
			if r.err != nil {
				t.Errorf("pull %s: %v", deliveredSchedule[r.idx].SessionID, r.err)
				continue
			}
			trace = append(trace, r.entries...)
			totalAckErrors += r.ackErrors
		}
		if totalAckErrors > 0 {
			t.Errorf("ACK errors across all sessions: %d", totalAckErrors)
		}

		t.Logf("TRACE: %d entries from %d registered sessions (of %d total), ack_errors=%d",
			len(trace), len(registered), len(deliveredSchedule), totalAckErrors)
		writeTraceFile(t, traceDir, "06-trace.json", trace)
	})

	// --- Phase 7: Check schedule against trace ---------------------------

	t.Run("07_check_schedule", func(t *testing.T) {
		result := checkSchedule(deliveredSchedule, trace)
		t.Logf("CHECK: %s", result)
		if !result.ok() {
			t.Errorf("schedule check failed: %s", result)
		}

		fullyDelivered, returningDelivered := deliveryVerdict(
			deliveredSchedule, trace, newOutcomes, retOutcomes, returningCount)
		t.Logf("DELIVERED: %d sessions fully delivered (all subjects, no duplicates, no extras), returning=%d",
			fullyDelivered, returningDelivered)

		writeTraceFile(t, traceDir, "07-schedule-check.json", map[string]any{
			"result":              result,
			"fully_delivered":     fullyDelivered,
			"returning_delivered": returningDelivered,
			"total_schedule":      len(deliveredSchedule),
			"trace_entries":       len(trace),
		})
	})

	// --- Phase 8: Fault injection ----------------------------------------

	t.Run("08_fault_empty_trace", func(t *testing.T) {
		result := checkSchedule(deliveredSchedule, nil)
		if result.ok() {
			t.Error("checkSchedule accepted an empty trace")
		}
		t.Logf("FAULT empty trace: %d missing", len(result.Missing))
		writeTraceFile(t, traceDir, "08-fault-empty.json", map[string]any{
			"accepted": result.ok(), "missing": len(result.Missing),
		})
	})

	t.Run("09_fault_missing_message", func(t *testing.T) {
		if len(trace) < 2 {
			t.Skip("trace too short")
		}
		removed := trace[1]
		faulted := make([]traceEntry, 0, len(trace)-1)
		faulted = append(faulted, trace[0])
		faulted = append(faulted, trace[2:]...)
		result := checkSchedule(deliveredSchedule, faulted)
		if result.ok() {
			t.Error("checkSchedule accepted a trace with a missing message")
		}
		if len(result.Missing) == 0 {
			t.Error("did not report the missing message")
		}
		t.Logf("FAULT missing message: %d missing (removed %s)", len(result.Missing), removed.Subject)
		writeTraceFile(t, traceDir, "09-fault-missing.json", map[string]any{
			"accepted": result.ok(), "missing": len(result.Missing), "removed": removed.Subject,
		})
	})

	t.Run("10_fault_duplicate", func(t *testing.T) {
		if len(trace) == 0 {
			t.Skip("no trace")
		}
		faulted := make([]traceEntry, 0, len(trace)+1)
		faulted = append(faulted, trace[0])
		faulted = append(faulted, trace...)
		result := checkSchedule(deliveredSchedule, faulted)
		if result.ok() {
			t.Error("checkSchedule accepted a trace with a duplicate")
		}
		if len(result.Duplicates) == 0 {
			t.Error("did not report the duplicate")
		}
		t.Logf("FAULT duplicate: %d duplicates", len(result.Duplicates))
		writeTraceFile(t, traceDir, "10-fault-duplicate.json", map[string]any{
			"accepted": result.ok(), "duplicates": len(result.Duplicates),
		})
	})

	t.Run("11_fault_swapped_recipients", func(t *testing.T) {
		if len(deliveredSchedule) < 2 || len(trace) < 6 {
			t.Skip("need 2+ sessions with messages")
		}
		// Find two entries from different sessions and swap their session IDs.
		faulted := make([]traceEntry, len(trace))
		copy(faulted, trace)
		idxA, idxB := -1, -1
		for i, e := range faulted {
			if idxA < 0 {
				idxA = i
				continue
			}
			if e.SessionID != faulted[idxA].SessionID {
				idxB = i
				break
			}
		}
		if idxB < 0 {
			t.Skip("all trace entries from same session")
		}
		// Swap: put A's message into B's session and B's message into A's session.
		faulted[idxA].SessionID, faulted[idxB].SessionID = faulted[idxB].SessionID, faulted[idxA].SessionID
		result := checkSchedule(deliveredSchedule, faulted)
		if result.ok() {
			t.Error("checkSchedule accepted a trace with swapped recipients")
		}
		if len(result.WrongRecipient) == 0 {
			t.Error("did not report wrong recipient")
		}
		t.Logf("FAULT swapped recipients: %d wrong-recipient entries", len(result.WrongRecipient))
		writeTraceFile(t, traceDir, "11-fault-swapped.json", map[string]any{
			"accepted": result.ok(), "wrong_recipient": len(result.WrongRecipient),
		})
	})

	t.Run("12_fault_stale_filter", func(t *testing.T) {
		if len(deliveredSchedule) == 0 {
			t.Skip("no sessions")
		}
		faulted := make([]traceEntry, len(trace))
		copy(faulted, trace)
		faulted = append(faulted, traceEntry{
			SessionID: deliveredSchedule[0].SessionID,
			Subject:   "notifications.dispatch.issue.STALE9999.msg0",
			StreamSeq: 999999,
			RecvTime:  time.Now(),
			Data:      "stale-filter-test",
		})
		result := checkSchedule(deliveredSchedule, faulted)
		if result.ok() {
			t.Error("checkSchedule accepted a trace with a stale/unknown subject")
		}
		t.Logf("FAULT stale filter: %d extra", len(result.ExtraMessages))
		writeTraceFile(t, traceDir, "12-fault-stale.json", map[string]any{
			"accepted": result.ok(), "extra": len(result.ExtraMessages),
		})
	})

	t.Run("13_fault_owner_mutation", func(t *testing.T) {
		if len(deliveredSchedule) < 2 || len(trace) == 0 {
			t.Skip("need 2+ sessions")
		}
		// Assign all of session A's messages to session B (ownership mutation).
		faulted := make([]traceEntry, len(trace))
		copy(faulted, trace)
		sessionA := deliveredSchedule[0].SessionID
		sessionB := deliveredSchedule[1].SessionID
		for i := range faulted {
			if faulted[i].SessionID == sessionA {
				faulted[i].SessionID = sessionB
			}
		}
		result := checkSchedule(deliveredSchedule, faulted)
		if result.ok() {
			t.Error("checkSchedule accepted a trace with owner mutation")
		}
		wrongCount := len(result.WrongRecipient)
		missingCount := len(result.Missing)
		t.Logf("FAULT owner mutation: %d wrong-recipient, %d missing (A=%s -> B=%s)",
			wrongCount, missingCount, sessionA, sessionB)
		writeTraceFile(t, traceDir, "13-fault-owner.json", map[string]any{
			"accepted":        result.ok(),
			"wrong_recipient": wrongCount,
			"missing":         missingCount,
			"session_a":       sessionA,
			"session_b":       sessionB,
		})
	})

	t.Run("14_fault_false_confirmation", func(t *testing.T) {
		if len(deliveredSchedule) == 0 {
			t.Skip("no sessions")
		}
		// Add entries for a session that does NOT exist in the schedule.
		// This simulates a consumer that was never registered reporting messages.
		faulted := make([]traceEntry, len(trace))
		copy(faulted, trace)
		faulted = append(faulted, traceEntry{
			SessionID: "ses_load_phantom",
			Subject:   "notifications.dispatch.issue.LOADPHANTOM.msg0",
			StreamSeq: 888888,
			RecvTime:  time.Now(),
			Data:      "false-confirmation",
		})
		result := checkSchedule(deliveredSchedule, faulted)
		if result.ok() {
			t.Error("checkSchedule accepted a trace with a false confirmation (phantom session)")
		}
		t.Logf("FAULT false confirmation: %d extra", len(result.ExtraMessages))
		writeTraceFile(t, traceDir, "14-fault-false-confirm.json", map[string]any{
			"accepted": result.ok(), "extra": len(result.ExtraMessages),
		})
	})

	t.Run("14b_fault_triple_plus_foreign_extra", func(t *testing.T) {
		if len(deliveredSchedule) < 2 || len(trace) < messagesEach {
			t.Skip("need 2+ sessions with messages")
		}
		// A session that received its full triple PLUS an extra message from
		// another session should NOT pass checkSchedule (wrong recipient) and
		// should NOT count as fully delivered.
		faulted := make([]traceEntry, len(trace))
		copy(faulted, trace)
		// Find the first message of session B and duplicate it into session A's consumer.
		sessionA := deliveredSchedule[0].SessionID
		var foreignSubject string
		for _, s := range deliveredSchedule[1:] {
			if len(s.Messages) > 0 {
				foreignSubject = s.Messages[0]
				break
			}
		}
		if foreignSubject == "" {
			t.Skip("no foreign message to inject")
		}
		faulted = append(faulted, traceEntry{
			SessionID: sessionA,
			Subject:   foreignSubject,
			StreamSeq: 777777,
			RecvTime:  time.Now(),
			Data:      "foreign-extra",
		})
		result := checkSchedule(deliveredSchedule, faulted)
		if result.ok() {
			t.Error("checkSchedule accepted a trace with a complete triple plus a foreign extra")
		}
		if len(result.WrongRecipient) == 0 {
			t.Error("did not report wrong recipient for the foreign extra")
		}
		t.Logf("FAULT triple+foreign: wrong_recipient=%d extra=%d", len(result.WrongRecipient), len(result.ExtraMessages))
		writeTraceFile(t, traceDir, "14b-fault-triple-foreign.json", map[string]any{
			"accepted":        result.ok(),
			"wrong_recipient": len(result.WrongRecipient),
			"extra":           len(result.ExtraMessages),
			"foreign_subject": foreignSubject,
		})
	})

	// --- Phase 9: Ownership verification ---------------------------------

	t.Run("15_ownership", func(t *testing.T) {
		ownerOK, ownerMismatch, ownerMissing := 0, 0, 0
		// Only check ownership for sessions that registered successfully.
		for i, s := range deliveredSchedule {
			if regResults[i].Status != http.StatusOK {
				continue // consumer was never created
			}
			info, err := rig.consumers.Info(testwait.Context(t), s.SessionID)
			if err != nil || info == nil {
				ownerMissing++
				t.Errorf("ownership: consumer for %s missing or unreadable: %v", s.SessionID, err)
				continue
			}
			want := fixedConsumerName(t, s.SessionID)
			if info.Config.Durable != want {
				t.Errorf("ownership: %s has durable %q, want %q", s.SessionID, info.Config.Durable, want)
				ownerMismatch++
			} else {
				ownerOK++
			}
		}
		t.Logf("OWNERSHIP: ok=%d mismatch=%d missing=%d", ownerOK, ownerMismatch, ownerMissing)
		if ownerMismatch > 0 {
			t.Errorf("%d ownership mismatches", ownerMismatch)
		}
		if ownerMissing > 0 {
			t.Errorf("%d ownership missing", ownerMissing)
		}
		writeTraceFile(t, traceDir, "15-ownership.json", map[string]any{
			"ok": ownerOK, "mismatch": ownerMismatch, "missing": ownerMissing,
		})
	})

	// --- Phase 10: Step timing (parse individual step durations) ----------

	t.Run("16_step_timing", func(t *testing.T) {
		logs := rig.harness.logs.String()
		type stepTimingJSON struct {
			Msg       string  `json:"msg"`
			SessionID string  `json:"session_id"`
			Outcome   string  `json:"outcome"`
			MarkerMs  float64 `json:"marker_ms"`
			StreamMs  float64 `json:"stream_ms"`
			LockMs    float64 `json:"lock_ms"`
			PrepareMs float64 `json:"prepare_ms"`
			TotalMs   float64 `json:"total_ms"`
		}
		type stepTiming struct {
			Session   string  `json:"session"`
			Outcome   string  `json:"outcome"`
			MarkerMs  float64 `json:"marker_ms"`
			StreamMs  float64 `json:"stream_ms"`
			LockMs    float64 `json:"lock_ms"`
			PrepareMs float64 `json:"prepare_ms"`
			TotalMs   float64 `json:"total_ms"`
		}
		var timings []stepTiming
		for _, line := range strings.Split(logs, "\n") {
			if !strings.Contains(line, "registration step times") {
				continue
			}
			var raw stepTimingJSON
			if err := json.Unmarshal([]byte(line), &raw); err != nil {
				continue
			}
			timings = append(timings, stepTiming{
				Session:   raw.SessionID,
				Outcome:   raw.Outcome,
				MarkerMs:  raw.MarkerMs,
				StreamMs:  raw.StreamMs,
				LockMs:    raw.LockMs,
				PrepareMs: raw.PrepareMs,
				TotalMs:   raw.TotalMs,
			})
		}
		t.Logf("STEP_TIMING: %d entries", len(timings))

		// Compute per-step aggregates.
		if len(timings) > 0 {
			var sumMarker, sumStream, sumLock, sumPrep, sumTotal float64
			var maxMarker, maxStream, maxLock, maxPrep, maxTotal float64
			for _, st := range timings {
				sumMarker += st.MarkerMs
				sumStream += st.StreamMs
				sumLock += st.LockMs
				sumPrep += st.PrepareMs
				sumTotal += st.TotalMs
				if st.MarkerMs > maxMarker { maxMarker = st.MarkerMs }
				if st.StreamMs > maxStream { maxStream = st.StreamMs }
				if st.LockMs > maxLock { maxLock = st.LockMs }
				if st.PrepareMs > maxPrep { maxPrep = st.PrepareMs }
				if st.TotalMs > maxTotal { maxTotal = st.TotalMs }
			}
			n := float64(len(timings))
			t.Logf("STEP_TIMING MEANS: marker=%.2fms stream=%.2fms lock=%.2fms prepare=%.2fms total=%.2fms",
				sumMarker/n, sumStream/n, sumLock/n, sumPrep/n, sumTotal/n)
			t.Logf("STEP_TIMING MAXES: marker=%.2fms stream=%.2fms lock=%.2fms prepare=%.2fms total=%.2fms",
				maxMarker, maxStream, maxLock, maxPrep, maxTotal)

			writeTraceFile(t, traceDir, "16-step-timing.json", map[string]any{
				"count":       len(timings),
				"entries":     timings,
				"mean_marker": sumMarker / n,
				"mean_stream": sumStream / n,
				"mean_lock":   sumLock / n,
				"mean_prep":   sumPrep / n,
				"mean_total":  sumTotal / n,
				"max_marker":  maxMarker,
				"max_stream":  maxStream,
				"max_lock":    maxLock,
				"max_prep":    maxPrep,
				"max_total":   maxTotal,
			})
		} else {
			writeTraceFile(t, traceDir, "16-step-timing.json", map[string]any{
				"count": 0,
				"note":  "no step timing lines (expected on baseline)",
			})
		}
	})

	// --- Phase 11: Send-to-receive latencies and per-attempt durations ---

	t.Run("17_latencies_and_durations", func(t *testing.T) {
		// Send-to-receive latencies from trace.
		var latencies []int64
		for _, e := range trace {
			if e.Latency > 0 {
				latencies = append(latencies, e.Latency)
			}
		}
		insertionSort(latencies)
		var lp50, lp95, lp99, lmax int64
		if n := len(latencies); n > 0 {
			lp50 = latencies[n/2]
			lp95 = latencies[n*95/100]
			lp99 = latencies[n*99/100]
			lmax = latencies[n-1]
		}
		t.Logf("LATENCY (send-to-receive): p50=%dms p95=%dms p99=%dms max=%dms (n=%d)",
			lp50, lp95, lp99, lmax, len(latencies))

		// Per-attempt registration durations (new).
		var newDurations []int64
		for _, r := range regResults {
			if r.Duration > 0 {
				newDurations = append(newDurations, r.Duration.Milliseconds())
			}
		}
		insertionSort(newDurations)
		var np50, np95, np99, nmax int64
		if n := len(newDurations); n > 0 {
			np50 = newDurations[n/2]
			np95 = newDurations[n*95/100]
			np99 = newDurations[n*99/100]
			nmax = newDurations[n-1]
		}

		// Per-attempt registration durations (returning).
		var retDurations []int64
		for _, r := range retResults {
			if r.Duration > 0 {
				retDurations = append(retDurations, r.Duration.Milliseconds())
			}
		}
		insertionSort(retDurations)
		var rp50, rp95, rp99, rmax int64
		if n := len(retDurations); n > 0 {
			rp50 = retDurations[n/2]
			rp95 = retDurations[n*95/100]
			rp99 = retDurations[n*99/100]
			rmax = retDurations[n-1]
		}

		t.Logf("DURATION new: p50=%dms p95=%dms p99=%dms max=%dms (n=%d)",
			np50, np95, np99, nmax, len(newDurations))
		t.Logf("DURATION returning: p50=%dms p95=%dms p99=%dms max=%dms (n=%d)",
			rp50, rp95, rp99, rmax, len(retDurations))

		writeTraceFile(t, traceDir, "17-latencies.json", map[string]any{
			"send_to_receive": map[string]any{
				"count": len(latencies), "p50_ms": lp50, "p95_ms": lp95, "p99_ms": lp99, "max_ms": lmax,
			},
			"registration_new": map[string]any{
				"count": len(newDurations), "p50_ms": np50, "p95_ms": np95, "p99_ms": np99, "max_ms": nmax,
			},
			"registration_returning": map[string]any{
				"count": len(retDurations), "p50_ms": rp50, "p95_ms": rp95, "p99_ms": rp99, "max_ms": rmax,
			},
		})
	})

	// --- Phase 12: Joint summary (new vs returning, failures) ------------

	t.Run("18_summary", func(t *testing.T) {
		// New registrations.
		var newAccepted, newInBudget, newBusUn, newCE, newOther int
		for _, r := range regResults {
			switch {
			case r.Status == http.StatusOK && r.InBudget:
				newAccepted++
				newInBudget++
			case r.Status == http.StatusOK:
				newAccepted++
			case r.BusUn:
				newBusUn++
			case r.Reason == "consumer_error":
				newCE++
			default:
				newOther++
			}
		}

		// Returning registrations.
		var retAccepted, retInBudget, retBusUn, retCE, retOther int
		for _, r := range retResults {
			switch {
			case r.Status == http.StatusOK && r.InBudget:
				retAccepted++
				retInBudget++
			case r.Status == http.StatusOK:
				retAccepted++
			case r.BusUn:
				retBusUn++
			case r.Reason == "consumer_error":
				retCE++
			default:
				retOther++
			}
		}

		// Fully delivered: same counter as phase 7 (deliveryVerdict).
		fullyDelivered, returningDelivered := deliveryVerdict(
			deliveredSchedule, trace, newOutcomes, retOutcomes, returningCount)

		summary := map[string]any{
			"gomaxprocs": runtime.GOMAXPROCS(0),
			"new": map[string]any{
				"total": totalSessions, "accepted": newAccepted, "in_budget": newInBudget,
				"bus_unanswered": newBusUn, "consumer_error": newCE, "other": newOther,
			},
			"returning": map[string]any{
				"total": returningCount, "accepted": retAccepted, "in_budget": retInBudget,
				"bus_unanswered": retBusUn, "consumer_error": retCE, "other": retOther,
			},
			"fully_delivered":      fullyDelivered,
			"returning_delivered":  returningDelivered,
			"total_schedule":       len(deliveredSchedule),
		}
		t.Logf("SUMMARY: %+v", summary)

		writeTraceFile(t, traceDir, "18-summary.json", summary)
	})
}

func insertionSort(a []int64) {
	for i := 1; i < len(a); i++ {
		for j := i; j > 0 && a[j] < a[j-1]; j-- {
			a[j], a[j-1] = a[j-1], a[j]
		}
	}
}

func writeTraceFile(t *testing.T, dir, name string, data any) {
	t.Helper()
	b, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		t.Errorf("marshal trace %s: %v", name, err)
		return
	}
	path := dir + "/" + name
	if err := os.WriteFile(path, b, 0644); err != nil {
		t.Errorf("write trace %s: %v", path, err)
	}
}

// --- Cheap controls: no NATS required ---

// TestExecutorNoBarrier proves executeSchedule has no per-batch serialization.
// It uses scaled durations (10ms burst interval, 100ms returning delay) and a
// deliberately blocked first send.  Burst 2 and the matching returning call
// must both start while the first send is blocked.
func TestExecutorNoBarrier(t *testing.T) {
	const (
		totalSessions  = 30 // 3 bursts of 10
		batchSize      = 10
		returningCount = 5
		burstInterval  = 10 * time.Millisecond
		retDelay       = 100 * time.Millisecond
		blockDuration  = 300 * time.Millisecond // first call blocks for this long
	)

	// Record which calls started before the block releases.
	var mu sync.Mutex
	started := make(map[string]time.Time) // "new-N" or "ret-N" -> start time
	blockCh := make(chan struct{})

	// Build calls: 30 new + 5 returning.
	var calls []scheduledCall
	for i := range totalSessions {
		burstIdx := i / batchSize
		offset := time.Duration(burstIdx) * burstInterval
		calls = append(calls, scheduledCall{
			Offset:    offset,
			SessionID: fmt.Sprintf("s%03d", i),
			Epoch:     "e1",
			Topics:    []string{fmt.Sprintf("t%03d", i)},
			IsNew:     true,
		})
	}
	for i := range returningCount {
		burstIdx := i / batchSize
		firstOffset := time.Duration(burstIdx) * burstInterval
		calls = append(calls, scheduledCall{
			Offset:    firstOffset + retDelay,
			SessionID: fmt.Sprintf("s%03d", i),
			Epoch:     "e1",
			Topics:    []string{fmt.Sprintf("t%03d", i)},
			IsNew:     false,
		})
	}

	handler := func(sessionID, epoch string, _ []string) (int, string) {
		mu.Lock()
		// First call for this sessionID is "new", second is "ret".
		newLabel := "new-" + sessionID
		retLabel := "ret-" + sessionID
		label := newLabel
		if _, seen := started[newLabel]; seen {
			label = retLabel
		}
		started[label] = time.Now()
		isBlocked := sessionID == "s000" && label == newLabel
		mu.Unlock()

		// Block the very first call (s000 new).
		if isBlocked {
			<-blockCh
		}
		return http.StatusOK, ""
	}

	// Release the block after blockDuration.
	go func() {
		time.Sleep(blockDuration)
		close(blockCh)
	}()

	outcomes := executeSchedule(calls, 5*time.Second, handler)
	if len(outcomes) != totalSessions+returningCount {
		t.Fatalf("expected %d outcomes, got %d", totalSessions+returningCount, len(outcomes))
	}

	mu.Lock()
	defer mu.Unlock()

	// Burst 2 (s020-s029) should have started before blockDuration elapsed.
	// Its planned offset is 2*10ms=20ms, well before 300ms block.
	for i := 20; i < 30; i++ {
		label := fmt.Sprintf("new-s%03d", i)
		startTime, ok := started[label]
		if !ok {
			t.Errorf("burst 2 session %s never started", label)
			continue
		}
		// The first call started at approximately T0.  If burst 2 started
		// within blockDuration of the first call, it was not blocked.
		firstStart := started["new-s000"]
		elapsed := startTime.Sub(firstStart)
		if elapsed >= blockDuration {
			t.Errorf("burst 2 %s started %s after first call (>= block %s): serialized",
				label, elapsed, blockDuration)
		}
	}

	// Returning calls for s000-s004 should have started before blockDuration.
	// Their planned offset is 0 + 100ms = 100ms, well before 300ms block.
	for i := range returningCount {
		label := fmt.Sprintf("ret-s%03d", i)
		startTime, ok := started[label]
		if !ok {
			t.Errorf("returning session %s never started", label)
			continue
		}
		firstStart := started["new-s000"]
		elapsed := startTime.Sub(firstStart)
		if elapsed >= blockDuration {
			t.Errorf("returning %s started %s after first call (>= block %s): serialized",
				label, elapsed, blockDuration)
		}
	}

	t.Logf("executor no-barrier: %d calls completed, burst 2 and returning started during block",
		len(outcomes))
}

// TestExecutorWithBarrier proves the old per-batch WaitGroup barrier IS
// detectable: when bursts are serialized, burst 2 does NOT start until the
// blocked first send completes.
func TestExecutorWithBarrier(t *testing.T) {
	const (
		totalSessions = 30
		batchSize     = 10
		blockDuration = 200 * time.Millisecond
	)

	var mu sync.Mutex
	started := make(map[string]time.Time)
	blockCh := make(chan struct{})

	type call struct {
		SessionID string
		Batch     int
	}
	var calls []call
	for i := range totalSessions {
		calls = append(calls, call{SessionID: fmt.Sprintf("s%03d", i), Batch: i / batchSize})
	}

	handler := func(sessionID string) {
		mu.Lock()
		started[sessionID] = time.Now()
		isBlocked := sessionID == "s000"
		mu.Unlock()
		if isBlocked {
			<-blockCh
		}
	}

	go func() {
		time.Sleep(blockDuration)
		close(blockCh)
	}()

	// Simulate old per-batch barrier: each batch waits for all calls to finish.
	for batch := 0; batch < totalSessions; batch += batchSize {
		end := min(batch+batchSize, totalSessions)
		var wg sync.WaitGroup
		for i := batch; i < end; i++ {
			wg.Add(1)
			go func(c call) {
				defer wg.Done()
				handler(c.SessionID)
			}(calls[i])
		}
		wg.Wait() // barrier: batch 1 cannot start until batch 0 finishes
	}

	mu.Lock()
	defer mu.Unlock()

	// Burst 2 (s020) should NOT have started until after blockDuration,
	// because batch 0 (containing s000 blocked call) holds the barrier.
	firstStart := started["s000"]
	burst2Start := started["s020"]
	elapsed := burst2Start.Sub(firstStart)
	if elapsed < blockDuration {
		t.Errorf("with barrier, burst 2 started %s after first call (< block %s): barrier not working",
			elapsed, blockDuration)
	} else {
		t.Logf("with barrier: burst 2 started %s after first call (>= block %s): barrier confirmed",
			elapsed, blockDuration)
	}
}

// TestVerdictRejectsExtras proves deliveryVerdict rejects:
// (a) a session with a complete triple plus a foreign extra
// (b) a session with a duplicate message
// (c) a session receiving a wrong-payload (unexpected subject)
func TestVerdictRejectsExtras(t *testing.T) {
	schedule := []scheduleEntry{
		{SessionID: "A", Messages: []string{"A.1", "A.2", "A.3"}},
		{SessionID: "B", Messages: []string{"B.1", "B.2", "B.3"}},
	}
	// Outcomes: both sessions accepted and in budget.
	newOutcomes := []callOutcome{
		{regResult: regResult{SessionID: "A", Status: http.StatusOK, InBudget: true, IsNew: true}},
		{regResult: regResult{SessionID: "B", Status: http.StatusOK, InBudget: true, IsNew: true}},
	}

	t.Run("clean_triple_accepted", func(t *testing.T) {
		trace := []traceEntry{
			{SessionID: "A", Subject: "A.1", Data: "data:A:A.1"}, {SessionID: "A", Subject: "A.2", Data: "data:A:A.2"}, {SessionID: "A", Subject: "A.3", Data: "data:A:A.3"},
			{SessionID: "B", Subject: "B.1", Data: "data:B:B.1"}, {SessionID: "B", Subject: "B.2", Data: "data:B:B.2"}, {SessionID: "B", Subject: "B.3", Data: "data:B:B.3"},
		}
		fd, rd := deliveryVerdict(schedule, trace, newOutcomes, nil, 0)
		if fd != 2 {
			t.Errorf("clean triple: want 2 delivered, got %d", fd)
		}
		if rd != 0 {
			t.Errorf("clean triple: want 0 returning delivered, got %d", rd)
		}
	})

	t.Run("triple_plus_foreign_rejected", func(t *testing.T) {
		// Session A gets its 3 correct messages PLUS one of B's.
		trace := []traceEntry{
			{SessionID: "A", Subject: "A.1", Data: "data:A:A.1"}, {SessionID: "A", Subject: "A.2", Data: "data:A:A.2"}, {SessionID: "A", Subject: "A.3", Data: "data:A:A.3"},
			{SessionID: "A", Subject: "B.1", Data: "data:B:B.1"}, // foreign extra
			{SessionID: "B", Subject: "B.1", Data: "data:B:B.1"}, {SessionID: "B", Subject: "B.2", Data: "data:B:B.2"}, {SessionID: "B", Subject: "B.3", Data: "data:B:B.3"},
		}
		fd, _ := deliveryVerdict(schedule, trace, newOutcomes, nil, 0)
		if fd != 1 {
			t.Errorf("triple+foreign: want 1 delivered (B only), got %d", fd)
		}
	})

	t.Run("duplicate_rejected", func(t *testing.T) {
		// Session A gets A.1 twice.
		trace := []traceEntry{
			{SessionID: "A", Subject: "A.1", Data: "data:A:A.1"}, {SessionID: "A", Subject: "A.1", Data: "data:A:A.1"}, {SessionID: "A", Subject: "A.2", Data: "data:A:A.2"}, {SessionID: "A", Subject: "A.3", Data: "data:A:A.3"},
			{SessionID: "B", Subject: "B.1", Data: "data:B:B.1"}, {SessionID: "B", Subject: "B.2", Data: "data:B:B.2"}, {SessionID: "B", Subject: "B.3", Data: "data:B:B.3"},
		}
		fd, _ := deliveryVerdict(schedule, trace, newOutcomes, nil, 0)
		if fd != 1 {
			t.Errorf("duplicate: want 1 delivered (B only), got %d", fd)
		}
	})

	t.Run("wrong_subject_rejected", func(t *testing.T) {
		// Session A gets an unexpected subject instead of A.3.
		trace := []traceEntry{
			{SessionID: "A", Subject: "A.1", Data: "data:A:A.1"}, {SessionID: "A", Subject: "A.2", Data: "data:A:A.2"}, {SessionID: "A", Subject: "A.WRONG", Data: "data:A:A.WRONG"},
			{SessionID: "B", Subject: "B.1", Data: "data:B:B.1"}, {SessionID: "B", Subject: "B.2", Data: "data:B:B.2"}, {SessionID: "B", Subject: "B.3", Data: "data:B:B.3"},
		}
		fd, _ := deliveryVerdict(schedule, trace, newOutcomes, nil, 0)
		if fd != 1 {
			t.Errorf("wrong subject: want 1 delivered (B only), got %d", fd)
		}
	})

	t.Run("returning_requires_ret_outcome", func(t *testing.T) {
		// Session A is returning (index 0 < returningCount=1) but no retOutcome.
		trace := []traceEntry{
			{SessionID: "A", Subject: "A.1", Data: "data:A:A.1"}, {SessionID: "A", Subject: "A.2", Data: "data:A:A.2"}, {SessionID: "A", Subject: "A.3", Data: "data:A:A.3"},
			{SessionID: "B", Subject: "B.1", Data: "data:B:B.1"}, {SessionID: "B", Subject: "B.2", Data: "data:B:B.2"}, {SessionID: "B", Subject: "B.3", Data: "data:B:B.3"},
		}
		fd, rd := deliveryVerdict(schedule, trace, newOutcomes, nil, 1)
		if fd != 1 {
			t.Errorf("returning without outcome: want 1 delivered (B only), got %d", fd)
		}
		if rd != 0 {
			t.Errorf("returning without outcome: want 0 returning, got %d", rd)
		}
	})

	t.Run("returning_accepted_with_ret_outcome", func(t *testing.T) {
		trace := []traceEntry{
			{SessionID: "A", Subject: "A.1", Data: "data:A:A.1"}, {SessionID: "A", Subject: "A.2", Data: "data:A:A.2"}, {SessionID: "A", Subject: "A.3", Data: "data:A:A.3"},
			{SessionID: "B", Subject: "B.1", Data: "data:B:B.1"}, {SessionID: "B", Subject: "B.2", Data: "data:B:B.2"}, {SessionID: "B", Subject: "B.3", Data: "data:B:B.3"},
		}
		retOutcomes := []callOutcome{
			{regResult: regResult{SessionID: "A", Status: http.StatusOK, InBudget: true, IsNew: false}},
		}
		fd, rd := deliveryVerdict(schedule, trace, newOutcomes, retOutcomes, 1)
		if fd != 2 {
			t.Errorf("returning with outcome: want 2 delivered, got %d", fd)
		}
		if rd != 1 {
			t.Errorf("returning with outcome: want 1 returning, got %d", rd)
		}
	})
}

// TestVerdictPayloadGap proves the CURRENT verdict accepts a trace with
// correct subjects but wrong payloads, then after the fix, proves it rejects.
func TestVerdictPayloadGap(t *testing.T) {
	schedule := []scheduleEntry{
		{SessionID: "A", Messages: []string{"A.1", "A.2", "A.3"}},
		{SessionID: "B", Messages: []string{"B.1", "B.2", "B.3"}},
	}
	newOutcomes := []callOutcome{
		{regResult: regResult{SessionID: "A", Status: http.StatusOK, InBudget: true, IsNew: true}},
		{regResult: regResult{SessionID: "B", Status: http.StatusOK, InBudget: true, IsNew: true}},
	}

	t.Run("correct_payload_accepted", func(t *testing.T) {
		// All subjects AND payloads correct.
		trace := []traceEntry{
			{SessionID: "A", Subject: "A.1", Data: "data:A:A.1"},
			{SessionID: "A", Subject: "A.2", Data: "data:A:A.2"},
			{SessionID: "A", Subject: "A.3", Data: "data:A:A.3"},
			{SessionID: "B", Subject: "B.1", Data: "data:B:B.1"},
			{SessionID: "B", Subject: "B.2", Data: "data:B:B.2"},
			{SessionID: "B", Subject: "B.3", Data: "data:B:B.3"},
		}
		fd, _ := deliveryVerdict(schedule, trace, newOutcomes, nil, 0)
		if fd != 2 {
			t.Errorf("correct payload: want 2 delivered, got %d", fd)
		}
	})

	t.Run("swapped_payload_rejected", func(t *testing.T) {
		// All subjects correct, but A.3's payload says it belongs to B.
		trace := []traceEntry{
			{SessionID: "A", Subject: "A.1", Data: "data:A:A.1"},
			{SessionID: "A", Subject: "A.2", Data: "data:A:A.2"},
			{SessionID: "A", Subject: "A.3", Data: "data:B:A.3"}, // wrong payload: says B, not A
			{SessionID: "B", Subject: "B.1", Data: "data:B:B.1"},
			{SessionID: "B", Subject: "B.2", Data: "data:B:B.2"},
			{SessionID: "B", Subject: "B.3", Data: "data:B:B.3"},
		}
		fd, _ := deliveryVerdict(schedule, trace, newOutcomes, nil, 0)
		if fd != 1 {
			t.Errorf("swapped payload: want 1 delivered (B only), got %d", fd)
		}
	})

	t.Run("empty_payload_is_payload_loss", func(t *testing.T) {
		// Empty Data where the publisher sent "data:A:A.1" is payload loss.
		trace := []traceEntry{
			{SessionID: "A", Subject: "A.1"},
			{SessionID: "A", Subject: "A.2"},
			{SessionID: "A", Subject: "A.3"},
			{SessionID: "B", Subject: "B.1", Data: "data:B:B.1"},
			{SessionID: "B", Subject: "B.2", Data: "data:B:B.2"},
			{SessionID: "B", Subject: "B.3", Data: "data:B:B.3"},
		}
		fd, _ := deliveryVerdict(schedule, trace, newOutcomes, nil, 0)
		if fd != 1 {
			t.Errorf("empty payload (loss): want 1 delivered (B only), got %d", fd)
		}
	})

	t.Run("deleted_single_payload_rejected", func(t *testing.T) {
		// All subjects correct, A.1 and A.2 have correct payload, but A.3's
		// payload was deleted (empty string).  This is payload loss on one message.
		trace := []traceEntry{
			{SessionID: "A", Subject: "A.1", Data: "data:A:A.1"},
			{SessionID: "A", Subject: "A.2", Data: "data:A:A.2"},
			{SessionID: "A", Subject: "A.3", Data: ""},             // deleted payload
			{SessionID: "B", Subject: "B.1", Data: "data:B:B.1"},
			{SessionID: "B", Subject: "B.2", Data: "data:B:B.2"},
			{SessionID: "B", Subject: "B.3", Data: "data:B:B.3"},
		}
		fd, _ := deliveryVerdict(schedule, trace, newOutcomes, nil, 0)
		if fd != 1 {
			t.Errorf("deleted payload: want 1 delivered (B only), got %d", fd)
		}
	})
}
