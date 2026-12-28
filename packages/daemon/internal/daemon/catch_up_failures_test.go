package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type caughtUpFailure struct {
	ID      string    `json:"id"`
	Role    string    `json:"role"`
	Session string    `json:"session"`
	Cause   string    `json:"cause"`
	At      time.Time `json:"at"`
}

type caughtUp struct {
	Reason  string `json:"reason"`
	CatchUp struct {
		Failures      []caughtUpFailure `json:"failures"`
		FailuresTotal int               `json:"failures_total"`
	} `json:"catch_up"`
}

func roleFailedEvent(t *testing.T, seq int64, failure caughtUpFailure) json.RawMessage {
	t.Helper()
	encoded, err := json.Marshal(map[string]any{"seq": seq, "type": "issue.role_failed", "issue_key": "LEGION-2", "payload": map[string]any{
		"key": "LEGION-2", "id": failure.ID, "role": failure.Role, "session": failure.Session, "cause": failure.Cause, "at": failure.At,
	}})
	if err != nil {
		t.Fatalf("encode the issue.role_failed event: %v", err)
	}
	return encoded
}

func catchUpOverFailures(t *testing.T, d *outboxDispatch, queued []map[string]any) caughtUp {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
	subArchitectOn(t, sup, supervise.StateReady, 1)
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", subArchitectCatchUp(1, 1), time.Now()))
	if len(queued) > 0 {
		payload, err := json.Marshal(map[string]any{"issue": "LEGION-2", "failures": queued})
		if err != nil {
			t.Fatalf("encode the queued failures: %v", err)
		}
		if _, err := pool.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('role_holders_publish', 'LEGION-2', $1::jsonb, 0, $2, '')`, string(payload), time.Now().Add(time.Hour)); err != nil {
			t.Fatalf("queue the role-holders publication that carries the unsent failures: %v", err)
		}
	}
	publisher := &holderPublisher{}
	runner := &outbox{log: slog.New(slog.NewTextHandler(io.Discard, nil)), pool: pool, dispatch: d, dispatchProject: "LEGION", records: records,
		notices: publisher, supervisor: sup, project: "legion", now: time.Now, engine: wakeEngine(records, nil, time.Now),
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}

	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the catch-up: %v", err)
	}
	_, delivered := publisher.snapshot()
	if got := fmt.Sprint(deliveredKinds(t, delivered)); got != "[catch-up to LEGION-2]" {
		t.Fatalf("delivered %s, want the catch-up on the sub-architect's topic alone", got)
	}
	encoded, err := json.Marshal(delivered[0].payload)
	if err != nil {
		t.Fatalf("encode the delivered catch-up: %v", err)
	}
	var got caughtUp
	if err := json.Unmarshal(encoded, &got); err != nil {
		t.Fatalf("decode the delivered catch-up %s: %v", encoded, err)
	}
	return got
}

func failureIDs(failures []caughtUpFailure) []string {
	ids := make([]string, len(failures))
	for i, failure := range failures {
		ids[i] = failure.ID
	}
	return ids
}

func TestAnArchitectsCatchUpListsThePriorFailuresOfItsIssuesRoles(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	const reason = "the issues under LEGION-2, which you own, at generation 1 as the daemon records them now; start or resume your issue as your role says"

	t.Run("the failures Dispatch records and the ones still queued, newest first", func(t *testing.T) {
		start := caughtUpFailure{ID: "legion-LEGION-2-architect:start:2026-12-28T09:00:00Z", Role: "architect", Cause: "the launch was refused", At: at}
		death := caughtUpFailure{ID: "legion-LEGION-2-implementer:death:2026-12-28T09:10:00Z", Role: "implementer", Session: "ses_impl",
			Cause: "the process died with work outstanding", At: at.Add(10 * time.Minute)}
		comment, err := json.Marshal(map[string]any{"seq": 1, "type": "comment.created", "issue_key": "LEGION-2", "payload": map[string]any{"body": "a comment"}})
		if err != nil {
			t.Fatal(err)
		}
		d := &outboxDispatch{t: t, events: []json.RawMessage{comment, roleFailedEvent(t, 2, start), roleFailedEvent(t, 3, death)}}
		exitAt := at.Add(20 * time.Minute)
		long := strings.Repeat("x", 3000)
		got := catchUpOverFailures(t, d, []map[string]any{
			{"claim": "legion-LEGION-2-implementer", "role": "implementer", "kind": "death", "cause": death.Cause, "at": death.At, "session": "ses_impl"},
			{"claim": "legion-LEGION-2-architect", "role": "architect", "kind": "exit", "cause": long, "at": exitAt, "session": "ses_sub"},
		})

		want := []string{"legion-LEGION-2-architect:exit:2026-12-28T09:20:00Z", death.ID, start.ID}
		if ids := failureIDs(got.CatchUp.Failures); fmt.Sprint(ids) != fmt.Sprint(want) || got.CatchUp.FailuresTotal != 3 {
			t.Fatalf("the catch-up lists failures %q of %d, want %q of 3: Dispatch's two records and the queued exit, the queued death once, newest first",
				ids, got.CatchUp.FailuresTotal, want)
		}
		if exit := got.CatchUp.Failures[0]; exit.Role != "architect" || exit.Session != "ses_sub" || !exit.At.Equal(exitAt) ||
			len(exit.Cause) > 2000 || !strings.HasPrefix(exit.Cause, "xxx") {
			t.Fatalf("the queued exit reads %+v (cause of %d bytes), want the architect's session ses_sub at %s, its cause cut to Dispatch's 2000 bytes",
				exit, len(exit.Cause), exitAt)
		}
		if !strings.HasPrefix(got.Reason, reason) ||
			!strings.Contains(got.Reason, "3 failed or unproductive exits of the roles of LEGION-2 are on record; `failures` lists them, newest first.") {
			t.Fatalf("the catch-up reason is %q, want the tree's reason and then the three failures named", got.Reason)
		}
	})

	t.Run("the newest 20 and where the rest are read", func(t *testing.T) {
		var events []json.RawMessage
		for i := range 22 {
			failed := at.Add(time.Duration(i) * time.Minute)
			events = append(events, roleFailedEvent(t, int64(i+1), caughtUpFailure{
				ID: "legion-LEGION-2-architect:start:" + failed.Format(time.RFC3339Nano), Role: "architect", Cause: fmt.Sprintf("start %d was refused", i), At: failed}))
		}
		got := catchUpOverFailures(t, &outboxDispatch{t: t, events: events}, nil)

		failures := got.CatchUp.Failures
		if len(failures) != 20 || got.CatchUp.FailuresTotal != 22 || failures[0].Cause != "start 21 was refused" || failures[19].Cause != "start 2 was refused" {
			t.Fatalf("the catch-up lists %d failures of %d (%q), want the newest 20 of 22, from start 21 down to start 2",
				len(failures), got.CatchUp.FailuresTotal, failureIDs(failures))
		}
		if !strings.Contains(got.Reason, "22 failed or unproductive exits of the roles of LEGION-2 are on record; `failures` lists the newest 20, newest first. "+
			"Read the rest in Dispatch, as the `issue.role_failed` events of LEGION-2.") {
			t.Fatalf("the catch-up reason is %q, want it to name the 22 failures, the 20 listed and where the rest are read", got.Reason)
		}
	})

	t.Run("a failed read of Dispatch still lists the queued ones", func(t *testing.T) {
		d := &outboxDispatch{t: t, eventsErr: errors.New("dispatch answered 503")}
		got := catchUpOverFailures(t, d, []map[string]any{
			{"claim": "legion-LEGION-2-tester", "role": "tester", "kind": "retired", "cause": "retired after prompt failures", "at": at, "session": "ses_test"},
		})

		if ids := failureIDs(got.CatchUp.Failures); fmt.Sprint(ids) != "[legion-LEGION-2-tester:retired:2026-12-28T09:00:00Z]" || got.CatchUp.FailuresTotal != 1 {
			t.Fatalf("the catch-up lists failures %q of %d, want the queued retirement alone", ids, got.CatchUp.FailuresTotal)
		}
		if !strings.Contains(got.Reason, "The daemon could not read the failures Dispatch records for LEGION-2") ||
			!strings.Contains(got.Reason, "read the `issue.role_failed` events of LEGION-2 in Dispatch") {
			t.Fatalf("the catch-up reason is %q, want it to say the read of Dispatch's records failed and where to read them", got.Reason)
		}
	})

	t.Run("no failure leaves the catch-up as it was", func(t *testing.T) {
		got := catchUpOverFailures(t, &outboxDispatch{t: t}, nil)

		if len(got.CatchUp.Failures) != 0 || got.CatchUp.FailuresTotal != 0 || got.Reason != reason {
			t.Fatalf("the catch-up lists %d failures of %d with reason %q, want none and the tree's reason alone",
				len(got.CatchUp.Failures), got.CatchUp.FailuresTotal, got.Reason)
		}
	})
}
