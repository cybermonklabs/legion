package intake

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAFailedIssueEventGoesOnlyToItsIssueArchitect(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, subject, eventID, reason string
		data                           func(*testing.T) []byte
		handled                        int32
		deliveries                     int
		settlements                    []routeSettlement
	}{
		{name: "a handler failure at the give-up bound", subject: "notifications.dispatch.issue.CAPTURE-3.issue.updated",
			eventID: "dispatch-15", reason: "bound", data: capturedIssueUpdatedEnvelope, handled: 2, deliveries: 2,
			settlements: []routeSettlement{{"MSG_NAKED", 1}, {"MSG_TERMINATED", 2}}},
		{name: "an event that does not decode", subject: "notifications.dispatch.issue.CAPTURE.CAPTURE-3.issue.updated",
			reason: "undecodable", data: func(*testing.T) []byte { return []byte("{") }, deliveries: 1,
			settlements: []routeSettlement{{"MSG_TERMINATED", 1}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			seedRecordedRouteIssue(t, pool)
			registerCaptureController(t, pool)
			js, _ := testJetStream(t)
			reports := watchRouteSettlements(t, js)
			mark := routeOutboxMark(t, pool)
			spec := boundSpec(&lockedBuffer{}, 2, time.Nanosecond)
			spec.AckWait = time.Minute
			var handled atomic.Int32
			defer startConsume(t, js, spec, pool, handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
				handled.Add(1)
				if issue, ok := fact.(DispatchIssue); !ok || issue.Key != "CAPTURE-3" {
					t.Errorf("the handler received %#v, want the Dispatch event of CAPTURE-3", fact)
				}
				return Result{}, errAlwaysFails
			}))()

			sent := publish(t, js, row.subject, row.data(t))
			var settled []routeSettlement
			for len(settled) < len(row.settlements) && (len(settled) == 0 || settled[len(settled)-1].kind != "MSG_TERMINATED") {
				settled = append(settled, nextRouteSettlement(t, reports, sent.Sequence))
			}
			if !slices.Equal(settled, row.settlements) {
				t.Fatalf("the broker settled stream sequence %d as %v, want %v", sent.Sequence, settled, row.settlements)
			}
			if got := handled.Load(); got != row.handled {
				t.Errorf("the handler ran %d times, want %d", got, row.handled)
			}
			given, found := routeRecordOf(t, pool, row.subject, sent.Sequence)
			if !found || !given.GivenUp() || string(given.GiveUpReason) != row.reason || given.Deliveries != row.deliveries || given.EventID != row.eventID {
				t.Errorf("the record = %+v (found %t), want event %q given up for %q at delivery %d", given, found, row.eventID, row.reason, row.deliveries)
			}
			rows := routeOutboxSince(t, pool, mark)
			if len(rows) != 1 || rows[0].lane != "notice" || rows[0].issue != "CAPTURE-3" || rows[0].kind != "event-given-up" ||
				rows[0].role != "architect" || rows[0].claim != "" {
				t.Fatalf("the outbox rows written = %+v, want one event-given-up notice to the architect of CAPTURE-3 and no controller copy", rows)
			}
			if !strings.Contains(rows[0].reason, row.subject) || !strings.Contains(rows[0].reason, row.eventID) {
				t.Errorf("the notice %q does not name the subject %s and event ID %q", rows[0].reason, row.subject, row.eventID)
			}
		})
	}
}

func TestAFailedEventNamingNoRecordedIssueIsDroppedWithALog(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, subject, eventID, why string
		data                        func(*testing.T) []byte
		handled                     int32
	}{
		{name: "an event of an issue the daemon has not recorded", subject: "notifications.dispatch.issue.CAPTURE-3.issue.updated",
			eventID: "dispatch-15", why: "the handler always fails", data: capturedIssueUpdatedEnvelope, handled: 1},
		{name: "an undecodable event of an issue the daemon has not recorded", subject: "notifications.dispatch.issue.CAPTURE-9.issue.updated",
			data: func(*testing.T) []byte { return []byte("{") }},
		{name: "an issue subject that names no issue", subject: "notifications.dispatch.issue.CAPTURE.issue.updated",
			data: capturedIssueUpdatedEnvelope},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			registerCaptureController(t, pool)
			js, _ := testJetStream(t)
			reports := watchRouteSettlements(t, js)
			mark := routeOutboxMark(t, pool)
			logs := &lockedBuffer{}
			spec := consumerSpec(logs)
			spec.AckWait = time.Minute
			var handled atomic.Int32
			defer startConsume(t, js, spec, pool, handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
				handled.Add(1)
				if issue, ok := fact.(DispatchIssue); !ok || issue.Key != "CAPTURE-3" {
					t.Errorf("the handler received %#v, want the Dispatch event of CAPTURE-3", fact)
				}
				return Result{}, errAlwaysFails
			}))()

			sent := publish(t, js, row.subject, row.data(t))
			if got := nextRouteSettlement(t, reports, sent.Sequence); got != (routeSettlement{"MSG_TERMINATED", 1}) {
				t.Fatalf("the broker settled stream sequence %d first as %v, want termination at delivery 1 with no retry", sent.Sequence, got)
			}
			if got := handled.Load(); got != row.handled {
				t.Errorf("the handler ran %d times, want %d", got, row.handled)
			}
			if records := intakeRecords(t, pool); len(records) != 0 {
				t.Errorf("intake_failures = %+v, want no record of the dropped event", records)
			}
			if rows := routeOutboxSince(t, pool, mark); len(rows) != 0 {
				t.Errorf("the outbox rows written = %+v, want no notice and no controller copy", rows)
			}
			line := routeDropLine(logs.String(), row.subject, sent.Sequence)
			switch {
			case line == "":
				t.Errorf("no log line says stream sequence %d on %s was dropped:\n%s", sent.Sequence, row.subject, logs)
			case row.eventID != "" && !strings.Contains(line+" ", " event_id="+row.eventID+" "):
				t.Errorf("the drop line %q does not name event %s", line, row.eventID)
			case row.why != "" && !strings.Contains(line, row.why):
				t.Errorf("the drop line %q does not say the delivery failed with %q", line, row.why)
			}
		})
	}
}

func TestAFailedAdmissionOfAnUnlabelledChildIsKeptForRetry(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedRecordedRouteIssue(t, pool)
	js, _ := testJetStream(t)
	reports := watchRouteSettlements(t, js)
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	spec.AckWait = time.Minute
	const child = "CAPTURE-4"
	const subject = "notifications.dispatch.issue.CAPTURE-4.issue.updated"
	var event json.RawMessage
	data := editedJSON(t, capturedIssueUpdatedEnvelope(t), func(envelope map[string]any) {
		envelope["topic"] = subject
		event = editedJSON(t, []byte(envelope["payload"].(string)), func(entry map[string]any) {
			entry["issue_key"] = child
			payload := entry["payload"].(map[string]any)
			payload["key"], payload["parent"], payload["labels"] = child, "CAPTURE-3", []string{}
		})
		envelope["payload"] = string(event)
	})
	spec.ReadDispatchEvent = func(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
		if key == child && id == 15 {
			return event, true, nil
		}
		return nil, false, nil
	}
	var handled atomic.Int32
	defer startConsume(t, js, spec, pool, handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
		if got, ok := fact.(DispatchIssue); !ok || got.Key != child || got.Parent != "CAPTURE-3" || got.HandedOver {
			t.Errorf("handled %#v; want the unlabelled child of CAPTURE-3", fact)
		}
		handled.Add(1)
		return Result{}, errAlwaysFails
	}))()
	sent := publish(t, js, subject, data)
	if got := nextRouteSettlement(t, reports, sent.Sequence); got != (routeSettlement{"MSG_NAKED", 1}) {
		t.Fatalf("settlement = %v; want the first failure of an admissible child retried", got)
	}
	if got, found := routeRecordOf(t, pool, subject, sent.Sequence); handled.Load() != 1 || !found || got.GivenUp() {
		t.Fatalf("handler ran %d times, saved failure = %+v (%t); want one failed apply and an open retry", handled.Load(), got, found)
	}
}

func TestAnUnownedIssueReadThatCannotBeRetriedDrops(t *testing.T) {
	t.Parallel()
	r := newReadBack(t)
	pair := readBackPair(t, "issue-updated")
	r.feed.fail(errFeedUnanswered)
	mark := routeOutboxMark(t, r.raw)
	stored := readBackNow.Add(-(notificationStreamMaxAge - 30*time.Second))
	delivery := r.deliver(r.message(pair.subject, pair.envelope, 17, stored))
	requireAsked(t, delivery, 0, 1, 0)
	r.requireReads(t, pair.asked())
	r.requireNothingHandled(t)
	if got := intakeRecords(t, r.raw); len(got) != 0 {
		t.Errorf("intake_failures after termination = %+v, want no retained record for the unowned issue", got)
	}
	if got := routeOutboxSince(t, r.raw, mark); len(got) != 0 {
		t.Errorf("notices after termination = %+v, want none", got)
	}
	requireDropLogged(t, r, pair.subject, 17)
}

func TestASweptUnownedIssueFailureIsNotKept(t *testing.T) {
	t.Parallel()
	r := newReadBack(t)
	pair := readBackPair(t, "issue-updated")
	r.feed.fail(errFeedUnanswered)
	first := r.deliver(r.message(pair.subject, pair.envelope, 18, readBackStored))
	requireAsked(t, first, 0, 0, 1)
	open, found := r.openFailure(18)
	if !found || open.GivenUp() {
		t.Fatalf("read failure before the consumer moved past it = %+v (found %t); want an open retry", open, found)
	}
	sweep := failureSweep{spec: r.run.spec, pool: r.pool}
	if err := sweep.giveUpPassed(t.Context(), []int64{open.ID}, readBackNow.Add(time.Second), 18); err != nil {
		t.Fatal(err)
	}
	if got := intakeRecords(t, r.raw); len(got) != 0 {
		t.Errorf("intake_failures after sweeping = %+v, want no retained record for the unowned issue", got)
	}
	requireDropLogged(t, r, pair.subject, 18)
}

func requireDropLogged(t *testing.T, r *readBack, subject string, seq uint64) {
	t.Helper()
	var found bool
	for _, line := range strings.Split(r.logs.String(), "\n") {
		var fields struct {
			Message string `json:"msg"`
			Subject string `json:"subject"`
			Seq     uint64 `json:"stream_seq"`
		}
		if json.Unmarshal([]byte(line), &fields) == nil && fields.Subject == subject && fields.Seq == seq &&
			strings.Contains(strings.ToLower(fields.Message), "drop") {
			found = true
		}
	}
	if !found {
		t.Errorf("no drop log for %s at stream sequence %d:\n%s", subject, seq, r.logs)
	}
}

func seedReadbackOwner(t *testing.T, r *readBack, key string) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), r.raw, func(tx pgx.Tx) error {
		_, err := recordtest.SeedAt(t.Context(), tx, record.NewStore(), record.Issue{
			Key: key, Tree: key, Project: "ACME", Title: "Legion's recorded issue", Generation: 1,
			Status: "in_progress", Rank: "U", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		}, phase.Implementing)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAFailedProjectScopedReadIsKeptForRetry(t *testing.T) {
	t.Parallel()
	t.Run("a project rank event beyond the horizon of Dispatch's log", func(t *testing.T) {
		t.Parallel()
		r := newRankReadBack(t, "ACME")
		subject, envelope := capturedProjectEnvelope(t)
		mark := routeOutboxMark(t, r.raw)
		first := r.deliver(r.message(subject, envelope, 10, readBackStored))
		requireRouteRetry(t, r, first, subject)
		r.setProjectAnswer(readBackCapture(t, "project-updated.log.json"))
		requireRouteAppliedOnRetry(t, r, first, ProjectUpdated{Project: "ACME", Seq: 2})
		if rows := routeOutboxSince(t, r.raw, mark); len(rows) != 0 {
			t.Errorf("the outbox rows written = %+v, want none for a project event kept for its retry", rows)
		}
	})
	t.Run("a watched foreign issue's rank cue whose read fails", func(t *testing.T) {
		t.Parallel()
		r := newRankReadBack(t, "RANK")
		pair := readBackPair(t, "issue-updated")
		var unanswered atomic.Bool
		unanswered.Store(true)
		read := r.run.spec.ReadDispatchEvent
		r.run.spec.ReadDispatchEvent = func(ctx context.Context, key string, id int64) (json.RawMessage, bool, error) {
			if unanswered.Load() {
				return nil, false, errors.New("Dispatch did not answer the read")
			}
			return read(ctx, key, id)
		}
		mark := routeOutboxMark(t, r.raw)
		first := r.deliver(r.message(pair.subject, pair.envelope, 10, readBackStored))
		requireRouteRetry(t, r, first, pair.subject)
		unanswered.Store(false)
		r.setIssueAnswer(readBackCapture(t, "issue-updated.ids.json"))
		requireRouteAppliedOnRetry(t, r, first, ForeignIssue{Key: "ACME-1", Seq: 2, Status: "todo", Blockers: []string{}})
		if rows := routeOutboxSince(t, r.raw, mark); len(rows) != 0 {
			t.Errorf("the outbox rows written = %+v, want none for a rank cue kept for its retry", rows)
		}
	})
}

func TestAFailedGitHubEventIsNotRoutedByItsBranchOrPullRequest(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	recordPullRequest(t, pool, "CAPTURE-3", 42)
	registerCaptureController(t, pool)
	js, _ := testJetStream(t)
	reports := watchRouteSettlements(t, js)
	mark := routeOutboxMark(t, pool)
	spec := boundSpec(&lockedBuffer{}, 2, time.Nanosecond)
	spec.AckWait = time.Minute
	var handled atomic.Int32
	defer startConsume(t, js, spec, pool, handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
		handled.Add(1)
		if pr, ok := fact.(PullRequestOpened); !ok || pr.Number != 42 || pr.Branch != "legion/CAPTURE-3" {
			t.Errorf("the handler received %#v, want the opened pull request #42 on legion/CAPTURE-3", fact)
		}
		return Result{}, errAlwaysFails
	}))()

	sent := publish(t, js, "notifications.github.sjawhar.legion.pr.42", githubEventEnvelope(t, "route-pr-opened", map[string]any{
		"kind": "pr", "action": "opened", "number": "42", "head_ref": "legion/CAPTURE-3",
		"head_repo": "sjawhar/legion", "head_sha": "head-42", "base_ref": "main",
	}))
	for settled := false; !settled; {
		got := nextRouteSettlement(t, reports, sent.Sequence)
		switch {
		case got.kind == "MSG_TERMINATED" && got.deliveries <= 2:
			settled = true
		case got.kind == "MSG_NAKED" && got.deliveries < 2:
		default:
			t.Fatalf("the broker settled stream sequence %d as %v, want it terminated by delivery 2, the give-up bound, and not retried past it", sent.Sequence, got)
		}
	}
	if handled.Load() == 0 {
		t.Error("the handler never received the pull request event")
	}
	if rows := routeOutboxSince(t, pool, mark); len(rows) != 0 {
		t.Fatalf("the outbox rows written = %+v, want none: the branch and the recorded pull request name CAPTURE-3, but the event names no Legion issue, and nothing goes to the controller", rows)
	}
}

type routeSettlement struct {
	kind       string
	deliveries uint64
}

func watchRouteSettlements(t *testing.T, js jetstream.JetStream) *nats.Subscription {
	t.Helper()
	reports, err := js.Conn().SubscribeSync("$JS.EVENT.ADVISORY.CONSUMER.*.ENVOY_NOTIFICATIONS.*")
	if err != nil {
		t.Fatalf("subscribe to the broker's settlement reports: %v", err)
	}
	if err := js.Conn().FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the settlement subscription: %v", err)
	}
	return reports
}

func nextRouteSettlement(t *testing.T, reports *nats.Subscription, seq uint64) routeSettlement {
	t.Helper()
	ctx := testwait.Context(t)
	for {
		report, err := reports.NextMsgWithContext(ctx)
		if err != nil {
			t.Fatalf("the broker reported no termination or negative acknowledgement of stream sequence %d: %v", seq, err)
		}
		kind := strings.Split(report.Subject, ".")[4]
		if kind != "MSG_NAKED" && kind != "MSG_TERMINATED" {
			continue
		}
		var settled struct {
			StreamSeq  uint64 `json:"stream_seq"`
			Deliveries uint64 `json:"deliveries"`
		}
		if err := json.Unmarshal(report.Data, &settled); err != nil {
			t.Fatalf("decode the broker's settlement report %s: %v", report.Data, err)
		}
		if settled.StreamSeq == seq {
			return routeSettlement{kind: kind, deliveries: settled.Deliveries}
		}
	}
}

type routeOutboxRow struct {
	lane, issue, kind, role, claim, reason string
}

func routeOutboxMark(t *testing.T, pool *pgxpool.Pool) int64 {
	t.Helper()
	var mark int64
	if err := pool.QueryRow(testwait.Context(t), `select coalesce(max(id), 0) from outbox`).Scan(&mark); err != nil {
		t.Fatalf("read the last outbox row: %v", err)
	}
	return mark
}

func routeOutboxSince(t *testing.T, pool *pgxpool.Pool, mark int64) []routeOutboxRow {
	t.Helper()
	rows, err := pool.Query(testwait.Context(t), `select kind, issue, coalesce(payload->>'kind', ''), coalesce(payload->>'role', ''),
		coalesce(payload->>'claim', ''), coalesce(payload->>'reason', '') from outbox where id > $1 order by id`, mark)
	if err != nil {
		t.Fatalf("read the outbox rows written: %v", err)
	}
	defer rows.Close()
	var written []routeOutboxRow
	for rows.Next() {
		var row routeOutboxRow
		if err := rows.Scan(&row.lane, &row.issue, &row.kind, &row.role, &row.claim, &row.reason); err != nil {
			t.Fatalf("read an outbox row: %v", err)
		}
		written = append(written, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the outbox rows: %v", err)
	}
	return written
}

func routeRecordOf(t *testing.T, pool *pgxpool.Pool, subject string, seq uint64) (record.IntakeFailure, bool) {
	t.Helper()
	for _, failure := range intakeRecords(t, pool) {
		if failure.Subject == subject && failure.StreamSeq == seq {
			return failure, true
		}
	}
	return record.IntakeFailure{}, false
}

func seedRecordedRouteIssue(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := testwait.Context(t)
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		_, err := recordtest.SeedAt(ctx, tx, record.NewStore(), record.Issue{Key: "CAPTURE-3", Tree: "CAPTURE-3", Project: "CAPTURE",
			Title: "CAPTURE-3", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", Repo: "sjawhar/legion",
			DefaultBranch: "main", GitHubRepo: "sjawhar/legion"}, phase.Implementing)
		return err
	}); err != nil {
		t.Fatalf("record CAPTURE-3: %v", err)
	}
}

func routeDropLine(logs, subject string, seq uint64) string {
	for _, line := range strings.Split(logs, "\n") {
		fields := line + " "
		if strings.Contains(fields, " subject="+subject+" ") && strings.Contains(fields, " stream_seq="+strconv.FormatUint(seq, 10)+" ") &&
			strings.Contains(strings.ToLower(line), "drop") {
			return line
		}
	}
	return ""
}

func requireRouteRetry(t *testing.T, r *rankReadBack, d *fakeDelivery, subject string) {
	t.Helper()
	if acks, terms, naks := d.asked(); acks != 0 || terms != 0 || len(naks) != 1 {
		t.Fatalf("the delivery whose read failed asked JetStream for %d acknowledgements, %d terminations and naks %v, want one nak and no drop",
			acks, terms, naks)
	}
	r.requireNothingHandled(t)
	if open, found := routeRecordOf(t, r.raw, subject, 10); !found || open.GivenUp() || open.Deliveries != 1 {
		t.Fatalf("the record = %+v (found %t), want the open failure of delivery 1 kept for its retry", open, found)
	}
}

func requireRouteAppliedOnRetry(t *testing.T, r *rankReadBack, first *fakeDelivery, want Fact) {
	t.Helper()
	again := r.deliver(first.deliveredAgain(2))
	if acks, terms, naks := again.asked(); acks != 1 || terms != 0 || len(naks) != 0 {
		t.Fatalf("the retry asked JetStream for %d acknowledgements, %d terminations and naks %v, want one acknowledgement", acks, terms, naks)
	}
	r.requireApplied(t, want)
}
