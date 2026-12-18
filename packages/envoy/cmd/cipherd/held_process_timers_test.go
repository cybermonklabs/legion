//go:build heldreadsprocess

package main

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/requestwake"
	"github.com/sjawhar/envoy/internal/cipher/reread"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/aws/awstest"
)

func heldTimer(t *testing.T, root, inputs, name string, e *heldEvidence) {
	t.Helper()
	ctx, cancel := heldContext(t)
	defer cancel()
	s := heldStartStack(t, root, inputs, e)
	prefix := "timer/" + name + "/"
	session := s.session(t, s.writer, "held-timer", "held-timer-session", "")
	asked := s.ask(t, s.writer, session, "HELD_HUMAN")
	if asked.State != "pending" {
		t.Fatal("timer fixture is not an actual pending request")
	}
	wait := 20
	if name == "short_wait" {
		wait = 1
	} else if name == "held_deadline" {
		wait = 2
	}
	var judgeUntil *time.Time
	if name == "judge_lapse" || name == "held_deadline" || name == "already_lapsed" {
		seconds := 6
		if name == "held_deadline" {
			seconds = 30
		} else if name == "already_lapsed" {
			seconds = -1
		}
		if s.db.QueryRow(ctx, `update requests set judge_until=clock_timestamp()+make_interval(secs=>$2) where id=$1 returning judge_until`, asked.RequestID, seconds).Scan(&judgeUntil) != nil {
			t.Fatal("could not stage DB-clock judge fixture")
		}
	}
	var gate *heldPGGate
	if name == "before_initial_snapshot" || name == "after_initial_snapshot" || name == "duplicate_pending" {
		gate = s.receiverDB.armRead(asked.RequestID, name != "before_initial_snapshot")
		defer gate.open()
	}
	var clock *heldClockSampler
	if name == "judge_lapse" || name == "held_deadline" {
		clock = heldStartClock(t, ctx, s.databaseURL, s.db)
	}
	began := time.Now()
	read, endRead := heldStartRead(t, s.receiver, session, asked.RequestID, wait)
	if gate != nil {
		heldReceive(t, ctx, "actual held snapshot causal gate", gate.entered)
	} else {
		heldAwait(t, ctx, "actual held initial snapshot", func() bool {
			rows := s.receiverDB.count(asked.RequestID)
			return len(rows) != 0 && !rows[0].Done.IsZero()
		})
	}
	var committed []heldNotification
	var commitAt time.Time
	extraSnapshots := 0
	ending := slices.Contains([]string{"lost", "reconnected", "before_initial_snapshot", "after_initial_snapshot"}, name)
	if ending {
		if name == "lost" || name == "reconnected" {
			s.receiverDB.mu.Lock()
			s.receiverDB.drop = true
			s.receiverDB.mu.Unlock()
		}
		act := heldSignedCall(t, s.writer, session, http.MethodPost, "/v1/requests/"+asked.RequestID+"/cancel", nil, false)
		commit := s.writerDB.armCommit()
		defer commit.open()
		finished := heldLaunch(act)
		heldReceive(t, ctx, "fallback fixture's real ending COMMIT gate", commit.entered)
		commit.open()
		heldReceive(t, ctx, "fallback fixture's actual COMMIT", commit.done)
		commitAt = commit.snapshot().Released
		operation := heldReceive(t, ctx, "fallback fixture's actual cancel response", finished)
		if !commit.snapshot().Committed || !operation.Complete || operation.Status != http.StatusOK {
			t.Fatal("ending fixture did not commit through the actual API")
		}
		committed = s.notes.drain(t, ctx, s.db)
		if len(committed) != 1 || committed[0].ID != asked.RequestID {
			t.Fatal("fallback fixture lacks its actual committed notification")
		}
		if name == "lost" || name == "reconnected" {
			heldAwait(t, ctx, "the receiver's exact notification to be lost at its real socket", func() bool {
				s.receiverDB.mu.Lock()
				defer s.receiverDB.mu.Unlock()
				return s.receiverDB.dropped == 1
			})
		}
		if name == "reconnected" {
			old := s.receiverDB.listeners()
			if !s.receiverDB.reconnect() {
				t.Fatal("receiver does not have exactly one listener to reconnect")
			}
			heldAwait(t, ctx, "same receiver's shared listener reconnect", func() bool {
				now := s.receiverDB.listeners()
				return len(now) == 1 && len(old) == 1 && now[0] != old[0]
			})
		}
	}
	if name == "unrelated_ids" || name == "duplicate_pending" {
		target := uuid.NewString()
		if name == "duplicate_pending" {
			target = asked.RequestID
			extraSnapshots = 1 // One coalesced burst, never twenty notification-driven reads.
		}
		for range 20 {
			heldSQL(t, ctx, s.db, `select pg_notify($1,$2)`, requestwake.Channel, target)
		}
		notes := s.notes.drain(t, ctx, s.db)
		if len(notes) != 20 {
			t.Fatal("actual distinct-commit notification burst is incomplete")
		}
		if name == "duplicate_pending" {
			// A later secret callback on the same listener acknowledges every
			// earlier request callback, while the initial SQL result is still held.
			// This uses the existing provider gate, not a new listener/test channel.
			barrier, err := s.receiverStand.Arm(awstest.DescribeSecret, policytest.ID("HELD_BLOCKED"))
			if err != nil {
				t.Fatal("cannot arm duplicate-burst SDK callback barrier")
			}
			defer barrier.Release()
			reply := heldSignedCall(t, s.writer, session, http.MethodPost, "/v1/secrets/HELD_BLOCKED/reread", nil, false)()
			if !reply.Complete || reply.Status != http.StatusOK {
				t.Fatal("actual callback-barrier reread did not complete")
			}
			if _, err := barrier.WaitEntered(ctx); err != nil {
				t.Fatal("receiver did not acknowledge the queued callback burst")
			}
			barrier.Release()
		}
	}
	if gate != nil {
		gate.open()
	}
	var cancelledAt time.Time
	if name == "caller_cancelled" {
		cancelledAt = time.Now()
		endRead()
	}
	recordStarted := func() {
		e.row(t, prefix+"started", "PASS", map[string]any{"request_id": asked.RequestID, "receiver_pid": s.receiver.pid,
			"wait_seconds": wait, "client_started_at": began, "committed": committed, "judge_until_db": judgeUntil,
			"snapshot_gate": name, "project_access": "unset"})
	}
	if name == "caller_cancelled" {
		answer := heldReceive(t, ctx, "cancelled actual held client", read)
		metrics := recordsWith(s.receiver.Output.String(), "broker metrics listening", nil)
		if len(metrics) != 1 {
			t.Fatal("cannot identify this receiver's existing metrics listener")
		}
		addr, ok := metrics[0]["addr"].(string)
		if !ok || addr == "" {
			t.Fatal("receiver metrics bind record has no address")
		}
		cancellationCounts := func() (cancelled, failed float64) {
			for labels, count := range scrapeMetric(t, addr, "broker_answers_total") {
				if strings.Contains(labels, `caller_class="session"`) {
					if strings.Contains(labels, `outcome="cancelled"`) && strings.Contains(labels, `code="HTTP_503"`) {
						cancelled += count
					}
					if strings.Contains(labels, `outcome="failed"`) {
						failed += count
					}
				}
			}
			return cancelled, failed
		}
		var signalledAt time.Time
		heldAwait(t, ctx, "server cancellation signal before the fallback", func() bool {
			cancelled, failed := cancellationCounts()
			now := time.Now()
			if cancelled == 1 && failed == 0 && !now.After(cancelledAt.Add(time.Second)) {
				signalledAt = now
				return true
			}
			return !now.Before(cancelledAt.Add(time.Second))
		})
		// A server that ignores cancellation can fail its next SQL call locally,
		// without sending another Execute. Require the cancellation metric before
		// that fallback as well as no SQL after a full fallback plus its grace.
		heldAwait(t, ctx, "a fallback opportunity after caller cancellation", func() bool {
			return !time.Now().Before(cancelledAt.Add(5*time.Second + 500*time.Millisecond))
		})
		cancelled, failed := cancellationCounts()
		recordStarted()
		rows, requestOnly := heldProofReadRows(t, s.receiverDB, asked.RequestID)
		e.judge(t, prefix+"response", !answer.Complete && !signalledAt.IsZero() && cancelled == 1 && failed == 0,
			map[string]any{"client_cancelled_at": cancelledAt, "complete_response": answer.Complete,
				"server_cancelled_answers": cancelled, "server_failed_answers": failed, "server_signalled_at": signalledAt, "observed_at": time.Now()})
		e.judge(t, prefix+"cadence", requestOnly && len(rows) == 1, rows)
		e.judge(t, prefix+"budget", requestOnly && len(rows) == 1 && len(rows) <= wait/5+2, map[string]any{"reads": len(rows), "budget": wait/5 + 2})
		return
	}
	recordStarted()
	answer := heldReceive(t, ctx, "actual held timer response", read)
	heldRequireResponse(t, answer)
	responseVerdict := "PASS"
	var clockEvidence *heldClockEvidence
	if clock != nil {
		samples, unknown := clock.through(t, answer.At)
		verdict, observed := heldJudgeClock(samples, unknown, clock.sameServer, began, answer.At, judgeUntil, name == "judge_lapse")
		responseVerdict, clockEvidence = verdict, &observed
	}
	snapshots := heldResponseReads(t, s.receiverDB, asked.RequestID, began, answer)
	final := snapshots[len(snapshots)-1]
	stored := heldStoredRows(t, ctx, s.db, []string{asked.RequestID})[0]
	responseOK := heldMatchesStored(answer, stored, final.Status, s.receiver.public)
	if judgeUntil != nil {
		responseOK = responseOK && heldTimesEqual(stored.JudgeUntil, judgeUntil)
		for _, snapshot := range snapshots {
			responseOK = responseOK && heldTimesEqual(snapshot.Status.JudgeUntil, judgeUntil)
		}
	}
	if ending {
		bound := time.Second
		if name == "lost" || name == "reconnected" {
			bound = 5 * time.Second
			s.receiverDB.mu.Lock()
			lost := s.receiverDB.dropped
			s.receiverDB.mu.Unlock()
			responseOK = responseOK && lost == 1
		}
		responseOK = responseOK && !answer.At.After(commitAt.Add(bound)) && answer.State == "cancelled"
	} else if name == "judge_lapse" {
		// The final database bit with unchanged J proves the lower lapse boundary.
		// The concurrent clock series bounds the complete-body endpoint H above.
		responseOK = responseOK && judgeUntil != nil && !final.Status.Judging &&
			answer.State == "pending" && !answer.JudgeDeciding && answer.ApproveURL != ""
		if responseVerdict == "PASS" && (len(snapshots) < 3 || !snapshots[0].Status.Judging || !snapshots[1].Status.Judging) {
			responseVerdict = "UNKNOWN"
			clockEvidence.Unknown = "initial and first fallback Status snapshots did not both prove an active hold"
		}
	} else {
		responseOK = responseOK && heldRetainsDeadline(answer, began, s.receiverDB.count(asked.RequestID)[0].At, wait)
		if name == "held_deadline" {
			responseOK = responseOK && answer.JudgeDeciding && final.Status.Judging && judgeUntil != nil
		}
	}
	if !responseOK {
		// A definite response/snapshot/stored invariant mismatch stays FAIL even
		// if clock evidence is ambiguous; never compare a public bit to itself.
		responseVerdict = "FAIL"
	}
	e.row(t, prefix+"response", responseVerdict, map[string]any{"answer": answer, "final_status_read": final,
		"clock": clockEvidence, "judge_until_db": judgeUntil,
		"client_elapsed_ms": answer.At.Sub(began).Milliseconds(), "ending_commit": commitAt})
	rows := s.receiverDB.count(asked.RequestID)
	cadenceOK, complete := true, true
	for i, row := range rows {
		if row.Failed || row.Done.IsZero() {
			t.Fatal("UNKNOWN: timer request-row execution did not complete successfully")
		}
		complete = complete && !row.Secret
		// Client start precedes the server's recorded arrival and readAt. Therefore
		// this is a strict external lower bound, with no wall-clock jitter allowance:
		// periodic read n cannot precede client-start+n*5s. The genuine final ending,
		// judge lapse and the one causally queued duplicate burst are not periodic.
		periodic := i - extraSnapshots
		last := i == len(rows)-1
		if i == 0 || periodic <= 0 || last && (ending || name == "judge_lapse" || wait%5 != 0) {
			continue
		}
		cadenceOK = cadenceOK && !row.At.Before(began.Add(time.Duration(periodic)*5*time.Second))
	}
	if name == "lost" || name == "reconnected" {
		// The ending is found by a periodic read, not a hint: its first reread must
		// retain the original five-second timer even after a listener reconnect.
		cadenceOK = cadenceOK && len(rows) == 2 && !rows[1].At.Before(began.Add(5*time.Second))
	}
	e.judge(t, prefix+"cadence", cadenceOK && complete, map[string]any{"request_rows": rows, "period_seconds": 5, "coalesced_nonperiodic_snapshots": extraSnapshots})
	e.judge(t, prefix+"budget", complete && len(rows) <= wait/5+2, map[string]any{"request_row_statements": len(rows), "wait_seconds": wait, "budget": wait/5 + 2})
}

func heldBlockedSecret(t *testing.T, root, inputs string, e *heldEvidence) {
	t.Helper()
	ctx, cancel := heldContext(t)
	defer cancel()
	s := heldStartStack(t, root, inputs, e)
	session := s.session(t, s.writer, "held-worker", "held-worker-session", "")
	asked := s.ask(t, s.writer, session, "HELD_HUMAN")
	if asked.State != "pending" {
		t.Fatal("blocked-worker request is not pending")
	}
	before := s.receiverStand.Events()
	gate, err := s.receiverStand.Arm(awstest.DescribeSecret, policytest.ID("HELD_BLOCKED"))
	if err != nil {
		t.Fatal("cannot arm canonical receiver AWS DescribeSecret gate")
	}
	defer gate.Release()
	e.row(t, "secret/started", "PASS", map[string]any{"receiver_pid": s.receiver.pid, "writer_pid": s.writer.pid,
		"request_id": asked.RequestID, "receiver_endpoint": s.receiverStand.URL(), "writer_endpoint": s.writerStand.URL(), "project_access": "unset"})
	// This is the writer's real authenticated POST reread. Its production Notifier
	// fans out; the receiver gets no HTTP reread and no direct synthetic secret hint.
	fanout := heldSignedCall(t, s.writer, session, http.MethodPost, "/v1/secrets/HELD_BLOCKED/reread", nil, false)()
	if !fanout.Complete || fanout.Status != http.StatusOK {
		t.Fatal("actual authenticated writer reread did not finish HTTP 200")
	}
	entry, err := gate.WaitEntered(ctx)
	if err != nil || entry.Status != http.StatusOK || entry.Operation != awstest.DescribeSecret {
		t.Fatal("actual receiver SDK operation did not enter successfully")
	}
	e.row(t, "secret/gate-entered", "PASS", entry)
	readStarted := time.Now()
	read, _ := heldStartRead(t, s.receiver, session, asked.RequestID, 20)
	heldAwait(t, ctx, "blocked worker's real held status snapshot", func() bool {
		rows := s.receiverDB.count(asked.RequestID)
		return len(rows) != 0 && !rows[0].Done.IsZero()
	})
	oneListener := len(s.receiverDB.listeners()) == 1
	_ = s.notes.drain(t, ctx, s.db)
	commit := s.writerDB.armCommit()
	defer commit.open()
	finished := heldLaunch(heldSignedCall(t, s.writer, session, http.MethodPost, "/v1/requests/"+asked.RequestID+"/cancel", nil, false))
	heldReceive(t, ctx, "blocked-worker writer's real pre-COMMIT gate", commit.entered)
	commit.open()
	heldReceive(t, ctx, "blocked-worker writer's real COMMIT", commit.done)
	operation := heldReceive(t, ctx, "blocked-worker writer's original cancel response", finished)
	if !commit.snapshot().Committed || !operation.Complete || operation.Status != http.StatusOK {
		t.Fatal("blocked-worker ending did not commit through the real API")
	}
	notes := s.notes.drain(t, ctx, s.db)
	bound := commit.snapshot().Released.Add(time.Second)
	if !bound.Before(readStarted.Add(5 * time.Second)) {
		t.Fatal("UNKNOWN: the notification wake window overlaps the default held-read fallback")
	}
	answer, _ := heldBefore(t, ctx, read, bound)
	stillHeld := true
	select {
	case <-gate.Done():
		stillHeld = false
	default:
	}
	releasedAt := time.Now()
	gate.Release()
	if answer.At.IsZero() {
		answer = heldReceive(t, ctx, "original held HTTP after SDK release", read)
	}
	// Collection may finish after release, but only a completion recorded before
	// both the unchanged deadline and the actual release can prove independence.
	beforeRelease := answer.Complete && !answer.At.After(bound) && answer.At.Before(releasedAt)
	e.judge(t, "secret/notifications", len(notes) == 1 && notes[0].ID == asked.RequestID && notes[0].PID == commit.snapshot().PID, notes)
	e.judge(t, "secret/http-before-release", beforeRelease && stillHeld, map[string]any{"response": answer,
		"gate_sequence": entry.Sequence, "gate_held_before_release": stillHeld, "bound_ms": 1000,
		"read_started_at": readStarted, "fallback_earliest_at": readStarted.Add(5 * time.Second),
		"bound_at": bound, "released_at": releasedAt, "commit": commit.snapshot()})
	stored := heldStoredRows(t, ctx, s.db, []string{asked.RequestID})[0]
	heldRequireResponse(t, answer)
	snapshots := heldResponseReads(t, s.receiverDB, asked.RequestID, readStarted, answer)
	final := snapshots[len(snapshots)-1]
	e.judge(t, "secret/http-complete", heldMatchesStored(answer, stored, final.Status, s.receiver.public) && answer.State == "cancelled",
		map[string]any{"answer": answer, "final_status_read": final})
	heldReceive(t, ctx, "exact acknowledged SDK HTTP handler completion", gate.Done())
	var worker map[string]any
	heldAwait(t, ctx, "actual receiver's fan-out worker completion log", func() bool {
		records := recordsWith(s.receiver.Output.String(), reread.ReadMessage, map[string]any{"secret": "HELD_BLOCKED", "cause": reread.CauseFanOut})
		if len(records) == 1 {
			worker = records[0]
			return true
		}
		return false
	})
	var completed awstest.ReadEvent
	noScheduledListing := true
	for _, event := range s.receiverStand.Events()[len(before):] {
		if event.Operation == awstest.ListSecrets && event.Phase == "arrived" {
			noScheduledListing = false
		}
		if event.Sequence == entry.Sequence && event.Phase == "completed" {
			completed = event
		}
	}
	// No full listing has started since bind, and this driver's only receiver HTTP
	// call was status GET. The attributable Describe belongs to RefreshOne in the
	// shared Hub's notification worker; the real fan-out completion line confirms it.
	sender, senderOK := worker["sender"].(string)
	e.judge(t, "secret/receiver-worker", noScheduledListing && senderOK && sender != "", map[string]any{
		"receiver_pid": s.receiver.pid, "gate_sequence": entry.Sequence, "no_receiver_http_reread": true,
		"no_scheduled_listing": noScheduledListing, "worker_sender": sender, "cause": worker["cause"]})
	e.judge(t, "secret/worker-complete", completed.Status == http.StatusOK && completed.Outcome == "written", completed)
	e.judge(t, "secret/one-listener", oneListener && len(s.receiverDB.listeners()) == 1,
		map[string]any{"receiver_listen_backends": s.receiverDB.listeners(), "channels": []string{requestwake.Channel, reread.Channel}})
}
