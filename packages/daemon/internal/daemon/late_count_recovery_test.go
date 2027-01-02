package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestDeliveredEndRecoveryCountsAnotherIssueWhenTheFirstTimesOut(t *testing.T) {
	t.Parallel()
	board := startScratchDispatchOn(t, scratchDispatchOptions{})
	r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), board, 2, config.Project{}, func(r *ownerStepsRig) {
		r.tune = func(o *overrides) { o.outboxSweep = 20 * time.Millisecond }
	})
	first := seedDeliveredRecoveryCount(t, r, r.issues[0].key, "105d47c9-89ee-55be-8799-b8af898d4e20", "fixture/slow", 7)
	second := seedDeliveredRecoveryCount(t, r, r.issues[1].key, "205d47c9-89ee-55be-8799-b8af898d4e20", "fixture/healthy", 3)
	r.heldOutbox.hold(first.Issue, record.OutboxKindStepRecord)
	r.heldOutbox.hold(second.Issue, record.OutboxKindStepRecord)
	legacy, err := store.ReadOnly(t.Context(), r.st.Pool(), "read the legacy counts in recovery order", func(ctx context.Context, tx pgx.Tx) ([]record.LateCount, error) {
		return record.NewStore().LegacyLateCounts(ctx, tx, r.cfg.Project)
	})
	if err != nil || len(legacy) != 2 || legacy[0].Record.ID != first.Record.ID || legacy[1].Record.ID != second.Record.ID {
		t.Fatalf("recovery order = %+v, error %v, want %s before %s", legacy, err, first.Record.ID, second.Record.ID)
	}
	reader := &deadlineStepEndReader{
		HTTPClient: dispatch.New(board.base, api.DaemonAPIVersion(), dispatch.BearerTransport(board.token, nil)),
		heldIssue:  first.Issue,
		entered:    make(chan context.Context, 1),
	}
	recovery := &workflowRuntime{pool: r.st.Pool(), dispatch: reader, dispatchProject: r.cfg.Project, log: quietLogger(),
		engine: workflow.New(r.records, engineConfig(r.cfg, "", nil), quietLogger(), workflowtest.Core)}
	finished := make(chan error, 1)
	go func() { finished <- recovery.recoverDeliveredLateCounts(t.Context(), t.Context(), false) }()
	blocked := testwait.Receive(t, "the first issue's step read to take the recovery deadline", reader.entered)
	event, applied := eventProgressTitle(r, second.Issue, "Issue event reaches the daemon during timed-out end recovery")
	if err := testwait.ReceiveWithin(t, 2*time.Second, "the second issue's event to apply", "the first issue's end read is still held", applied); err != nil {
		t.Fatal(err)
	}
	waitEventProgress(r, &eventProgressRequest{}, blocked, event)
	if err := testwait.ReceiveWithin(t, keepFinalBound+5*time.Second, "the recovery pass to end", "the first issue consumes its entire read deadline", finished); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the stalled issue returned %v, want its read deadline", err)
	}
	if got := second.amendments(t, r); len(got) == 0 {
		t.Fatalf("first issue %s exhausted its end read; second issue %s still has %d pending rows and no amendment for launch 2", first.Issue, second.Issue, second.pending(t, r))
	}
	second.requireAmendment(t, r, 3)
	if first.pending(t, r) != 1 || len(first.amendments(t, r)) != 0 || first.step(t, r).Answers != nil {
		t.Fatalf("the first issue's timeout must keep its exact pending row and unknown answers: %+v", first.step(t, r))
	}
	r.heldOutbox.release(second.Issue)
	want := []stepAnswerRead{{Model: second.model, Calls: 3}}
	testwait.WithinPolling(t, 5*time.Second, 20*time.Millisecond, "Dispatch to show the second issue's three-call correction", func() bool {
		got := second.step(t, r)
		return got.Answers != nil && slices.Equal(*got.Answers, want)
	})
	testwait.Eventually(t, "the amendment to leave the outbox", func() bool { return len(second.amendments(t, r)) == 0 })
	r.heldOutbox.hold(second.Issue, record.OutboxKindStepRecord)
	r.restart()
	if second.pending(t, r) != 0 || len(second.amendments(t, r)) != 0 {
		t.Fatal("replay restored the settled row or queued another correction for the second issue")
	}
	if got := second.step(t, r); got.Answers == nil || !slices.Equal(*got.Answers, want) {
		t.Fatalf("Dispatch after replay has %+v, want %v", got, want)
	}
}

func TestDeliveredEndRecoveryCommitsWhileAnotherReadConsumesTheWindow(t *testing.T) {
	t.Parallel()
	board := startScratchDispatchOn(t, scratchDispatchOptions{})
	r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), board, 2, config.Project{}, func(r *ownerStepsRig) {
		r.tune = func(o *overrides) { o.outboxSweep = 20 * time.Millisecond }
	})
	slow := seedDeliveredRecoveryCount(t, r, r.issues[0].key, "105d47c9-89ee-55be-8799-b8af898d4e20", "fixture/slow", 7)
	healthy := seedDeliveredRecoveryCount(t, r, r.issues[1].key, "205d47c9-89ee-55be-8799-b8af898d4e20", "fixture/healthy", 3)
	for _, count := range []deliveredRecoveryCount{slow, healthy} {
		r.heldOutbox.hold(count.Issue, record.OutboxKindStepRecord)
	}
	reader := &deadlineStepEndReader{
		HTTPClient: dispatch.New(board.base, api.DaemonAPIVersion(), dispatch.BearerTransport(board.token, nil)),
		heldIssue:  slow.Issue,
		entered:    make(chan context.Context, 1),
	}
	cfg := engineConfig(r.cfg, "", nil)
	cfg.RecoverDeliveredEnds = true
	recovery := &workflowRuntime{pool: r.st.Pool(), dispatch: reader, dispatchProject: r.cfg.Project, log: quietLogger(),
		engine: workflow.New(r.records, cfg, quietLogger(), workflowtest.Core)}
	window, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	finished := make(chan error, 1)
	go func() { finished <- recovery.recoverDeliveredLateCounts(window, t.Context(), false) }()
	held := testwait.Receive(t, "the unrelated step read to enter", reader.entered)
	cutoff, _ := window.Deadline()
	committedWhileHeld := testwait.Holds(time.Until(cutoff), 20*time.Millisecond, func() bool {
		return held.Err() == nil && len(healthy.amendments(t, r)) == 1 && healthy.pending(t, r) == 0 && held.Err() == nil
	})
	err := testwait.ReceiveWithin(t, 5*time.Second, "the recovery pass to end", "the unrelated read consumes the whole recovery window", finished)
	if !errors.Is(held.Err(), context.DeadlineExceeded) || !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), slow.Issue) {
		t.Fatalf("held read ended with %v and recovery returned %v, want the deadline and the unread issue %s", held.Err(), err, slow.Issue)
	}
	if !committedWhileHeld {
		t.Fatalf("recovery let %s's read consume the whole window before committing %s's verified amendment: %d pending rows, %d amendments",
			slow.Issue, healthy.Issue, healthy.pending(t, r), len(healthy.amendments(t, r)))
	}
	healthy.requireAmendment(t, r, 3)
	requireUnknownDeliveredEnd(t, r, slow)
	t.Logf("%s's three-call correction committed while %s's read was open and survived the recovery cutoff", healthy.Issue, slow.Issue)
}

func TestDeliveredEndRecoveryWakesAtExpiryOnAQuietStartup(t *testing.T) {
	t.Parallel()
	testDeliveredEndRecoveryWakesAtExpiry(t, false)
}

func TestDeliveredEndRecoveryKeepsQuietExpiryThroughReadFailure(t *testing.T) {
	t.Parallel()
	testDeliveredEndRecoveryWakesAtExpiry(t, true)
}

func testDeliveredEndRecoveryWakesAtExpiry(t *testing.T, failRetry bool) {
	t.Helper()
	board := startScratchDispatchOn(t, scratchDispatchOptions{})
	r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), board, 1, config.Project{}, func(r *ownerStepsRig) {
		r.tune = func(o *overrides) { o.outboxSweep = 20 * time.Millisecond }
	})
	count := seedDeliveredRecoveryCount(t, r, r.issues[0].key, "305d47c9-89ee-55be-8799-b8af898d4e20", "fixture/quiet-expiry", 5)
	r.heldOutbox.hold(count.Issue, record.OutboxKindStepRecord)
	responses := make(chan time.Time, 8)
	refused := make(chan time.Time, 1)
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodGet || req.URL.Path != "/api/v2/issues/"+count.Issue+"/runs" {
			http.NotFound(w, req)
			return
		}
		if failRetry && requests.Add(1) == 2 {
			refused <- time.Now()
			http.Error(w, "Dispatch is temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"issue":%q,"tasks":[],"runs":[]}`, count.Issue)
		responses <- time.Now()
	}))
	t.Cleanup(server.Close)
	var expires time.Time
	err := r.st.Pool().QueryRow(t.Context(), `update step_late_counts
		set kept_at = now() - make_interval(secs => $1 - 2)
		where project = $2 and issue = $3 and id = $4 and agent = $5
		returning kept_at + make_interval(secs => $1)`,
		record.LateCountKept.Seconds(), count.Project, count.Issue, count.Record.ID, count.Record.Agent).Scan(&expires)
	if err != nil {
		t.Fatal(err)
	}
	cfg := engineConfig(r.cfg, "", nil)
	cfg.RecoverDeliveredEnds = true
	recovery := &workflowRuntime{pool: r.st.Pool(), dispatch: dispatch.New(server.URL, api.DaemonAPIVersion(), nil),
		dispatchProject: r.cfg.Project, log: quietLogger(), engine: workflow.New(r.records, cfg, quietLogger(), workflowtest.Core)}
	window := time.Until(expires.Add(700 * time.Millisecond))
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		recovery.runDeliveredEndRecovery(t.Context(), window)
	}()
	if first := testwait.Receive(t, "the first successful empty step response", responses); !first.Before(expires) || count.pending(t, r) != 1 {
		t.Fatalf("empty response at %s, expiry %s, pending rows %d, want a successful response while the row is fresh", first, expires, count.pending(t, r))
	}
	if failRetry {
		failure := testwait.Receive(t, "the transient refusal of the next read", refused)
		if !failure.Before(expires) || count.pending(t, r) != 1 {
			t.Fatalf("refusal at %s, expiry %s, pending rows %d, want the refusal while the exact row is fresh", failure, expires, count.pending(t, r))
		}
	}
	testwait.ReceiveWithin(t, 5*time.Second, "quiet startup recovery to finish", "no new count event is delivered", finished)
	if pending := count.pending(t, r); pending != 0 || len(count.amendments(t, r)) != 0 {
		t.Fatalf("the quiet recovery window ended after the pending row's expiry, leaving %d pending rows and %d amendments",
			pending, len(count.amendments(t, r)))
	}
	var last time.Time
	for len(responses) != 0 {
		last = <-responses
	}
	if last.Before(expires) {
		t.Fatalf("latest empty HTTP step list at %s, want a fresh response at or after expiry %s", last, expires)
	}
	t.Logf("a new empty HTTP step list at expiry settled %s with no new event or amendment", count.Record.ID)
	if got := count.step(t, r); !originalDeliveredHTTPRecord(got, count) || got.Answers != nil {
		t.Fatalf("original Dispatch step after expiry = %+v, want the original end and unknown calls", got)
	}
}

func TestDeliveredEndRecoveryRetriesAtTheLaterExpiryAfterAReadFailure(t *testing.T) {
	t.Parallel()
	board := startScratchDispatchOn(t, scratchDispatchOptions{})
	r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), board, 1, config.Project{}, func(r *ownerStepsRig) {
		r.tune = func(o *overrides) { o.outboxSweep = 20 * time.Millisecond }
	})
	issue := r.issues[0].key
	first := seedDeliveredRecoveryCount(t, r, issue, "305d47c9-89ee-55be-8799-b8af898d4e20", "fixture/expiry", 5)
	second := seedDeliveredRecoveryCount(t, r, issue, "405d47c9-89ee-55be-8799-b8af898d4e20", "fixture/expiry", 5)
	r.heldOutbox.hold(issue, record.OutboxKindStepRecord)

	type response struct {
		at     time.Time
		status int
	}
	responses := make(chan response, 8)
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodGet || req.URL.Path != "/api/v2/issues/"+issue+"/runs" {
			http.NotFound(w, req)
			return
		}
		at := time.Now()
		if requests.Add(1) == 2 {
			http.Error(w, "Dispatch is temporarily unavailable", http.StatusServiceUnavailable)
			responses <- response{at, http.StatusServiceUnavailable}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"issue":%q,"tasks":[],"runs":[]}`, issue)
		responses <- response{at, http.StatusOK}
	}))
	t.Cleanup(server.Close)
	expireAfter := func(count deliveredRecoveryCount, delay time.Duration) time.Time {
		t.Helper()
		var expires time.Time
		err := r.st.Pool().QueryRow(t.Context(), `update step_late_counts
			set kept_at = now() - make_interval(secs => $1 - $2)
			where project = $3 and issue = $4 and id = $5 and agent = $6
			returning kept_at + make_interval(secs => $1)`,
			record.LateCountKept.Seconds(), delay.Seconds(), count.Project, issue, count.Record.ID, count.Record.Agent).Scan(&expires)
		if err != nil {
			t.Fatal(err)
		}
		return expires
	}
	firstExpiry, secondExpiry := expireAfter(first, 2*time.Second), expireAfter(second, 4*time.Second)
	cfg := engineConfig(r.cfg, "", nil)
	cfg.RecoverDeliveredEnds = true
	recovery := &workflowRuntime{pool: r.st.Pool(), dispatchProject: r.cfg.Project, log: quietLogger(),
		engine: workflow.New(r.records, cfg, quietLogger(), workflowtest.Core)}
	reader := dispatch.New(server.URL, api.DaemonAPIVersion(), nil)
	window, cancel := context.WithDeadline(t.Context(), secondExpiry.Add(1500*time.Millisecond))
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- recovery.runLegacyEndReads(window, t.Context(), reader, []legacyEndIssue{{
			key: issue, delay: bootRetryMax, counts: []legacyEndCount{{LateCount: first.LateCount}, {LateCount: second.LateCount}},
		}}, true)
	}()
	reply := testwait.Receive(t, "the successful read before both expiries", responses)
	if reply.status != http.StatusOK || !reply.at.Before(firstExpiry) {
		t.Fatalf("first response = %+v, want an empty list before the first expiry %s", reply, firstExpiry)
	}
	reply = testwait.Receive(t, "the failure at the first expiry", responses)
	if reply.status != http.StatusServiceUnavailable || reply.at.Before(firstExpiry) || !reply.at.Before(secondExpiry) {
		t.Fatalf("second response = %+v, want HTTP 503 between expiries %s and %s", reply, firstExpiry, secondExpiry)
	}
	err := testwait.Receive(t, "recovery of both expired counts to finish", done)
	if a, b := first.pending(t, r), second.pending(t, r); err != nil || a != 0 || b != 0 {
		t.Fatalf("recovery left %d and %d rows pending after staggered expiry with one 503, HTTP reads %d, error %v", a, b, requests.Load(), err)
	}
	reply = testwait.Receive(t, "a fresh read at the second expiry", responses)
	if reply.status != http.StatusOK || reply.at.Before(secondExpiry) || requests.Load() != 3 {
		t.Fatalf("third response = %+v, reads %d, want one successful read at the second expiry %s", reply, requests.Load(), secondExpiry)
	}
	t.Log("one 503 at the first expiry retained the later expiry; the third HTTP read resolved both pending rows")
}

func TestDeliveredEndRecoveryKeepsExpiryThroughAmbiguousRetainedEnds(t *testing.T) {
	t.Parallel()
	board := startScratchDispatchOn(t, scratchDispatchOptions{})
	r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), board, 1, config.Project{}, func(r *ownerStepsRig) {
		r.tune = func(o *overrides) { o.outboxSweep = 20 * time.Millisecond }
	})
	issue := r.issues[0].key
	count := seedDeliveredRecoveryCount(t, r, issue, "505d47c9-89ee-55be-8799-b8af898d4e20", "fixture/ambiguous-expiry", 5)
	r.heldOutbox.hold(issue, record.OutboxKindStepRecord)

	var ends []record.OutboxRow
	for _, end := range []time.Time{count.endedAt, count.endedAt.Add(time.Second)} {
		payload := count.Record
		payload.StartedAt, payload.EndedAt, payload.Result = &count.StartedAt, &end, new("passed")
		ends = append(ends, mustOutboxRow(t, issue, payload, end))
	}
	insertEnds := func(ctx context.Context) ([]int64, error) {
		var ids []int64
		err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			for _, row := range ends {
				id, err := r.records.EnqueueID(ctx, tx, row)
				if err != nil {
					return err
				}
				ids = append(ids, id)
			}
			return nil
		})
		return ids, err
	}
	var insertDuringRead atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodGet || req.URL.Path != "/api/v2/issues/"+issue+"/runs" {
			http.NotFound(w, req)
			return
		}
		if insertDuringRead.Load() {
			if _, err := insertEnds(req.Context()); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"issue":%q,"tasks":[],"runs":[]}`, issue)
	}))
	t.Cleanup(server.Close)
	cfg := engineConfig(r.cfg, "", nil)
	cfg.RecoverDeliveredEnds = true
	recovery := &workflowRuntime{pool: r.st.Pool(), dispatchProject: r.cfg.Project, log: quietLogger(),
		engine: workflow.New(r.records, cfg, quietLogger(), workflowtest.Core)}
	reader := dispatch.New(server.URL, api.DaemonAPIVersion(), nil)
	recover := func(counts []legacyEndCount) ([]legacyEndCount, error) {
		return recovery.recoverLegacyIssue(t.Context(), t.Context(), reader, legacyEndIssue{key: issue, counts: counts})
	}
	known, err := recover([]legacyEndCount{{LateCount: count.LateCount}})
	if len(known) != 1 || !known[0].expiry.After(time.Now()) || err == nil {
		t.Fatalf("first empty step response left counts %+v and error %v, want one known future expiry", known, err)
	}
	requireKnownExpiry := func(t *testing.T, diagnostic string) {
		t.Helper()
		pending, err := recover(known)
		if err == nil || !strings.Contains(err.Error(), diagnostic) {
			t.Fatalf("recovery returned %v, want %q", err, diagnostic)
		}
		if len(pending) != 1 || !pending[0].expiry.Equal(known[0].expiry) || count.pending(t, r) != 1 {
			t.Fatalf("buffered count after ambiguity = %+v, want the exact count still pending with expiry %s", pending, known[0].expiry)
		}
	}
	t.Run("before the Dispatch read", func(t *testing.T) {
		ids, err := insertEnds(t.Context())
		if err != nil || len(ids) != 2 || ids[0] == ids[1] {
			t.Fatalf("enqueue ambiguous ends: ids %v, error %v", ids, err)
		}
		defer func() {
			tag, err := r.st.Pool().Exec(t.Context(), "delete from outbox where id = any($1::bigint[])", ids)
			if err != nil || tag.RowsAffected() != 2 {
				t.Errorf("remove the two retained end records, deleted %d, error %v", tag.RowsAffected(), err)
			}
		}()
		requireKnownExpiry(t, "retained step ends: ambiguous end")
	})
	t.Run("between the Dispatch read and the row lock", func(t *testing.T) {
		insertDuringRead.Store(true)
		requireKnownExpiry(t, "is still waiting for an end or expiry")
	})
}

func TestDeliveredEndRecoveryLocksRetriedCountsInSweepOrder(t *testing.T) {
	t.Parallel()
	r := deliveredRecoveryRig(t, 2, func(http.ResponseWriter, *http.Request) bool { return false })
	pool := r.st.Pool()
	issue := r.issues[0].key
	first := seedDeliveredRecoveryCount(t, r, issue, "10000000-0000-4000-8000-000000000001", "fixture/lock-order", 3)
	second := first
	second.Record.ID = "20000000-0000-4000-8000-000000000002"
	second.Record.Step++
	unrelated := seedDeliveredRecoveryCount(t, r, r.issues[1].key, "30000000-0000-4000-8000-000000000003", "fixture/unrelated", 5)
	unrelatedRow := func() string {
		var row string
		if err := pool.QueryRow(t.Context(), `select to_jsonb(pending)::text from step_late_counts pending where id = $1`,
			unrelated.Record.ID).Scan(&row); err != nil {
			t.Fatalf("read the unrelated pending count: %v", err)
		}
		return row
	}
	before := unrelatedRow()
	r.heldOutbox.hold(issue, record.OutboxKindStepRecord)
	var ambiguous []int64
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.KeepLateCount(ctx, tx, second.LateCount); err != nil {
			return err
		}
		for _, ended := range []time.Time{second.endedAt, second.endedAt.Add(time.Second)} {
			end := second.Record
			end.StartedAt, end.EndedAt, end.Result = &second.StartedAt, &ended, new("passed")
			id, err := r.records.EnqueueID(ctx, tx, mustOutboxRow(t, issue, end, ended))
			if err != nil {
				return err
			}
			ambiguous = append(ambiguous, id)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	cfg := engineConfig(r.cfg, "", nil)
	cfg.RecoverDeliveredEnds = true
	recovery := &workflowRuntime{pool: pool, dispatchProject: r.cfg.Project, log: quietLogger(),
		engine: workflow.New(r.records, cfg, quietLogger(), workflowtest.Core)}
	offline := errors.New("Dispatch step ends unavailable")
	retried, err := recovery.recoverLegacyIssue(t.Context(), t.Context(), recoveryStepEndReply{err: offline},
		legacyEndIssue{key: issue, counts: []legacyEndCount{{LateCount: first.LateCount}, {LateCount: second.LateCount}}})
	if !errors.Is(err, offline) || len(retried) != 2 || retried[0].Record.ID != second.Record.ID || retried[1].Record.ID != first.Record.ID {
		t.Fatalf("first read left %v and error %v, want the ambiguous second count followed by the first count after Dispatch failed", retried, err)
	}
	t.Logf("the retry queues %s before %s after the Dispatch read fails", retried[0].Record.ID, retried[1].Record.ID)
	if tag, err := pool.Exec(t.Context(), `delete from outbox where id = any($1::bigint[])`, ambiguous); err != nil || tag.RowsAffected() != 2 {
		t.Fatalf("remove both ambiguous copies before reading Dispatch: %v, error %v", tag, err)
	}
	var ends []report.StepRecord
	for _, count := range []deliveredRecoveryCount{first, second} {
		s := count.Record
		ends = append(ends, report.StepRecord{ID: s.ID, Task: s.Task, Step: s.Step, Kind: s.Kind,
			Role: s.Role, Type: s.Type, Agent: s.Agent, Generation: new(int64(s.Generation)),
			StartedAt: &count.StartedAt, EndedAt: &count.endedAt})
	}
	held := holdLock(t, pool.Config(), first.Record.ID, `select 1 from step_late_counts where id = $1 for update`, first.Record.ID)
	defer func() { _ = held.tx.Rollback(context.Background()) }()
	if _, err := held.tx.Exec(t.Context(), `set local deadlock_timeout = '100ms'`); err != nil {
		t.Fatal(err)
	}
	writing := make(chan error, 1)
	go func() {
		pending, err := recovery.recoverLegacyIssue(t.Context(), t.Context(), recoveryStepEndReply{ends: ends},
			legacyEndIssue{key: issue, counts: retried})
		if err == nil && len(pending) != 0 {
			err = fmt.Errorf("retry left %d counts pending", len(pending))
		}
		writing <- err
	}()
	waiter := awaitWaiter(t, pool, writing, nil, "the retry's legacy count writer",
		"select count, extract(epoch%from step_late_counts%and id = $3 and agent = $4 for update%", held)
	t.Logf("the retry's proof writer %d waits on the sweep backend %d for %s", waiter.pid, held.pid, first.Record.ID)
	counts, sweepErr := r.records.PendingLateCounts(testwait.Context(t), held.tx, r.cfg.Project)
	if sweepErr != nil {
		t.Fatalf("the late-final sweep could not lock the ready counts in ID order: %v", sweepErr)
	}
	if len(counts) != 3 || counts[0].Record.ID != first.Record.ID || counts[1].Record.ID != second.Record.ID ||
		counts[2].Record.ID != unrelated.Record.ID {
		t.Fatalf("the late-final sweep returned %v, want the two retry counts and the unrelated count in ID order", counts)
	}
	held.commit(t)
	if err := testwait.Receive(t, "the retry to settle both counts after the sweep releases its locks", writing); err != nil {
		t.Fatal(err)
	}
	first.requireAmendment(t, r, 3)
	second.requireAmendment(t, r, 3)
	if after := unrelatedRow(); after != before {
		t.Fatalf("the unrelated count changed during recovery: before %s, after %s", before, after)
	}
	if got := unrelated.amendments(t, r); len(got) != 0 || unrelated.step(t, r).Answers != nil {
		t.Fatalf("recovery amended the unrelated count: %+v", got)
	}
}

type deadlineStepEndReader struct {
	*dispatch.HTTPClient
	heldIssue string
	entered   chan context.Context
}

func (r *deadlineStepEndReader) IssueStepEnds(ctx context.Context, issue string) ([]report.StepRecord, error) {
	if issue != r.heldIssue {
		return r.HTTPClient.IssueStepEnds(ctx, issue)
	}
	r.entered <- ctx
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestDeliveredEndRecoveryExpiresAnUnknownCountAfterAQuietRestart(t *testing.T) {
	t.Parallel()
	var mode atomic.Int32
	responses := make(chan int, 8)
	var issue, path string
	r := deliveredRecoveryRig(t, 1, func(w http.ResponseWriter, req *http.Request) bool {
		status := int(mode.Load())
		if status == 0 || req.Method != http.MethodGet || req.URL.Path != path {
			return false
		}
		if status == http.StatusServiceUnavailable {
			http.Error(w, "step reads unavailable", status)
		} else {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"issue":%q,"tasks":[],"runs":[]}`, issue)
		}
		select {
		case responses <- status:
		default:
		}
		return true
	})
	issue = r.issues[0].key
	path = "/api/v2/issues/" + issue + "/runs"
	count := seedDeliveredRecoveryCount(t, r, issue, "305d47c9-89ee-55be-8799-b8af898d4e20", "fixture/unknown", 5)
	r.heldOutbox.hold(issue, record.OutboxKindStepRecord)
	r.restartWith(func() {
		mode.Store(http.StatusServiceUnavailable)
		tag, err := r.st.Pool().Exec(t.Context(), `update step_late_counts set kept_at = now() - make_interval(secs => $1)
			where project = $2 and issue = $3 and id = $4 and agent = $5`, record.LateCountKept.Seconds()+1,
			count.Project, issue, count.Record.ID, count.Record.Agent)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("age the exact pending row: %s, error %v", tag, err)
		}
	})
	if got := testwait.Receive(t, "the recovery read during outage", responses); got != http.StatusServiceUnavailable {
		t.Fatalf("recovery HTTP status = %d, want an outage", got)
	}
	testwait.WithinPolling(t, 4*time.Second, 20*time.Millisecond, "recovery to keep the outage retry", func() bool {
		return strings.Contains(r.logs.String(), "could not recover delivered legacy step ends; retrying")
	})
	if count.pending(t, r) != 1 || len(count.amendments(t, r)) != 0 || count.step(t, r).Answers != nil {
		t.Fatal("an outage changed the exact pending row or credited a count")
	}
	mode.Store(http.StatusOK)
	for testwait.Receive(t, "the successful empty step read", responses) != http.StatusOK {
	}
	if !testwait.Holds(5*time.Second, 20*time.Millisecond, func() bool { return count.pending(t, r) == 0 }) {
		t.Fatalf("successful empty step read left the expired pending count for %s launch 2 on a quiet daemon", count.Record.ID)
	}
	r.restart()
	if count.pending(t, r) != 0 || len(count.amendments(t, r)) != 0 {
		t.Fatal("a second quiet startup restored the discarded row or wrote an amendment")
	}
	if got := count.step(t, r); got.Answers != nil || got.EndedAt == nil || !got.EndedAt.Equal(count.endedAt) {
		t.Fatalf("original Dispatch step after two quiet startups = %+v, want the original end and unknown calls", got)
	}
}

func deliveredRecoveryRig(t *testing.T, issues int, respond func(http.ResponseWriter, *http.Request) bool) *ownerStepsRig {
	t.Helper()
	board := startScratchDispatchOn(t, scratchDispatchOptions{})
	origin, err := url.Parse(board.base)
	if err != nil {
		t.Fatal(err)
	}
	forward := httputil.NewSingleHostReverseProxy(origin)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if !respond(w, req) {
			forward.ServeHTTP(w, req)
		}
	}))
	t.Cleanup(proxy.Close)
	board.acceptProofsAt(proxy.URL)
	return newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), board, issues, config.Project{}, func(r *ownerStepsRig) {
		r.cfg.DispatchURL = proxy.URL
		r.tune = func(o *overrides) { o.outboxSweep = 20 * time.Millisecond }
	})
}

type deliveredRecoveryCount struct {
	record.LateCount
	model   string
	endedAt time.Time
}

func seedDeliveredRecoveryCount(t *testing.T, r *ownerStepsRig, issue, id, model string, calls uint64) deliveredRecoveryCount {
	t.Helper()
	r.on(issue)
	worker := r.worker(claim.RoleArchitect)
	if got := r.d.claim(worker.token).Generation; got != 2 {
		t.Fatalf("%s's original worker is generation %d, want generation 2", issue, got)
	}
	end := time.Now().UTC().Truncate(time.Microsecond).Add(600 * time.Nanosecond)
	start := end.Add(-time.Minute)
	identity := record.StepRecord{ID: id, Task: "default", Step: 1, Kind: "step", Role: "architect",
		Type: "implementation", Agent: string(worker.token), Generation: 1}
	ended := identity
	ended.StartedAt, ended.EndedAt, ended.Result = &start, &end, new("passed")
	count := deliveredRecoveryCount{LateCount: record.LateCount{Project: r.cfg.Project, Issue: issue, StartedAt: start, Record: identity,
		Spans: []record.CountSpan{{SetModel: model, Start: &shimwire.Totals{Read: 1, SetModel: model,
			Counts: []shimwire.ModelCount{{Model: model, Calls: 2}}}}},
		Awaits: []record.AwaitedEnd{{Span: 0, Generation: 2}}}, model: model, endedAt: end}
	row := mustOutboxRow(t, issue, ended, end)
	if err := store.Transact(t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.KeepLateCount(ctx, tx, count.LateCount); err != nil {
			return err
		}
		return r.records.Enqueue(ctx, tx, row)
	}); err != nil {
		t.Fatal(err)
	}
	testwait.WithinPolling(t, 8*time.Second, 20*time.Millisecond, "the original end to reach Dispatch and leave no outbox row", func() bool {
		got := count.step(t, r)
		return got.EndedAt != nil && got.EndedAt.Equal(end) && len(count.amendments(t, r)) == 0
	})
	if got := count.step(t, r); got.Answers != nil || got.Agent != identity.Agent || count.pending(t, r) != 1 {
		t.Fatalf("original step = %+v, want its exact binding and unknown calls with a pending count", got)
	}
	if err := store.Transact(t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return r.records.KeepFinal(ctx, tx, record.LaunchKey{Claim: worker.token, Generation: 2}, record.LaunchRead{At: end,
			Totals: shimwire.Totals{Read: 2, SetModel: model, Counts: []shimwire.ModelCount{{Model: model, Calls: 2 + calls}}}}, "")
	}); err != nil {
		t.Fatal(err)
	}
	return count
}

func (c deliveredRecoveryCount) amendments(t *testing.T, r *ownerStepsRig) []record.StepRecord {
	t.Helper()
	rows, err := r.st.Pool().Query(t.Context(), `select payload from outbox where issue = $1 and kind = 'step_record' and payload->>'id' = $2`,
		c.Issue, c.Record.ID)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[record.StepRecord])
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func (c deliveredRecoveryCount) pending(t *testing.T, r *ownerStepsRig) int {
	t.Helper()
	var pending int
	if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from step_late_counts where project = $1 and issue = $2 and id = $3 and agent = $4`,
		c.Project, c.Issue, c.Record.ID, c.Record.Agent).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	return pending
}

func (c deliveredRecoveryCount) step(t *testing.T, r *ownerStepsRig) stepRecordRead {
	t.Helper()
	read, err := r.readStepsOf(c.Issue)
	if err != nil {
		t.Fatalf("read %s's original step: %v", c.Issue, err)
	}
	for _, step := range read.records() {
		if step.Issue != c.Issue {
			t.Fatalf("read %s's original step: step %s is of issue %q", c.Issue, step.ID, step.Issue)
		}
		if step.ID == c.Record.ID {
			return step
		}
	}
	return stepRecordRead{}
}

func (c deliveredRecoveryCount) requireAmendment(t *testing.T, r *ownerStepsRig, calls uint64) {
	t.Helper()
	got := c.amendments(t, r)
	want := []record.ModelCalls{{Model: c.model, Calls: calls}}
	if len(got) != 1 || got[0].Agent != c.Record.Agent || got[0].Generation != c.Record.Generation || got[0].Answers == nil ||
		!slices.Equal(*got[0].Answers, want) || c.pending(t, r) != 0 {
		t.Fatalf("the exact step %s has corrections %+v and %d pending rows, want one amendment with %v and no pending row", c.Record.ID, got, c.pending(t, r), want)
	}
}

func TestDeliveredEndRecoveryKeepsCountsWithoutAnExpiredProvenAbsence(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name  string
		stale bool
	}{
		{name: "successful empty read before expiry"},
		{name: "duplicate matching end after expiry", stale: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			board := startScratchDispatchOn(t, scratchDispatchOptions{})
			r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), board, 1, config.Project{}, func(r *ownerStepsRig) {
				r.tune = func(o *overrides) { o.outboxSweep = 20 * time.Millisecond }
			})
			count := seedDeliveredRecoveryCount(t, r, r.issues[0].key, "805d47c9-89ee-55be-8799-b8af898d4e20", "fixture/preserved", 3)
			r.heldOutbox.hold(count.Issue, record.OutboxKindStepRecord)
			client := dispatch.New(board.base, api.DaemonAPIVersion(), dispatch.BearerTransport(board.token, nil))
			runs, err := client.IssueStepEnds(t.Context(), count.Issue)
			ends := slices.DeleteFunc(slices.Clone(runs), func(run report.StepRecord) bool { return run.ID != count.Record.ID })
			if err != nil || len(ends) != 1 || ends[0].EndedAt == nil || !ends[0].EndedAt.Equal(count.endedAt) {
				t.Fatalf("read back the exact original end once among the issue's runs: records = %+v, error = %v", runs, err)
			}
			var answer []report.StepRecord
			if tt.stale {
				tag, err := r.st.Pool().Exec(t.Context(), `update step_late_counts set kept_at = now() - make_interval(secs => $1)
					where project = $2 and issue = $3 and id = $4 and agent = $5`, record.LateCountKept.Seconds()+1,
					count.Project, count.Issue, count.Record.ID, count.Record.Agent)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("age the exact pending row: %s, error %v", tag, err)
				}
				answer = []report.StepRecord{ends[0], ends[0]}
			}
			cfg := engineConfig(r.cfg, "", nil)
			cfg.RecoverDeliveredEnds = true
			recovery := &workflowRuntime{pool: r.st.Pool(), dispatch: recoveryStepEndReply{HTTPClient: client, ends: answer}, dispatchProject: r.cfg.Project,
				log: quietLogger(), engine: workflow.New(r.records, cfg, quietLogger(), workflowtest.Core)}
			err = recovery.recoverDeliveredLateCounts(t.Context(), t.Context(), false)
			if pending, amendments := count.pending(t, r), count.amendments(t, r); pending != 1 || len(amendments) != 0 {
				t.Fatalf("first read left %d pending rows and %d amendments, want one exact pending count and no amendments (recovery returned %v)", pending, len(amendments), err)
			}
			recovery.dispatch = client
			if err := recovery.recoverDeliveredLateCounts(t.Context(), t.Context(), false); err != nil {
				t.Fatal(err)
			}
			count.requireAmendment(t, r, 3)
		})
	}
}

func TestALateCountTakesTheEndOfAStepWithoutAPlanOnlyForARunWithoutAGeneration(t *testing.T) {
	t.Parallel()
	started := time.Unix(1, 0).UTC()
	ended := started.Add(time.Second)
	for _, tt := range []struct {
		name       string
		generation uint64
		want       time.Time
	}{
		{name: "the daemon's run has no generation", want: ended},
		{name: "the daemon's run has the generation 1", generation: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			count := record.LateCount{StartedAt: started, Record: record.StepRecord{ID: "805d47c9-89ee-55be-8799-b8af898d4e20",
				Task: "default", Step: 1, Kind: record.PlaceStep, Agent: "legion-legion-72-implementer", Generation: tt.generation}}
			delivered := report.StepRecord{ID: count.Record.ID, Task: count.Record.Task, Step: count.Record.Step, Kind: count.Record.Kind,
				Agent: count.Record.Agent, StartedAt: &started, EndedAt: &ended}
			if end, absent := deliveredLegacyStepEnd(count, []report.StepRecord{delivered}); !end.Equal(tt.want) || absent {
				t.Fatalf("the delivered end is %v and absent is %t, want %v and false", end, absent, tt.want)
			}
		})
	}
}

type recoveryStepEndReply struct {
	*dispatch.HTTPClient
	ends []report.StepRecord
	err  error
}

func (r recoveryStepEndReply) IssueStepEnds(context.Context, string) ([]report.StepRecord, error) {
	return r.ends, r.err
}

func TestDeliveredEndRecoveryRequiresACompleteRunList(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ name, runs string }{
		{name: "missing run list"},
		{name: "null run list", runs: `,"runs":null`},
		{name: "run without an ID", runs: `,"runs":[{}]`},
		{name: "null run", runs: `,"runs":[null]`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			board := startScratchDispatchOn(t, scratchDispatchOptions{})
			r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), board, 1, config.Project{}, func(r *ownerStepsRig) {
				r.tune = func(o *overrides) { o.outboxSweep = 20 * time.Millisecond }
			})
			count := seedDeliveredRecoveryCount(t, r, r.issues[0].key, "905d47c9-89ee-55be-8799-b8af898d4e20", "fixture/incomplete-list", 3)
			r.heldOutbox.hold(count.Issue, record.OutboxKindStepRecord)
			tag, err := r.st.Pool().Exec(t.Context(), `update step_late_counts set kept_at = now() - make_interval(secs => $1)
				where project = $2 and issue = $3 and id = $4 and agent = $5`, record.LateCountKept.Seconds()+1,
				count.Project, count.Issue, count.Record.ID, count.Record.Agent)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("age the exact pending row: %s, error %v", tag, err)
			}
			badList := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method != http.MethodGet || req.URL.Path != "/api/v2/issues/"+count.Issue+"/runs" {
					http.NotFound(w, req)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"issue":%q,"tasks":[]%s}`, count.Issue, tt.runs)
			}))
			t.Cleanup(badList.Close)
			cfg := engineConfig(r.cfg, "", nil)
			cfg.RecoverDeliveredEnds = true
			recovery := &workflowRuntime{pool: r.st.Pool(), dispatch: dispatch.New(badList.URL, api.DaemonAPIVersion(), nil),
				dispatchProject: r.cfg.Project, log: quietLogger(), engine: workflow.New(r.records, cfg, quietLogger(), workflowtest.Core)}
			err = recovery.recoverDeliveredLateCounts(t.Context(), t.Context(), false)
			if pending, amendments := count.pending(t, r), count.amendments(t, r); pending != 1 || len(amendments) != 0 || err == nil {
				t.Fatalf("incomplete HTTP reply left %d pending rows and %d amendments, error %v; want a retry and one exact pending count", pending, len(amendments), err)
			}
			recovery.dispatch = dispatch.New(board.base, api.DaemonAPIVersion(), dispatch.BearerTransport(board.token, nil))
			if err := recovery.recoverDeliveredLateCounts(t.Context(), t.Context(), false); err != nil {
				t.Fatal(err)
			}
			count.requireAmendment(t, r, 3)
		})
	}
}

func TestTheDaemonReadsATakenRunOfItsHiddenProject(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	board := startScratchDispatchOn(t, scratchDispatchOptions{})
	issue := createScratchDispatchIssue(t, board.base, dispatch.LegionLabel)
	setDispatchStatus(t, board.base, issue, "in_progress")
	daemonOf := func(project string) *dispatch.HTTPClient {
		return dispatch.New(board.base, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, project, nil))
	}
	client := daemonOf("LEGION")
	if _, err := client.PutTaskPlan(ctx, issue, workflow.PlanID(issue, 1), dispatch.TaskPlanWrite{Generation: 1, Source: "default", Group: "owner",
		Tasks: []dispatch.WorkflowTask{{ID: "check", Role: "tester", Type: "testing", Needs: []string{}, Merges: new(false)}}}); err != nil {
		t.Fatalf("select the plan of %s: %v", issue, err)
	}
	slot := typedPlanSlot(t, readTypedPlan(t, client, issue), "check")
	grant, err := client.TakeTask(ctx, issue, slot.Key,
		dispatch.TaskTake{TeamRun: uuid.NewString(), RequestID: uuid.NewString(), ReadinessRevision: slot.ReadinessRevision})
	if err != nil {
		t.Fatalf("take the task of %s: %v", issue, err)
	}
	db, err := pgx.Connect(ctx, board.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(context.Background()) })
	if tag, err := db.Exec(ctx, `update projects set visibility = 'private' where key = 'LEGION'`); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("hide the project: %s, error %v", tag, err)
	}
	runs, err := client.IssueStepEnds(ctx, issue)
	if err != nil || len(runs) != 1 || runs[0].ID != grant.Attempt || runs[0].Session != "" || runs[0].Agent != "" || runs[0].EndedAt != nil {
		t.Fatalf("the runs of %s = %+v, error %v; want the taken run %s alone, with no session, no agent and no end", issue, runs, err, grant.Attempt)
	}
	for _, refused := range []struct {
		name   string
		client *dispatch.HTTPClient
		issue  string
	}{
		{"another project's daemon", daemonOf("OTHER"), issue},
		{"an issue that is not there", client, "LEGION-999"},
	} {
		if runs, err := refused.client.IssueStepEnds(ctx, refused.issue); !dispatchRefusalIs(err, http.StatusNotFound, dispatch.IssueNotFound) {
			t.Errorf("%s: the runs of %s = %+v, error %v; want 404 %s", refused.name, refused.issue, runs, err, dispatch.IssueNotFound)
		}
	}
}
