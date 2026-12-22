package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// laneReport is the listener's report of a failed role-lane forward, as
// packages/envoy/cmd/listener/delivery.go publishes it: an envoy envelope whose payload names the
// original topic, summary, payload and dedupe key, the session the forward went to, and the reason.
type laneReport struct {
	eventID, reason, topic, summary string
	payload                         any
	key, recipient                  string
}

func (r laneReport) envelope(t *testing.T) []byte {
	t.Helper()
	encoded, err := json.Marshal(r.payload)
	if err != nil {
		t.Fatalf("encode payload: %v", err)
	}
	exception, err := json.Marshal(map[string]string{"original_topic": r.topic, "event_id": "evt-original", "reason": r.reason, "recipient_session": r.recipient,
		"payload_summary": r.summary, "payload": string(encoded), "dedupe_key": r.key})
	if err != nil {
		t.Fatalf("encode exception: %v", err)
	}
	envelope, err := json.Marshal(map[string]any{"event_id": r.eventID, "source": "envoy", "topic": "notifications.envoy.exceptions." + r.topic, "payload": string(exception)})
	if err != nil {
		t.Fatalf("encode envelope: %v", err)
	}
	return envelope
}

// architectClaimOn creates issue's architect claim in state, registered as session.
func architectClaimOn(t *testing.T, sup *supervisor, issue string, state supervise.ClaimState, session string) {
	t.Helper()
	if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{
		Token: mustClaimToken(t, issue, claim.RoleArchitect), Project: "legion", Tree: "LEGION-1", Issue: issue, Role: claim.RoleArchitect, State: state, Session: session,
	}, ""); err != nil {
		t.Fatalf("create the architect claim of %s: %v", issue, err)
	}
}

// queuedNotices is every queued notice row, as "<kind> on <issue>" with its payload.
func queuedNotices(t *testing.T, pool *store.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), "select issue, payload::text from outbox where kind = 'notice' order by id")
	if err != nil {
		t.Fatalf("read notice rows: %v", err)
	}
	defer rows.Close()
	got := []string{}
	for rows.Next() {
		var issue, payload string
		if err := rows.Scan(&issue, &payload); err != nil {
			t.Fatalf("scan notice row: %v", err)
		}
		got = append(got, issue+" "+payload)
	}
	return got
}

// A notice the listener accepted but could not forward to the owning architect's session is queued
// again, counted as one re-send and published under the key of the row it copies, so a session that
// did get the forward recognises the copy. Every report is queued, a late receipt from the claim's
// own session too: a Go relaunch resumes the session id, so that report may come from the stopped
// process. The first copy is due at once when the architect's agent has said it is ready
// (supervise.SaidReady), whichever session the forward went to, since that ready will not come
// again to release it; otherwise it waits the first re-send delay.
func TestANoticeTheListenerCouldNotForwardIsQueuedAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, reason       string
		architect          supervise.ClaimState
		session, recipient string
		due                time.Duration
	}{
		{"a failed forward to the live session", "delivery_failed", supervise.StateWorking, "ses_live", "ses_live", 0},
		{"a late receipt from the live session", "receipt_timeout", supervise.StateIdle, "ses_live", "ses_live", 0},
		{"a holder that lapsed, the role taken since", "no_holder", supervise.StateWorking, "ses_live", "", 0},
		{"a holder that lapsed, the claim relaunching", "no_holder", supervise.StateLaunching, "", "", noticeReholdDelays[0]},
		{"a late receipt while the claim relaunches", "receipt_timeout", supervise.StateLaunching, "", "ses_stopped", noticeReholdDelays[0]},
		{"a late receipt from the stopped session after the new one registered", "receipt_timeout", supervise.StateRegistered, "ses_new", "ses_stopped", noticeReholdDelays[0]},
		{"a late receipt from the stopped session after the new one is ready", "receipt_timeout", supervise.StateReady, "ses_new", "ses_stopped", 0},
		{"a late receipt from a resumed session before it said ready", "receipt_timeout", supervise.StateRegistered, "ses_arch", "ses_arch", noticeReholdDelays[0]},
		{"a late receipt from a resumed session that said ready inside the receipt window", "receipt_timeout", supervise.StateReady, "ses_arch", "ses_arch", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaimOn(t, sup, "LEGION-1", tc.architect, tc.session)
			clock := time.Now()
			publisher := &holderPublisher{}
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion",
				now: func() time.Time { return clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}
			notice := record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}
			key := keptNoticeKey(t, pool, 7, clock.Add(-time.Minute))
			report := laneReport{"evt-exception", tc.reason, architectTopic(t, "LEGION-1"), "pull-request-missing on LEGION-2", notice, key, tc.recipient}

			if err := runner.rehold(context.Background(), report.envelope(t)); err != nil {
				t.Fatalf("rehold: %v", err)
			}
			var nextAt time.Time
			if err := pool.QueryRow(context.Background(), "select next_at from outbox where kind = 'notice'").Scan(&nextAt); err != nil {
				t.Fatalf("read the re-held row: %v", err)
			}
			want := `LEGION-2 {"kind": "pull-request-missing", "role": "architect", "reason": "no pull request", "resends": 1, "resend_of": 7}`
			if got := queuedNotices(t, pool); len(got) != 1 || got[0] != want || !nextAt.Equal(clock.Add(tc.due).Truncate(time.Microsecond)) {
				t.Fatalf("queued %v due %s; want %s, counted as one re-send, copying row 7, due %s", got, nextAt, want, clock.Add(tc.due))
			}

			if tc.due > 0 {
				if err := runner.RunOnce(context.Background()); err != nil {
					t.Fatalf("run before it is due: %v", err)
				}
				if _, delivered := publisher.snapshot(); len(delivered) != 0 {
					t.Fatalf("delivered %+v before the re-hold delay passed", delivered)
				}
				clock = clock.Add(tc.due)
			}
			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatalf("run once due: %v", err)
			}
			_, delivered := publisher.snapshot()
			if fmt.Sprint(deliveredKinds(t, delivered)) != "[pull-request-missing to LEGION-1]" || outboxRows(t, pool) != 0 {
				t.Fatalf("delivered %v with %d rows left, want the re-held notice at the root architect", deliveredKinds(t, delivered), outboxRows(t, pool))
			}
			if sent := delivered[0]; sent.key != key || sent.payload.(record.Notice).ResendOf != 0 {
				t.Fatalf("the copy went out under key %q with payload %+v; want %s, the key of row 7, and the notice without the row it copies", sent.key, sent.payload, key)
			}
		})
	}
}

// A notice queued again (rehold) runs as every row does, on its lane: the re-hold's commit wakes
// the lane, which publishes a copy due at once with no restart and no sweep fired; a copy due after
// the re-send delay is held, its lane's wait armed for the delay, and goes once the delay has
// passed on the clock.
func TestAReheldNoticeIsPublishedByItsLaneWithoutASweep(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, reason       string
		architect          supervise.ClaimState
		session, recipient string
		delayed            bool
	}{
		{"a copy due at once", "delivery_failed", supervise.StateWorking, "ses_live", "ses_live", false},
		{"a copy due after the re-send delay", "no_holder", supervise.StateLaunching, "", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			noticeTree(t, pool, record.NewStore(), false)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaimOn(t, sup, "LEGION-1", tc.architect, tc.session)
			clock := microClock()
			publisher := &holderPublisher{}
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", notices: publisher, supervisor: sup, project: "legion", owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
			runner.records = wakingRecords(runner)
			runLanes(t, runner, clock)

			notice := record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}
			key := keptNoticeKey(t, pool, 7, time.Now().Add(-time.Minute))
			report := laneReport{"evt-exception", tc.reason, architectTopic(t, "LEGION-1"), "pull-request-missing on LEGION-2", notice, key, tc.recipient}
			delay := noticeReholdDelays[0]
			_, delaysBefore := clock.armed(delay)
			if err := runner.rehold(context.Background(), report.envelope(t)); err != nil {
				t.Fatalf("rehold: %v", err)
			}
			if tc.delayed {
				testwait.Eventually(t, "the lane armed its wait for the re-send delay", func() bool {
					_, total := clock.armed(delay)
					return total == delaysBefore+1
				})
				if _, delivered := publisher.snapshot(); len(delivered) != 0 || outboxRows(t, pool) != 1 {
					t.Fatalf("delivered %+v with %d rows left before the re-send delay passed, want nothing and the copy held", delivered, outboxRows(t, pool))
				}
				clock.advance(delay)
				if fired := clock.fire(delay); fired == 0 {
					t.Fatal("no timer armed for the re-send delay fired")
				}
			}
			testwait.Eventually(t, "the re-held notice was published", func() bool {
				_, delivered := publisher.snapshot()
				return len(delivered) == 1 && outboxRows(t, pool) == 0
			})
			_, delivered := publisher.snapshot()
			if fmt.Sprint(deliveredKinds(t, delivered)) != "[pull-request-missing to LEGION-1]" || delivered[0].key != key {
				t.Fatalf("delivered %v under key %q, want the re-held notice at the root architect under %s, the key of the row it copies", deliveredKinds(t, delivered), delivered[0].key, key)
			}
			if _, sweeps := clock.armed(outboxLease); !tc.delayed && sweeps != 1 {
				t.Fatalf("sweep timers armed = %d, want the one Run armed at boot and never fired", sweeps)
			}
		})
	}
}

// The listener's report echoes the summary and dedupe key the executor published the notice with,
// and the re-hold reads both back: a report of the executor's own publish is queued again.
func TestAReportOfTheExecutorsOwnPublishIsQueuedAgain(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, "LEGION-1", supervise.StateWorking, "ses_live")
	publisher := &holderPublisher{}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}, time.Now()))
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("publish the notice: %v", err)
	}
	_, delivered := publisher.snapshot()
	if len(delivered) != 1 {
		t.Fatalf("published %+v; want the one notice", delivered)
	}
	sent := delivered[0]
	report := laneReport{"evt-exception", "delivery_failed", sent.topic, sent.message, sent.payload, sent.key, "ses_live"}
	if err := runner.rehold(context.Background(), report.envelope(t)); err != nil {
		t.Fatalf("rehold: %v", err)
	}
	published, _, _ := record.ParseOutboxKey(sent.key)
	want := fmt.Sprintf(`LEGION-2 {"kind": "pull-request-missing", "role": "architect", "reason": "no pull request", "resends": 1, "resend_of": %d}`, published)
	if got := queuedNotices(t, pool); len(got) != 1 || got[0] != want {
		t.Fatalf("after a report of the publish %+v, queued %v; want %s", sent, got, want)
	}
}

// Only a failed forward of this daemon's notice about an issue of its project, to an architect of
// its project, is queued again. Any other report — another project's role or issue, a phase
// worker's role, the merge queue's READY, another publisher's key, a summary that is not the
// executor's own, a payload that is not a notice — is someone else's, and changes nothing.
func TestAReportThatIsNotAFailedNoticeForwardChangesNothing(t *testing.T) {
	t.Parallel()
	notice := record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}
	root := "notifications.role.legion-legion-legion-1-architect"
	for _, tc := range []struct {
		name   string
		report laneReport
	}{
		{"another project's architect", laneReport{"evt-exception", "delivery_failed", "notifications.role.legion-other-legion-1-architect", "pull-request-missing on LEGION-2", notice, "legion-outbox:7", "ses_live"}},
		{"another project's issue", laneReport{"evt-exception", "delivery_failed", root, "pull-request-missing on OTHER-2", notice, "legion-outbox:7", "ses_live"}},
		{"a phase worker's role", laneReport{"evt-exception", "delivery_failed", "notifications.role.legion-legion-legion-2-planner", "pull-request-missing on LEGION-2", notice, "legion-outbox:7", "ses_live"}},
		{"the merge queue's READY", laneReport{"evt-exception", "delivery_failed", "notifications.role.merge-queue", "READY #42 at abc123", "READY #42 at abc123", "legion-outbox:7", "ses_live"}},
		{"another publisher's key", laneReport{"evt-exception", "delivery_failed", root, "pull-request-missing on LEGION-2", notice, "envoy.agent.42", "ses_live"}},
		{"a summary of another kind", laneReport{"evt-exception", "delivery_failed", root, "held on LEGION-2", notice, "legion-outbox:7", "ses_live"}},
		{"a summary naming no issue", laneReport{"evt-exception", "delivery_failed", root, "pull-request-missing on everything", notice, "legion-outbox:7", "ses_live"}},
		{"a payload that is not a notice", laneReport{"evt-exception", "delivery_failed", root, "pull-request-missing on LEGION-2", map[string]string{"kind": "pull-request-missing", "packet": "READY"}, "legion-outbox:7", "ses_live"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaimOn(t, sup, "LEGION-1", supervise.StateWorking, "ses_live")
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: record.NewStore(), supervisor: sup, project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			if err := runner.rehold(context.Background(), tc.report.envelope(t)); err != nil {
				t.Fatalf("rehold: %v", err)
			}
			if got := queuedNotices(t, pool); len(got) != 0 {
				t.Fatalf("queued %v, want nothing", got)
			}
		})
	}
}

// The listener refuses a publish to a role no live session holds and reports it on the same lane
// (packages/envoy/cmd/listener/api.go, publishHandler), with the refusal's own reason. The
// executor's own notice publishes are refused that way whenever their architect holds no role, so
// this is routine rather than exceptional: the row was answered 404 and is still held, retrying on
// its own backoff, so the report queues no copy — which would send the notice twice — and raises no
// error, since calling a well-formed report malformed would log one ERROR per refusal on the lane
// an operator watches for real re-hold failures. Every other reason is still refused.
func TestAReportOfAPublishTheListenerRefusedQueuesNothingAndIsNoError(t *testing.T) {
	t.Parallel()
	notice := record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}
	topic := "notifications.role.legion-legion-legion-1-architect"
	for _, tc := range []struct {
		name, reason, recipient string
		refused                 bool
	}{
		{"a role nothing claims", "unclaimed", "", true},
		{"a claim whose holder is no longer live", "holder_lapsed", "ses_lapsed", true},
		{"a reason this daemon does not know", "some_new_reason", "ses_live", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaimOn(t, sup, "LEGION-1", supervise.StateWorking, "ses_live")
			var logged bytes.Buffer
			runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION", records: records,
				supervisor: sup, project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			report := laneReport{"evt-refused", tc.reason, topic, "pull-request-missing on LEGION-2", notice, "legion-outbox:7", tc.recipient}

			err := runner.rehold(context.Background(), report.envelope(t))
			if tc.refused && err != nil {
				t.Fatalf("rehold a %s report = %v, want no error", tc.reason, err)
			}
			if !tc.refused && err == nil {
				t.Fatalf("rehold a %s report = nil, want it refused as malformed", tc.reason)
			}
			if got := queuedNotices(t, pool); len(got) != 0 {
				t.Fatalf("queued %v after a %s report, want nothing: its row retries on its own", got, tc.reason)
			}
			// The handler is at slog's default Info level, so the quiet branch's debug line is the only
			// thing it may say: any louder line, a WARN included, is one every few hundred
			// milliseconds at hundreds of unheld roles, about a state the executor already handles.
			if tc.refused && logged.Len() != 0 {
				t.Fatalf("a %s report logged at Info or above, want nothing:\n%s", tc.reason, logged.String())
			}
		})
	}
}

// One published copy of a row is queued again once, however many reports name it: a publish whose
// 200 was lost is retried under the same row key, and the listener reports each failed forward
// with a fresh event id. A copy is published under the key of the row it copies, so the report of
// the copy is queued again too. A report that cannot be read is refused.
func TestARowCopyIsQueuedOnceAndAnUnreadableReportIsRefused(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: record.NewStore(), supervisor: sup, project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	notice := record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}
	for _, eventID := range []string{"evt-first-forward", "evt-retried-forward", "evt-retried-forward"} {
		report := laneReport{eventID, "delivery_failed", "notifications.role.legion-legion-legion-1-architect", "pull-request-missing on LEGION-2", notice, "legion-outbox:7", "ses_live"}
		if err := runner.rehold(context.Background(), report.envelope(t)); err != nil {
			t.Fatalf("rehold: %v", err)
		}
	}
	if got := queuedNotices(t, pool); len(got) != 1 {
		t.Fatalf("queued %v after three reports of one row copy, want one row", got)
	}
	copied := notice
	copied.Resends = 1
	report := laneReport{"evt-copy-forward", "delivery_failed", "notifications.role.legion-legion-legion-1-architect", "pull-request-missing on LEGION-2", copied, "legion-outbox:7", "ses_live"}
	if err := runner.rehold(context.Background(), report.envelope(t)); err != nil {
		t.Fatalf("rehold the copy: %v", err)
	}
	if got := queuedNotices(t, pool); len(got) != 2 {
		t.Fatalf("queued %v after a report of the copy, want its copy too", got)
	}
	for _, malformed := range [][]byte{[]byte("not json"), []byte(`{"event_id":"evt-2","source":"agent","payload":"{}"}`), []byte(`{"event_id":"evt-3","source":"envoy","payload":"not json"}`)} {
		if err := runner.rehold(context.Background(), malformed); err == nil {
			t.Fatalf("rehold(%s) = nil, want a refusal", malformed)
		}
	}
	if got := queuedNotices(t, pool); len(got) != 2 {
		t.Fatalf("queued %v after the malformed reports, want still two rows", got)
	}
}

// A notice is queued again at most three times, as the TypeScript daemon re-sends one at most three
// times: a holder that keeps its registration alive but never confirms a delivery would otherwise
// be sent copies without end. The report of the third copy is logged once and queues nothing.
func TestANoticeIsQueuedAgainAtMostThreeTimes(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	var logged bytes.Buffer
	runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION", records: record.NewStore(), supervisor: sup, project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	topic := "notifications.role.legion-legion-legion-1-architect"
	second := laneReport{"evt-second", "delivery_failed", topic, "pull-request-missing on LEGION-2", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Resends: 2}, "legion-outbox:7", "ses_live"}
	if err := runner.rehold(context.Background(), second.envelope(t)); err != nil {
		t.Fatalf("rehold the second copy: %v", err)
	}
	if got := queuedNotices(t, pool); len(got) != 1 || got[0] != `LEGION-2 {"kind": "pull-request-missing", "role": "architect", "resends": 3, "resend_of": 7}` {
		t.Fatalf("queued %v, want the third copy", got)
	}
	third := laneReport{"evt-third", "delivery_failed", topic, "pull-request-missing on LEGION-2", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Resends: 3}, "legion-outbox:7", "ses_live"}
	if err := runner.rehold(context.Background(), third.envelope(t)); err != nil {
		t.Fatalf("rehold the third copy: %v", err)
	}
	if got := queuedNotices(t, pool); len(got) != 1 || strings.Count(logged.String(), `msg="outbox notice not re-held again`) != 1 {
		t.Fatalf("queued %v, log %q; want no fourth copy and one line saying so", got, logged.String())
	}
}

// confirmedAnswer is the error notify.HTTPPublisher returns for the 504 of a listener that
// confirms a role message before it answers (packages/envoy/cmd/listener/confirmed.go), naming
// reason and the holder it forwarded to.
func confirmedAnswer(reason, holder string) error {
	return fmt.Errorf(`publish notice: listener returned 504 Gateway Timeout: {"reason":%q,"holder":%q}: %w`, reason, holder,
		notify.ErrNotDelivered{Reason: reason, Holder: holder})
}

// noticeRowID is the id of the one outbox row queued so far.
func noticeRowID(t *testing.T, pool *store.Pool) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), "select id from outbox where "+notStateRows).Scan(&id); err != nil {
		t.Fatalf("read the notice row: %v", err)
	}
	return id
}

// A listener that confirms a role message before it answers says when the architect's session
// sent no receipt for a notice (504 receipt_timeout), as a session that stopped while its
// registration lives does. The notice is queued again from the answer on the schedule a role-lane
// exception gets — while the claim has not said it is ready, each copy after the next of
// noticeReholdDelays, under the key of the row it copies — and the row that drew the answer
// finishes. The answer to the third copy is logged once and queues nothing.
func TestANoticeItsArchitectsSessionDidNotConfirmIsQueuedAgainOnTheReholdSchedule(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, "LEGION-1", supervise.StateLaunching, "")
	clock := time.Now()
	var logged bytes.Buffer
	publisher := &outboxPublisher{err: confirmedAnswer(notify.ReasonReceiptTimeout, "ses_stopped")}
	runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion",
		now: func() time.Time { return clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}, clock))
	original := noticeRowID(t, pool)
	key := rowKey(t, pool, original)

	for resends, delay := range noticeReholdDelays {
		if err := runner.RunOnce(context.Background()); err != nil {
			t.Fatalf("run copy %d: %v", resends, err)
		}
		published := publisher.publishes()
		if len(published) != resends+1 || published[resends].key != key || published[resends].topic != architectTopic(t, "LEGION-1") {
			t.Fatalf("after copy %d published %+v; want one publish more, to the root architect under the key of row %d", resends, published, original)
		}
		var nextAt time.Time
		if err := pool.QueryRow(context.Background(), "select next_at from outbox where kind = 'notice'").Scan(&nextAt); err != nil {
			t.Fatalf("read the re-held row after copy %d: %v", resends, err)
		}
		want := fmt.Sprintf(`LEGION-2 {"kind": "pull-request-missing", "role": "architect", "reason": "no pull request", "resends": %d, "resend_of": %d}`, resends+1, original)
		if got := queuedNotices(t, pool); len(got) != 1 || got[0] != want || !nextAt.Equal(clock.Add(delay).Truncate(time.Microsecond)) {
			t.Fatalf("after copy %d queued %v due %s; want only %s, due %s", resends, got, nextAt, want, clock.Add(delay))
		}
		if err := runner.RunOnce(context.Background()); err != nil {
			t.Fatalf("run before copy %d is due: %v", resends+1, err)
		}
		if published := publisher.publishes(); len(published) != resends+1 {
			t.Fatalf("published %d times before the re-hold delay passed, want %d", len(published), resends+1)
		}
		clock = clock.Add(delay)
	}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the last copy: %v", err)
	}
	if published, rows := publisher.publishes(), outboxRows(t, pool); len(published) != len(noticeReholdDelays)+1 || rows != 0 ||
		strings.Count(logged.String(), `msg="outbox notice not re-held again`) != 1 {
		t.Fatalf("published %d times, %d rows left, log %q; want the notice and its three copies, no fourth copy, and one line saying so", len(published), rows, logged.String())
	}
}

// One publish of a notice is queued again once, however many failures name it: an answer of the
// confirmed publish route and a role-lane exception of an earlier listener (both can come for one
// publish while a deployment rolls its listeners), in either order, or the same answer twice (a
// row run again after its lease expired). Each marks the publish's key and copy count processed.
func TestOneNoticePublishIsQueuedAgainOnceFromAnswersAndExceptions(t *testing.T) {
	t.Parallel()
	for _, steps := range [][]string{{"answer", "exception"}, {"exception", "answer"}, {"answer", "answer"}} {
		t.Run(strings.Join(steps, " then "), func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaimOn(t, sup, "LEGION-1", supervise.StateLaunching, "")
			publisher := &outboxPublisher{err: confirmedAnswer(notify.ReasonReceiptTimeout, "ses_stopped")}
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			notice := record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}
			row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-2", notice, time.Now()))
			// The key the answer step's publish goes out under, kept as the outbox keeps it before that
			// publish, which an exception step reports whichever comes first.
			key := keptNoticeKey(t, pool, row.ID, row.CreatedAt)
			report := laneReport{"evt-exception", "receipt_timeout", architectTopic(t, "LEGION-1"), "pull-request-missing on LEGION-2", notice, key, "ses_stopped"}

			for _, step := range steps {
				var err error
				if step == "answer" {
					err = runner.execute(context.Background(), row)
				} else {
					err = runner.rehold(context.Background(), report.envelope(t))
				}
				if err != nil {
					t.Fatalf("%s: %v", step, err)
				}
			}
			want := []string{
				`LEGION-2 {"kind": "pull-request-missing", "role": "architect", "reason": "no pull request"}`,
				fmt.Sprintf(`LEGION-2 {"kind": "pull-request-missing", "role": "architect", "reason": "no pull request", "resends": 1, "resend_of": %d}`, row.ID),
			}
			if got := queuedNotices(t, pool); fmt.Sprint(got) != fmt.Sprint(want) {
				t.Fatalf("queued %v; want the leased row and one copy of it, %v", got, want)
			}
		})
	}
}

// A listener that confirms a role message before it answers says when it could not forward a
// notice at all (504 delivery_failed): no live holder to forward to, a read that failed or ran out
// of time, a forward not shown to reach the server, as while the hub is down. The row is not
// re-held and spends none of the three copies: it fails and is retried on its backoff as long as
// the answer lasts, so an outage drops nothing, and goes once the listener can forward it.
func TestANoticeTheListenerCouldNotForwardAtAllIsRetriedWithoutACap(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, "LEGION-1", supervise.StateWorking, "ses_live")
	clock := time.Now()
	publisher := &outboxPublisher{err: confirmedAnswer(notify.ReasonDeliveryFailed, "")}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion",
		now: func() time.Time { return clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}
	notice := record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}
	row := mustOutboxRow(t, "LEGION-2", notice, clock)
	enqueueOutbox(t, pool, records, row)
	row.ID = noticeRowID(t, pool)
	row.LeaseToken = leaseOutboxRow(t, pool, row.ID)
	var notDelivered notify.ErrNotDelivered
	if err := runner.execute(context.Background(), row); !errors.As(err, &notDelivered) || notDelivered.Reason != notify.ReasonDeliveryFailed || errors.Is(err, errNoticeWaits) {
		t.Fatalf("execute = %v, want the listener's delivery_failed answer as a failure", err)
	}
	if _, err := pool.Exec(context.Background(), "update outbox set lease_token = '', lease_until = null where id = $1", row.ID); err != nil {
		t.Fatalf("release the lease: %v", err)
	}

	ticks := len(noticeReholdDelays) + 2
	for tick := range ticks {
		if err := runner.RunOnce(context.Background()); err != nil {
			t.Fatalf("tick %d: %v", tick, err)
		}
		clock = clock.Add(2 * time.Minute)
	}
	want := `LEGION-2 {"kind": "pull-request-missing", "role": "architect", "reason": "no pull request"}`
	if published, got := publisher.publishes(), queuedNotices(t, pool); len(published) != ticks+1 || len(got) != 1 || got[0] != want {
		t.Fatalf("published %d times, queued %v; want the row tried on every one of %d ticks and still %s, with no copy", len(published), got, ticks, want)
	}
	publisher.mu.Lock()
	publisher.err = nil
	publisher.mu.Unlock()
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run once the listener forwards: %v", err)
	}
	if rows := outboxRows(t, pool); rows != 0 {
		t.Fatalf("%d rows left once the listener forwarded the notice, want none", rows)
	}
}

// A holder that does not advertise a notice's delivery mode (403 capability) refuses it however
// often it is sent, until another session holds the role. The row finishes undelivered with one
// log line naming the notice and the holder, and queues no copy, so it holds no later notice to the
// architect behind the fence.
func TestANoticeTheHolderRefusesFinishesUndelivered(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, "LEGION-1", supervise.StateWorking, "ses_live")
	var logged bytes.Buffer
	publisher := &outboxPublisher{err: fmt.Errorf(`publish notice: listener returned 403 Forbidden: {"reason":"capability","holder":"ses_live"}: %w`, notify.ErrRefusedByHolder{Holder: "ses_live"})}
	runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}, time.Now()))

	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(logged.String()), "\n")
	if published, rows := publisher.publishes(), outboxRows(t, pool); len(published) != 1 || rows != 0 || len(lines) != 1 ||
		!strings.Contains(lines[0], "does not advertise the delivery mode") || !strings.Contains(lines[0], "issue=LEGION-2") || !strings.Contains(lines[0], "holder=ses_live") {
		t.Fatalf("published %d times, %d rows left, log %q; want one publish, the row finished with no copy, and one line naming LEGION-2 and the holder", len(published), rows, logged.String())
	}
}

// A forward the listener's own NATS grant denies is answered 403 publish_denied (the listener's
// writeBusUnavailable, packages/envoy/cmd/listener/api.go). The denial repeats on every attempt
// until an operator changes the grant, just as a holder that does not advertise the delivery mode
// refuses every attempt until another session holds the role. So the row finishes undelivered
// rather than being retried on its backoff, and holds no later notice to the architect behind the
// fence. The publisher is the daemon's own HTTPPublisher, answered with the body the publish route
// writes for the denial.
func TestANoticeTheListenerIsDeniedToForwardFinishesUndelivered(t *testing.T) {
	t.Parallel()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"envoy: the message bus denied the publish under this listener's own permissions: bus: NATS denied the publish to \"notifications.agent.ses_live\": nats: permissions violation: Permissions Violation for Publish to \"notifications.agent.ses_live\""}`))
	}))
	t.Cleanup(listener.Close)
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, "LEGION-1", supervise.StateWorking, "ses_live")
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: notify.New(listener.URL, ""), supervisor: sup, project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}, time.Now()))

	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run: %v", err)
	}
	if rows := outboxRows(t, pool); rows != 0 {
		t.Fatalf("%d rows left after the listener answered 403 publish_denied, want the row finished undelivered: the denial repeats until an operator changes the grant", rows)
	}
}

func TestDesignReportNoticeLastsUntilDeliveredOrObsolete(t *testing.T) {
	t.Parallel()
	const root, session = "LEGION-1", "ses-idle-architect"
	for _, tc := range []struct {
		name                string
		state               supervise.ClaimState
		suspendedBy         supervise.SuspendSource
		suspendedAfterQueue bool
		missing             bool
		refusal             string
	}{
		{name: "deliver to an idle architect", state: supervise.StateIdle},
		{name: "report accepted while held", state: supervise.StateIdle, missing: true},
		{name: "root generation changes while held", state: supervise.StateIdle, missing: true},
		{name: "failed architect returns", state: supervise.StateFailed, missing: true},
		{name: "delivery mode stays refused", state: supervise.StateIdle, refusal: "capability"},
		{name: "listener grant stays denied", state: supervise.StateIdle, refusal: "publish_denied"},
		{name: "wake its released architect", state: supervise.StateSuspended, suspendedBy: supervise.SuspendedByReleased},
		{name: "wake its exit-suspended architect", state: supervise.StateSuspended, suspendedBy: supervise.SuspendedByExit},
		{name: "wake its architect released after queueing", state: supervise.StateSuspended,
			suspendedBy: supervise.SuspendedByReleased, suspendedAfterQueue: true},
		{name: "a different wake gets the new launch's request first", state: supervise.StateSuspended, suspendedBy: supervise.SuspendedByReleased},
		{name: "do not ask its retired architect", state: supervise.StateRetired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, pool, records := t.Context(), isolatedOutboxPool(t), record.NewStore()
			log, clock := quietLogger(), time.Now().UTC()
			steps := config.DesignGateRootIssues.Steps()
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
				Steps: steps, Clock: func() time.Time { return clock }}, log, workflowtest.Core)
			admission := admit.New(records, engine, 1, "LEGION", log)
			admission.UseClock(func() time.Time { return clock })
			issue := record.Issue{Key: root, Tree: root, Project: "LEGION", Title: root, Phase: phase.Admitted,
				Status: "in_progress", HandedOver: true, Generation: 1, Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main"}
			putOutboxIssue(t, pool, records, issue)
			token := mustClaimToken(t, root, claim.RoleArchitect)
			holdSlot(t, pool, root)
			openTree(t, pool, "LEGION", root)
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				var raised time.Time
				if err := tx.QueryRow(ctx, `select applied_at - interval '1 second'
					from schema_version where version = 20261221215755`).Scan(&raised); err != nil {
					return err
				}
				// The architect received its entry before entries asked for a design report.
				if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: root, Role: claim.RoleArchitect, Claim: token,
					Entry: 1, EntryTask: "Design the change.", EntryRaisedAt: raised}); err != nil {
					return err
				}
				return records.PutGate(ctx, tx, record.DesignGate{Issue: root, ArtifactID: "spec-1", LatestVersion: 1, ApprovedVersion: new(1)})
			}); err != nil {
				t.Fatal(err)
			}
			var missing atomic.Bool
			var attempts, delivered atomic.Int64
			missing.Store(tc.missing)
			topic := architectTopic(t, root)
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				var body struct {
					Topic, Message, Payload string
				}
				if err := json.NewDecoder(req.Body).Decode(&body); err != nil || body.Topic != topic ||
					body.Message != "design-report-needed on "+root || !strings.Contains(body.Payload, "design_complete: true") {
					t.Errorf("listener got %+v (%v), want the design request addressed to %s", body, err, topic)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				attempts.Add(1)
				w.Header().Set("Content-Type", "application/json")
				switch tc.refusal {
				case "capability":
					w.WriteHeader(http.StatusForbidden)
					_ = json.NewEncoder(w).Encode(map[string]string{"reason": "capability", "holder": session})
					return
				case "publish_denied":
					w.WriteHeader(http.StatusForbidden)
					_, _ = io.WriteString(w, `{"error":"envoy: the message bus denied the publish under this listener's own permissions: bus: NATS denied the publish"}`)
					return
				}
				if missing.Load() {
					w.WriteHeader(http.StatusNotFound)
					_, _ = io.WriteString(w, `{"reason":"unclaimed"}`)
					return
				}
				delivered.Add(1)
				_, _ = io.WriteString(w, `{"holder":"`+session+`"}`)
			}))
			t.Cleanup(listener.Close)
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			durable := outboxTreeStore(t, pool)
			sup.store, sup.deps.Store = durable, durable
			initial := supervise.Claim{Token: token, Project: "legion", Tree: root, Issue: root,
				Role: claim.RoleArchitect, State: tc.state, SuspendedBy: tc.suspendedBy, Session: session, SessionFile: "/tmp/architect.jsonl",
				Generation: 1, ServingGeneration: 1, GivenEntry: 1, ServedEntry: 1}
			machine, _, err := createPinnedForTest(t, sup, ctx, initial, "")
			if err != nil {
				t.Fatal(err)
			}
			if got := machine.Claim(); got.State != tc.state || got.ServingRun() != 1 {
				t.Fatalf("architect = %s serving generation %d, want %s serving generation 1", got.State, got.ServingRun(), tc.state)
			}
			initial = machine.Claim()
			if tc.state == supervise.StateFailed || tc.suspendedAfterQueue {
				wasIdle := initial
				wasIdle.SuspendedBy = ""
				wasIdle.State = supervise.StateIdle
				if err := durable.PutClaim(ctx, wasIdle); err != nil {
					t.Fatal(err)
				}
			}
			runner := &outbox{log: log, pool: pool, dispatchProject: "LEGION", project: "legion", records: records,
				supervisor: sup, trees: durable, notices: notify.New(listener.URL, ""), now: func() time.Time { return clock },
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}
			tick := func(event string) {
				t.Helper()
				applyFact(t, pool, "controller", event, intake.ControllerTick{}, admission)
			}
			run := func() {
				t.Helper()
				if err := runner.RunOnce(ctx); err != nil {
					t.Fatal(err)
				}
			}
			queued := func() int { return len(noticesOfKind(t, pool, root, "design-report-needed")) }
			readyAgain := func() {
				t.Helper()
				machine.Wait()
				launched := machine.Claim()
				if launched.Generation != initial.Generation+1 || launched.Session != session {
					t.Fatalf("architect launched at %d with session %q; want the next launch of %q",
						launched.Generation, launched.Session, session)
				}
				for _, ev := range []supervise.Event{
					supervise.StreamHello{Claim: token, Generation: launched.Generation},
					supervise.RequestRegister{Claim: token, Generation: launched.Generation, Session: session,
						SessionFile: initial.SessionFile, PluginContract: sup.deps.PluginContract},
					supervise.RequestReady{Claim: token, Generation: launched.Generation, Session: session},
				} {
					if err := machine.Handle(ctx, ev); err != nil {
						t.Fatalf("handle %T from the resumed architect: %v", ev, err)
					}
				}
			}
			if tc.state == supervise.StateRetired {
				for i := range 3 {
					tick(fmt.Sprintf("retired-pass-%d", i))
					if got := queued(); got != 0 {
						t.Fatalf("queued %d design requests for a retired architect, want none", got)
					}
					run()
				}
				if attempts.Load() != 0 || len(rt.Calls()) != 0 {
					t.Fatalf("retired architect: attempted=%d runtime calls=%v, want neither publish nor wake", attempts.Load(), rt.Calls())
				}
				return
			}
			tick("first-pass")
			if got := queued(); got != 1 {
				t.Fatalf("after the first pass %d design requests are queued, want one", got)
			}
			var original int64
			if tc.state == supervise.StateSuspended {
				if err := pool.QueryRow(ctx, `select id from outbox where issue = $1 and kind = 'notice'
					and payload->>'kind' = 'design-report-needed'`, root).Scan(&original); err != nil {
					t.Fatal(err)
				}
			}
			if tc.state == supervise.StateFailed || tc.suspendedAfterQueue {
				if err := durable.PutClaim(ctx, initial); err != nil {
					t.Fatal(err)
				}
			}
			if tc.name == "a different wake gets the new launch's request first" {
				runner.records = &afterNoticeRoute{
					Store: records,
					after: func() {
						// claimWakeOf has read the released launch, but this row has not
						// yet recorded that it will wake it. Let a competing wake win.
						if err := machine.Handle(ctx, supervise.RequestRuleResume{Claim: token, Reason: "another delivery"}); err != nil {
							t.Fatalf("resume the architect for the competing delivery: %v", err)
						}
						readyAgain()
						tick("ready-for-the-other-delivery")
						notices := noticesOfKind(t, pool, root, "design-report-needed")
						if len(notices) != 2 || notices[1].DesignReportLaunch != initial.Generation+1 {
							t.Fatalf("the competing launch has notices %+v, want the old request and an ask for the new launch", notices)
						}
					},
				}
			}
			run()
			switch tc.name {
			case "a different wake gets the new launch's request first":
				for range 3 {
					clock = clock.Add(time.Minute)
					run()
				}
				tick("after-competing-delivery")
				run()
				if got := queued(); got != 0 || attempts.Load() != 1 || delivered.Load() != 1 {
					t.Fatalf("competing wake: queued=%d attempted=%d delivered=%d, want exactly one ask for the resumed launch",
						got, attempts.Load(), delivered.Load())
				}
			case "wake its released architect", "wake its exit-suspended architect", "wake its architect released after queueing":
				if got := queued(); got != 1 || attempts.Load() != 0 {
					t.Fatalf("first attempt: queued=%d attempted=%d, want the original request still pending while the architect wakes",
						got, attempts.Load())
				}
				readyAgain()
				clock = clock.Add(time.Minute)
				tick("ready-again")
				var same int64
				if err := pool.QueryRow(ctx, `select id from outbox where issue = $1 and kind = 'notice'
					and payload->>'kind' = 'design-report-needed'`, root).Scan(&same); err != nil || same != original {
					t.Fatalf("the pending request is row %d (%v), want original row %d", same, err, original)
				}
				if got := queued(); got != 1 {
					t.Fatalf("after the wake %d design requests are queued, want only the original", got)
				}
				run()
				tick("after-delivery")
				run()
				if got := queued(); got != 0 || attempts.Load() != 1 || delivered.Load() != 1 {
					t.Fatalf("after the wake: queued=%d attempted=%d delivered=%d, want one delivery and no second request",
						got, attempts.Load(), delivered.Load())
				}
			case "delivery mode stays refused", "listener grant stays denied":
				if got := queued(); got != 0 || attempts.Load() != 1 || delivered.Load() != 0 {
					t.Fatalf("first refusal: queued=%d attempted=%d delivered=%d, want one failed send and a finished row",
						got, attempts.Load(), delivered.Load())
				}
				for i := range 3 {
					tick(fmt.Sprintf("unchanged-pass-%d", i))
					run()
				}
				if got := queued(); got != 0 || attempts.Load() != 1 || delivered.Load() != 0 {
					t.Fatalf("unchanged architect: queued=%d attempted=%d delivered=%d, want no second ask for the same session",
						got, attempts.Load(), delivered.Load())
				}
			case "report accepted while held", "root generation changes while held":
				if got := queued(); got != 1 || attempts.Load() != 1 || delivered.Load() != 0 {
					t.Fatalf("undelivered notice: queued=%d attempted=%d delivered=%d, want one held after one attempt",
						got, attempts.Load(), delivered.Load())
				}
				if tc.name == "report accepted while held" {
					owner := mustClaimToken(t, root, claim.RoleArchitect)
					applyFact(t, pool, "api", "design-reported", intake.DesignCompleted{Issue: root, Generation: 1,
						Start: record.WorkStart{At: clock, Generation: 1, Claim: owner, Session: session,
							Summary: "Use the plan.", Report: `{"summary":"Use the plan."}`}}, engine)
					if got := readIssue(t, pool, root); got == nil || got.WorkStart == nil || got.Phase != phase.Admitted {
						t.Fatalf("report received while the notice was held: got %+v, want an admitted root with a receipt", got)
					}
				} else {
					issue.Generation++
					putOutboxIssue(t, pool, records, issue)
					if got := readIssue(t, pool, root); got == nil || got.Generation != 2 || got.WorkStart != nil || got.Phase != phase.Admitted {
						t.Fatalf("new generation while the notice was held: got %+v, want an admitted root without a receipt in generation 2", got)
					}
				}
				missing.Store(false)
				clock = clock.Add(time.Minute)
				run()
				if got := queued(); got != 0 || attempts.Load() != 1 || delivered.Load() != 0 {
					t.Fatalf("obsolete notice: queued=%d attempted=%d delivered=%d, want it dropped without a second publish",
						got, attempts.Load(), delivered.Load())
				}
			case "failed architect returns":
				for i := range 3 {
					tick(fmt.Sprintf("failed-pass-%d", i))
					run()
				}
				if got := queued(); got != 0 || attempts.Load() != 0 || delivered.Load() != 0 {
					t.Fatalf("failed architect: queued=%d attempted=%d delivered=%d, want no publish while it cannot hold the role",
						got, attempts.Load(), delivered.Load())
				}
				if got := machine.Claim(); got.State != supervise.StateFailed || got.Generation != initial.Generation {
					t.Fatalf("during failed passes the architect changed to %s at launch %d; want it still failed at launch %d",
						got.State, got.Generation, initial.Generation)
				}
				if err := machine.Handle(ctx, supervise.RequestAskedRetry{Claim: token, By: supervise.SuspendedByOperator}); err != nil {
					t.Fatalf("retry the failed architect: %v", err)
				}
				readyAgain()
				missing.Store(false)
				tick("after-architect-retry")
				run()
				tick("after-recovered-delivery")
				run()
				if got := queued(); got != 0 || attempts.Load() != 1 || delivered.Load() != 1 {
					t.Fatalf("after architect retry: queued=%d attempted=%d delivered=%d, want exactly one delivered ask to the new launch",
						got, attempts.Load(), delivered.Load())
				}
				var marks int
				if err := pool.QueryRow(ctx, `select count(*) from processed_events where source = 'design-report-needed:LEGION-1'`).Scan(&marks); err != nil || marks != 1 {
					t.Fatalf("the root has %d ask marks (%v), want just the current launch's mark", marks, err)
				}
			default:
				tick("after-idle-delivery")
				run()
				if got := queued(); got != 0 || attempts.Load() != 1 || delivered.Load() != 1 || len(rt.Calls()) != 0 {
					t.Fatalf("idle architect: queued=%d attempted=%d delivered=%d runtime calls=%v, want one delivered ask without relaunch",
						got, attempts.Load(), delivered.Load(), rt.Calls())
				}
			}
		})
	}
}

// The first issue read after routing belongs to claimWakeOf, which reads the claim before the issue.
type afterNoticeRoute struct {
	record.Store
	armed bool
	after func()
}

func (s *afterNoticeRoute) EarlierNotices(ctx context.Context, tx pgx.Tx, tree string, id int64) ([]record.OutboxRow, error) {
	rows, err := s.Store.EarlierNotices(ctx, tx, tree, id)
	if err == nil {
		s.armed = true
	}
	return rows, err
}

func (s *afterNoticeRoute) Issue(ctx context.Context, tx pgx.Tx, key string) (*record.Issue, error) {
	if s.armed && s.after != nil {
		after := s.after
		s.after = nil
		after()
	}
	return s.Store.Issue(ctx, tx, key)
}

// A finished tree spends no copies on its architect: the close suspended it, or its claim failed
// or retired, and re-admission starts it with the tree's record rather than the notices of its
// close. The stopped session's Envoy registration can outlive its process, so the listener
// accepts a publish it then cannot forward. A report of such a forward queues no copy, and a copy
// queued before the close finishes without publishing when it runs. Each says so in one line
// naming the notice, and neither reports a forwarding failure.
func TestANoticeToAnArchitectStoppedWithItsFinishedTreeIsNotSentAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		state supervise.ClaimState
	}{
		{"the close suspended the architect", supervise.StateSuspended},
		{"the architect's claim retired", supervise.StateRetired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, true)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaimOn(t, sup, "LEGION-1", tc.state, "ses_arch")
			var logged bytes.Buffer
			publisher := &holderPublisher{}
			runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup,
				project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			notice := record.Notice{Kind: "phase-finished", Role: claim.RoleReviewer, Phase: phase.Reviewing, Summary: "approved the head"}
			report := laneReport{"evt-exception", "delivery_failed", architectTopic(t, "LEGION-1"), "phase-finished on LEGION-2", notice, "legion-outbox:78", "ses_arch"}

			if err := runner.rehold(context.Background(), report.envelope(t)); err != nil {
				t.Fatalf("rehold: %v", err)
			}
			if got := queuedNotices(t, pool); len(got) != 0 {
				t.Fatalf("queued %v for an architect stopped with its finished tree, want no copy", got)
			}
			copied := notice
			copied.Resends, copied.ResendOf = 1, 78
			enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", copied, time.Now()))
			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatalf("run the copy queued before the close: %v", err)
			}
			_, delivered := publisher.snapshot()
			lines := strings.Split(strings.TrimSpace(logged.String()), "\n")
			named := func(line string) bool {
				return strings.Contains(line, "kind=phase-finished") && strings.Contains(line, "issue=LEGION-2") && !strings.Contains(line, "could not forward")
			}
			if len(delivered) != 0 || outboxRows(t, pool) != 0 || len(lines) != 2 || !named(lines[0]) || !named(lines[1]) {
				t.Fatalf("delivered %+v, %d rows left, log %q; want nothing sent, the copy finished, and one line for each naming phase-finished on LEGION-2 and no forwarding failure",
					delivered, outboxRows(t, pool), logged.String())
			}
		})
	}
}

// A report of a person's undelivered spec decision to a stopped tree relays it once: the first
// report writes the controller notice, a second report of the same publish and the copy queued
// before the close write none, and the controller is told once, on its role topic; the architect
// is told nothing.
func TestAStoppedTreesSpecDecisionReportGoesToTheControllerOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, true)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, "LEGION-1", supervise.StateSuspended, "ses_arch")
	var logged bytes.Buffer
	registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
	publisher := &holderPublisher{}
	publisher.holds(legionController, "ses_controller")
	runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup,
		project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	notice := record.Notice{Kind: "design-approved", Version: 3, Actor: "user:alice", Ref: "dispatch://LEGION-1/spec"}
	relayed := func() int {
		var n int
		if err := pool.QueryRow(ctx, `select count(*) from processed_events where source = 'parked-decision' and event_id = 'legion-outbox:78'`).Scan(&n); err != nil {
			t.Fatalf("count the relays: %v", err)
		}
		return n
	}
	to := func(topic string) int {
		_, delivered := publisher.snapshot()
		n := 0
		for _, published := range delivered {
			if published.topic == topic {
				n++
			}
		}
		return n
	}
	for _, id := range []string{"evt-exception", "evt-again"} {
		report := laneReport{id, "delivery_failed", architectTopic(t, "LEGION-1"), "design-approved on LEGION-1", notice, "legion-outbox:78", "ses_arch"}
		if err := runner.rehold(ctx, report.envelope(t)); err != nil {
			t.Fatalf("rehold %s: %v", id, err)
		}
		if got := queuedNotices(t, pool); len(got) != 0 || relayed() != 1 {
			t.Fatalf("after %s: queued %v, %d relays; want no copy and one relay", id, got, relayed())
		}
	}
	copied := notice
	copied.Resends, copied.ResendOf = 1, 78
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-1", copied, time.Now()))
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the copy queued before the close and the controller row: %v", err)
	}
	if relayed() != 1 || to(controllerRoleTopic) != 1 || to(architectTopic(t, "LEGION-1")) != 0 ||
		!strings.Contains(logged.String(), `msg="outbox parked decision handled before under this key"`) || !strings.Contains(logged.String(), "key=legion-outbox:78") {
		t.Fatalf("%d relays, %d to the controller, %d to the architect, log %q; want one relay told to the controller once, none to the architect, and the copy logged as handled before",
			relayed(), to(controllerRoleTopic), to(architectTopic(t, "LEGION-1")), logged.String())
	}
}

// The report arrives over core NATS on the original role topic's exceptions subject; the
// subscription hears it there and queues the notice again.
func TestARoleLaneExceptionOnNATSQueuesTheNoticeAgain(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-1", Title: "Root", Phase: phase.Implementing, Generation: 1, Status: "in_progress"})
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	conn := testnats.Connect(t, testnats.URL(t))
	failed := make(chan error, 1)
	sub, err := subscribeNoticeExceptions(conn, func(data []byte) {
		if err := runner.rehold(context.Background(), data); err != nil {
			failed <- err
		}
	})
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	topic := "notifications.role.legion-legion-legion-1-architect"
	report := laneReport{"evt-exception", "delivery_failed", topic, "design-approved on LEGION-1", record.Notice{Kind: "design-approved", Version: 3}, "legion-outbox:9", "ses_live"}
	if err := conn.Publish("notifications.envoy.exceptions."+topic, report.envelope(t)); err != nil {
		t.Fatalf("publish the report: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(queuedNotices(t, pool)) == 0 && time.Now().Before(deadline) {
		select {
		case err := <-failed:
			t.Fatalf("rehold: %v", err)
		case <-time.After(50 * time.Millisecond):
		}
	}
	if got := queuedNotices(t, pool); len(got) != 1 || got[0] != `LEGION-1 {"kind": "design-approved", "resends": 1, "version": 3, "resend_of": 9}` {
		t.Fatalf("queued %v, want the design-approved notice of LEGION-1", got)
	}
}

// A relaunch can take minutes to take the Envoy role back. Until then the listener still forwards
// to the stopped session's registration and reports each copy as a late receipt from it, and once
// that registration lapses (here 5 minutes after the session stopped) it refuses the publish, and
// the executor holds the row. The copies are spaced so that the last is sent after any such
// registration has lapsed, so an architect that takes the role back after four minutes, or after
// seven, still receives the notice once, and nothing is dropped at the cap.
func TestANoticeReachesAnArchitectThatTakesMinutesToRelaunch(t *testing.T) {
	t.Parallel()
	for _, relaunch := range []time.Duration{4 * time.Minute, 7 * time.Minute} {
		t.Run(relaunch.String(), func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaimOn(t, sup, "LEGION-1", supervise.StateRegistered, "ses_new")
			start := time.Now()
			clock := start
			lapsed, relaunched := start.Add(5*time.Minute), start.Add(relaunch)
			var logged bytes.Buffer
			publisher := &holderPublisher{}
			runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion",
				now: func() time.Time { return clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}
			enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}, start))

			taken, received := 0, []outboxPublish{}
			for clock.Before(start.Add(15*time.Minute)) && len(received) == 0 {
				if !clock.Before(lapsed) && clock.Before(relaunched) {
					publisher.setAbsent(architectTopic(t, "LEGION-1"))
				} else {
					publisher.setAbsent()
				}
				if err := runner.RunOnce(context.Background()); err != nil {
					t.Fatalf("run at %s: %v", clock.Sub(start), err)
				}
				_, delivered := publisher.snapshot()
				for _, copy := range delivered[taken:] {
					if clock.Before(relaunched) {
						// The stopped session's registration takes the copy, and the listener reports it.
						report := laneReport{fmt.Sprintf("evt-%s", copy.key), "receipt_timeout", copy.topic, copy.message, copy.payload, copy.key, "ses_stopped"}
						if err := runner.rehold(context.Background(), report.envelope(t)); err != nil {
							t.Fatalf("rehold at %s: %v", clock.Sub(start), err)
						}
						continue
					}
					received = append(received, copy)
				}
				taken = len(delivered)
				clock = clock.Add(5 * time.Second)
			}
			if len(received) != 1 || strings.Contains(logged.String(), "level=WARN") {
				t.Fatalf("after %s: %d copies taken, received %+v by the relaunched session, log %q; want the notice received once, nothing dropped",
					clock.Sub(start), taken, received, logged.String())
			}
		})
	}
}

// Once the architect's claim is ready again, the copy waiting out its re-send delay is due at once.
// So a notice written after the relaunch is not held behind that copy by the per-architect fence for
// minutes: it arrives within seconds, after the waiting copy, and the waiting copy arrives once. A Go
// relaunch resumes the claim's session file, so the relaunched agent registers the same session id
// the stopped one had; a relaunch onto a new session is released the same way.
func TestANoticeWrittenAfterTheRelaunchIsNotHeldBehindAWaitingCopy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, stopped, relaunched string }{
		{"the session resumed", "ses_arch", "ses_arch"},
		{"a new session", "ses_stopped", "ses_new"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaimOn(t, sup, "LEGION-1", supervise.StateLaunching, tc.stopped)
			start := time.Now()
			clock := start
			relaunched := start.Add(4 * time.Minute)
			written := relaunched.Add(30 * time.Second)
			publisher := &holderPublisher{}
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion",
				now: func() time.Time { return clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}
			enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}, start))

			taken, received, readyDone, writtenDone := 0, []string{}, false, false
			var arrivedB time.Time
			for clock.Before(start.Add(15*time.Minute)) && arrivedB.IsZero() {
				if !readyDone && !clock.Before(relaunched) {
					// The relaunched agent takes the role back and says it is ready.
					if err := runner.releaseWaiting(context.Background(), architectTopicToken(t, "LEGION-1")); err != nil {
						t.Fatalf("release at %s: %v", clock.Sub(start), err)
					}
					readyDone = true
				}
				if !writtenDone && !clock.Before(written) {
					enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-1", record.Notice{Kind: "design-approved", Version: 2}, clock))
					writtenDone = true
				}
				if err := runner.RunOnce(context.Background()); err != nil {
					t.Fatalf("run at %s: %v", clock.Sub(start), err)
				}
				_, delivered := publisher.snapshot()
				for _, copy := range delivered[taken:] {
					if clock.Before(relaunched) {
						report := laneReport{fmt.Sprintf("evt-%s", copy.key), "receipt_timeout", copy.topic, copy.message, copy.payload, copy.key, tc.stopped}
						if err := runner.rehold(context.Background(), report.envelope(t)); err != nil {
							t.Fatalf("rehold at %s: %v", clock.Sub(start), err)
						}
						continue
					}
					kind := copy.payload.(record.Notice).Kind
					received = append(received, string(kind))
					if kind == "design-approved" {
						arrivedB = clock
					}
				}
				taken = len(delivered)
				clock = clock.Add(5 * time.Second)
			}
			if fmt.Sprint(received) != "[pull-request-missing design-approved]" || arrivedB.IsZero() || arrivedB.Sub(written) > 10*time.Second {
				t.Fatalf("received %v, the later notice %s after it was written; want the waiting copy then the later notice, within seconds", received, arrivedB.Sub(written))
			}
		})
	}
}

// architectTopicToken is issue's architect claim token.
func architectTopicToken(t *testing.T, issue string) claim.Token {
	t.Helper()
	return mustClaimToken(t, issue, claim.RoleArchitect)
}

// A ready releases every notice its architect owns now that waits for a later attempt, a re-held
// copy or one held on the outbox's backoff; a notice owned by another architect of the tree keeps
// its time. One release serves every architect that became ready, each in its own tree.
func TestAReadyArchitectReleasesOnlyItsOwnNotices(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-9", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-9", Title: "Another root", Phase: phase.Implementing, Generation: 1, Status: "in_progress"})
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, "LEGION-1", supervise.StateRegistered, "ses_arch")
	architectClaimOn(t, sup, "LEGION-2", supervise.StateWorking, "ses_sub")
	architectClaimOn(t, sup, "LEGION-9", supervise.StateReady, "ses_other")
	now := time.Now()
	later := now.Add(noticeReholdDelays[1])
	for _, c := range []struct {
		issue   string
		resends int
	}{
		{"LEGION-1", 1}, // a re-held copy of the root's
		{"LEGION-1", 0}, // the root's, held on backoff
		{"LEGION-3", 1}, // the sub-architect's: LEGION-3 is under LEGION-2, whose sub-architect runs
		{"LEGION-9", 1}, // another tree's root's
	} {
		enqueueOutbox(t, pool, records, mustOutboxRow(t, c.issue, record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Resends: c.resends}, later))
	}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, project: "legion", now: func() time.Time { return now }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}
	if err := runner.releaseWaiting(context.Background(), architectTopicToken(t, "LEGION-1"), architectTopicToken(t, "LEGION-9")); err != nil {
		t.Fatalf("release: %v", err)
	}
	rows, err := pool.Query(context.Background(), "select issue, next_at <= $1 from outbox where "+notStateRows+" order by id", now)
	if err != nil {
		t.Fatalf("read the copies: %v", err)
	}
	defer rows.Close()
	got := []string{}
	for rows.Next() {
		var issue string
		var due bool
		if err := rows.Scan(&issue, &due); err != nil {
			t.Fatalf("scan a copy: %v", err)
		}
		got = append(got, fmt.Sprintf("%s due=%t", issue, due))
	}
	if fmt.Sprint(got) != "[LEGION-1 due=true LEGION-1 due=true LEGION-3 due=false LEGION-9 due=true]" {
		t.Fatalf("notices %v; want the roots' three due now and the sub-architect's kept", got)
	}
}

// The ready route's hook only records a ready architect, so the agent's ready is answered without
// waiting on a release; the workflow's release loop then releases the architect's waiting notice.
func TestAReadyArchitectsNoticesAreReleasedOffTheReadyRoute(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, "LEGION-1", supervise.StateRegistered, "ses_arch")
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-1", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Resends: 1}, time.Now().Add(noticeReholdDelays[1])))
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	w := &workflowRuntime{outbox: runner, log: quietLogger(), readied: newWakeSet[claim.Token]()}
	due := func() bool {
		t.Helper()
		var due bool
		if err := pool.QueryRow(context.Background(), "select next_at <= $1 from outbox where "+notStateRows, time.Now()).Scan(&due); err != nil {
			t.Fatalf("read the waiting notice: %v", err)
		}
		return due
	}

	w.claimReady(supervise.Claim{Token: architectTopicToken(t, "LEGION-1"), Role: claim.RoleArchitect})
	if due() {
		t.Fatalf("the hook released the notice itself, so the ready route waited on the release")
	}
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		w.releaseReadied(ctx)
		close(stopped)
	}()
	defer func() {
		cancel()
		<-stopped
	}()
	for deadline := time.Now().Add(5 * time.Second); !due(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the release loop left the ready architect's notice waiting")
		}
	}
}

// A claim can read live while its session hears nothing: a pane's NATS connection is reconnecting,
// or the process died and the supervisor has not seen it yet. Every forward then comes back a late
// receipt. Only the first copy goes at once, for a relaunch that said it was ready inside the
// receipt window; the rest keep the re-send spacing, so the notice stays queued for the whole
// schedule, not a few seconds, before the cap drops it. The run ticks every 5 seconds, so a copy
// due at once goes on the next tick.
func TestANoticeToALiveClaimThatHearsNothingKeepsItsSchedule(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, "LEGION-1", supervise.StateWorking, "ses_live")
	start := time.Now()
	clock := start
	var logged bytes.Buffer
	publisher := &holderPublisher{}
	runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion",
		now: func() time.Time { return clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}, start))

	// The schedule this run must keep, derived from the delays themselves so that it stays right
	// when one of them moves: the original goes on the first tick, the copy due at once on the
	// next, and every later copy its own delay after the report of the one before it, rounded up
	// to a tick because a copy that comes due between ticks waits for the following one. The
	// report of the last copy is where the cap drops the notice, and the loop runs a minute past
	// that, so a schedule that grows is still watched to its end.
	const tick = 5 * time.Second
	onTick := func(d time.Duration) time.Duration { return (d + tick - 1) / tick * tick }
	wantSent, at := []string{time.Duration(0).String(), tick.String()}, tick
	for _, delay := range noticeReholdDelays[1:] {
		at += onTick(delay)
		wantSent = append(wantSent, at.String())
	}
	wantDropped := at

	taken, sent, dropped := 0, []string{}, time.Duration(0)
	for clock.Before(start.Add(wantDropped+time.Minute)) && dropped == 0 {
		if err := runner.RunOnce(context.Background()); err != nil {
			t.Fatalf("run at %s: %v", clock.Sub(start), err)
		}
		_, delivered := publisher.snapshot()
		for _, copy := range delivered[taken:] {
			sent = append(sent, clock.Sub(start).String())
			report := laneReport{fmt.Sprintf("evt-%d", len(sent)), "receipt_timeout", copy.topic, copy.message, copy.payload, copy.key, "ses_live"}
			if err := runner.rehold(context.Background(), report.envelope(t)); err != nil {
				t.Fatalf("rehold at %s: %v", clock.Sub(start), err)
			}
		}
		taken = len(delivered)
		if strings.Contains(logged.String(), `msg="outbox notice not re-held again`) {
			dropped = clock.Sub(start)
		}
		clock = clock.Add(tick)
	}
	if fmt.Sprint(sent) != fmt.Sprint(wantSent) || dropped != wantDropped {
		t.Fatalf("forwards at %v, dropped at %s; want %v dropped at %s: the original, one copy at once, then one heartbeat (noticeReholdDelays[1]) after it, then the cap, and dropped only at that last report", sent, dropped, wantSent, wantDropped)
	}
}

// A later copy whose report names a session other than the one the claim is ready on went to a
// session the role has since left, so it is due at once, as the first copy is: waiting its delay
// would hold the live architect's later notices behind it. A later copy that failed on the claim's
// own ready session keeps its delay, since that session may be the one hearing nothing, and so
// does one whose report names no session: the listener names none when the role had no holder or
// it could not read the holder, which says nothing about where the role went.
func TestALaterCopyToAnArchitectBackOnAnotherSessionIsDueAtOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, reason, recipient string
		due                     time.Duration
	}{
		{"the report names the session the role left", "receipt_timeout", "ses_stopped", 0},
		{"the report names the claim's own ready session", "receipt_timeout", "ses_new", noticeReholdDelays[1]},
		{"a lapsed holder, naming no session", "no_holder", "", noticeReholdDelays[1]},
		{"a failed holder read, naming no session", "delivery_failed", "", noticeReholdDelays[1]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaimOn(t, sup, "LEGION-1", supervise.StateReady, "ses_new")
			clock := time.Now()
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: record.NewStore(), supervisor: sup, project: "legion", now: func() time.Time { return clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}
			copied := record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request", Resends: 1}
			report := laneReport{"evt-exception", tc.reason, architectTopic(t, "LEGION-1"), "pull-request-missing on LEGION-2", copied, "legion-outbox:7", tc.recipient}
			if err := runner.rehold(context.Background(), report.envelope(t)); err != nil {
				t.Fatalf("rehold: %v", err)
			}
			var nextAt time.Time
			if err := pool.QueryRow(context.Background(), "select next_at from outbox where kind = 'notice'").Scan(&nextAt); err != nil {
				t.Fatalf("read the re-held row: %v", err)
			}
			if !nextAt.Equal(clock.Add(tc.due).Truncate(time.Microsecond)) {
				t.Fatalf("the second copy is due %s; want %s", nextAt, clock.Add(tc.due))
			}
		})
	}
}

// A copy is due at once only while the architect's agent has said it is ready, and then only the
// first copy, or a later one whose report names a session other than the one the claim is ready
// on. A later copy that failed on the claim's own session, or whose report names no session, waits.
func TestWhenACopyIsDueAtOnce(t *testing.T) {
	t.Parallel()
	claimOn := func(state supervise.ClaimState) supervise.Claim {
		return supervise.Claim{State: state, Session: "ses_arch"}
	}
	for _, tc := range []struct {
		name      string
		held      supervise.Claim
		resends   int
		recipient string
		want      bool
	}{
		{"an unsupervised claim", supervise.Claim{}, 0, "ses_arch", false},
		{"a relaunching claim", claimOn(supervise.StateLaunching), 0, "ses_old", false},
		{"a registered claim, before it says it is ready", claimOn(supervise.StateRegistered), 0, "ses_arch", false},
		{"a suspended claim", claimOn(supervise.StateSuspended), 0, "ses_old", false},
		{"the first copy, its own session", claimOn(supervise.StateReady), 0, "ses_arch", true},
		{"the first copy, another session", claimOn(supervise.StateWorking), 0, "ses_old", true},
		{"the first copy, no session named", claimOn(supervise.StateIdle), 0, "", true},
		{"a later copy, another session", claimOn(supervise.StateReady), 1, "ses_old", true},
		{"the last copy, another session", claimOn(supervise.StateWorking), 2, "ses_old", true},
		{"a later copy, its own session", claimOn(supervise.StateReady), 1, "ses_arch", false},
		{"a later copy, no session named", claimOn(supervise.StateIdle), 2, "", false},
		{"a later copy, another session, before the role is taken", claimOn(supervise.StateRegistered), 1, "ses_old", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := copyDueAtOnce(tc.held, tc.resends, tc.recipient); got != tc.want {
				t.Fatalf("copyDueAtOnce(%s on %q, %d copies, report from %q) = %t, want %t", tc.held.State, tc.held.Session, tc.resends, tc.recipient, got, tc.want)
			}
		})
	}
}

// A catch-up whose forward failed is superseded once a newer one exists for the claim: the
// architect's claim is ready at a later launch, whose ready wrote a catch-up of its own, queued or
// already delivered (claimReady), or the root is re-admitted at a later generation, whose start
// writes one. A copy would reach the architect after that fresh catch-up, so none is queued. A
// catch-up nothing superseded may be the architect's only one, and is re-held as any notice is.
func TestAReheldCatchUpNeverFollowsANewerOne(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		state      supervise.ClaimState
		launch     uint64
		generation uint64
		reheld     bool
	}{
		{"the claim ready at a later launch", supervise.StateReady, 3, 1, false},
		{"the claim working at a later launch", supervise.StateWorking, 3, 1, false},
		{"the claim relaunching", supervise.StateLaunching, 3, 1, true},
		{"the claim ready at the catch-up's own launch", supervise.StateReady, 2, 1, true},
		{"the root re-admitted at a later generation", supervise.StateReady, 2, 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			root := record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-1", Title: "Root", Phase: phase.Implementing, Generation: tc.generation, Status: "in_progress"}
			putOutboxIssue(t, pool, records, root)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{
				Token: mustClaimToken(t, "LEGION-1", claim.RoleArchitect), Project: "legion", Tree: "LEGION-1", Issue: "LEGION-1", Role: claim.RoleArchitect,
				State: tc.state, Session: "ses_new", Generation: tc.launch,
			}, ""); err != nil {
				t.Fatalf("create the architect claim: %v", err)
			}
			var logged bytes.Buffer
			runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION", records: records, notices: &holderPublisher{},
				supervisor: sup, project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			notice := record.Notice{Kind: "catch-up", Role: claim.RoleArchitect, Reason: "generation 1",
				CatchUp: &record.CatchUp{Generation: 1, Launch: 2, Gates: []record.CatchUpGate{{Step: record.DesignStepSpec, Gated: true, Unregistered: true}}, Issues: []record.CatchUpIssue{}}}
			report := laneReport{"evt-exception", "receipt_timeout", architectTopic(t, "LEGION-1"), "catch-up on LEGION-1", notice, "legion-outbox:7", "ses_stopped"}

			if err := runner.rehold(context.Background(), report.envelope(t)); err != nil {
				t.Fatalf("rehold: %v", err)
			}
			queued := queuedNotices(t, pool)
			superseded := strings.Contains(logged.String(), `msg="outbox catch-up not re-held: a newer catch-up supersedes it; what it named is handed over"`)
			if tc.reheld && (len(queued) != 1 || superseded) || !tc.reheld && (len(queued) != 0 || !superseded) {
				t.Fatalf("queued %v, logged:\n%s\nwant re-held %t", queued, logged.String(), tc.reheld)
			}
		})
	}
}

// The re-hold reads the architect's claim from memory and writes its copy outside ApplyFact's
// lock, so it can read the claim still launching, lose the race to that launch's ready, and commit
// its copy of an older catch-up after the fresh one. The notice executor checks a catch-up against
// the claim and the root it reads when it runs the row, so the stale copy finishes without a
// publish and the architect is told the fresh catch-up alone.
func TestACatchUpCopyCommittedAfterTheFreshOneIsNotPublished(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{
		Token: mustClaimToken(t, "LEGION-1", claim.RoleArchitect), Project: "legion", Tree: "LEGION-1", Issue: "LEGION-1", Role: claim.RoleArchitect,
		State: supervise.StateReady, Session: "ses_arch", Generation: 3,
	}, ""); err != nil {
		t.Fatalf("create the architect claim: %v", err)
	}
	catchUp := func(launch uint64, resends int, resendOf int64) record.Notice {
		return record.Notice{Kind: "catch-up", Role: claim.RoleArchitect, Reason: fmt.Sprintf("launch %d", launch), Resends: resends, ResendOf: resendOf,
			CatchUp: &record.CatchUp{Generation: 1, Launch: launch, Gates: []record.CatchUpGate{{Step: record.DesignStepSpec, Gated: true, Unregistered: true}}, Issues: []record.CatchUpIssue{}}}
	}
	clock := time.Now()
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-1", catchUp(3, 0, 0), clock))
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-1", catchUp(2, 1, 7), clock))
	var logged bytes.Buffer
	publisher := &holderPublisher{}
	runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher,
		supervisor: sup, project: "legion", now: func() time.Time { return clock }, engine: wakeEngine(records, nil, func() time.Time { return clock }), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}

	for tick := range 2 {
		if err := runner.RunOnce(context.Background()); err != nil {
			t.Fatalf("tick %d: %v", tick, err)
		}
	}
	_, delivered := publisher.snapshot()
	// The delivery states the tree again, its reason with it (deliverNotice), so each catch-up is
	// told apart by the launch it was written for, which the row keeps.
	var got []string
	for _, published := range delivered {
		got = append(got, fmt.Sprintf("launch %d", published.payload.(record.Notice).CatchUp.Launch))
	}
	if fmt.Sprint(got) != "[launch 3]" || outboxRows(t, pool) != 0 || !strings.Contains(logged.String(), `msg="outbox catch-up finished without publishing: a newer catch-up supersedes it"`) {
		t.Fatalf("delivered %v with %d rows left, logged:\n%s\nwant the fresh catch-up alone and the stale copy finished", got, outboxRows(t, pool), logged.String())
	}
}

// A listener that says the architect's session is only unresponsive — past its live window,
// inside its gone horizon, still holding the role — has refused nothing permanent: the row is
// kept and tried again on the outbox's backoff, so the notice reaches that session once its
// heartbeats land, and no copy of the re-hold schedule is spent on it. The answer is a wait
// (wait.ErrWaiting), not a failure of the row's, and it names the holder and the state the
// listener reported it in, so the outbox logs it as waiting rather than as a failed row
// (TestAnUnresponsiveArchitectsNoticeIsLoggedAsAWaitNotAFailedRow). It is no notice held for an
// architect that holds no role either (errNoticeWaits): this architect holds its role, and
// nothing of its tree is held behind this row. Read as no holder at all, which is what every
// such refusal was before dispatch://INFRA-392, the same answer finishes the notice undelivered
// the moment nobody will hold the role for it — here an architect this daemon supervises no
// claim for — and the notice is lost. Both answers come from a listener answering as the real
// one does, since the notice's fate turns on how that body is read.
func TestANoticeIsKeptWhileItsArchitectsSessionIsUnresponsive(t *testing.T) {
	t.Parallel()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	runner := &outbox{supervisor: sup, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	architect := claim.Token("legion-LEGION-2-architect")
	notice := record.Notice{Kind: "held", Role: claim.RolePlanner, Phase: phase.Planning}
	row := mustOutboxRow(t, "LEGION-2", notice, time.Now())
	row.ID = 71
	state := "unresponsive"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":"role holder ses_architect lapsed; claim retained","reason":"holder_lapsed",`+
			`"holder":"ses_architect","holder_state":"`+state+`","last_seen":1,"claim_released":false}`)
	}))
	defer server.Close()
	refused := func() error {
		_, err := notify.New(server.URL, "").Publish(context.Background(), notify.RoleTopicPrefix+string(architect),
			noticeSummary(notice.Kind, row.Issue), notice, record.OutboxKey(row.ID))
		return err
	}

	kept := runner.noticeAnswered(context.Background(), row, notice, treeSnapshot{}, architect, refused())
	if !errors.Is(kept, notify.ErrHolderUnresponsive) || errors.Is(kept, errNoticeWaits) {
		t.Fatalf("answer to an unresponsive holder = %v, want the row kept and retried on its backoff", kept)
	}
	if !errors.Is(kept, wait.ErrWaiting) {
		t.Fatalf("answer to an unresponsive holder = %v, want a wait rather than a failure of the row's", kept)
	}
	if !strings.Contains(kept.Error(), "ses_architect") || !strings.Contains(kept.Error(), "unresponsive") {
		t.Fatalf("answer to an unresponsive holder = %q, want it to name the holder and its state", kept)
	}

	state = "gone"
	if dropped := runner.noticeAnswered(context.Background(), row, notice, treeSnapshot{}, architect, refused()); dropped != nil {
		t.Fatalf("answer to a holder that is gone = %v, want the notice finished undelivered", dropped)
	}
}

// A notice whose owning architect has no claim yet, but whose start is queued, is held until that
// architect is here, not finished: the addressee is coming. The case is a root at its first
// admission, whose architect's start waits behind the issue's branch row on the lifecycle lane
// while the branch row's own branch-refused notice runs on the board lane. Finished there, as
// record.ClaimEnded("") read the unsupervised claim, the notice was lost, and the branch-refused record
// then silenced every later row of the generation, so the architect was never told. The control is
// the same answer once no start is queued, which finishes the notice undelivered as before.
func TestANoticeWaitsForAnArchitectWhoseStartIsQueued(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	root := record.Issue{Key: "LEGION-2", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-2",
		Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "A"}
	putOutboxIssue(t, pool, records, root)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	runner := &outbox{supervisor: sup, records: records, pool: pool, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	architect, err := claim.NewToken("legion", root.Key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	tree := treeSnapshot{noticeRoute: noticeRoute{project: "legion", root: root, issues: map[string]record.Issue{root.Key: root}}}
	notice := record.Notice{Kind: record.BranchRefusedNotice, Role: claim.RoleArchitect, Reason: "GitHub refused the branch's create"}
	row := mustOutboxRow(t, root.Key, notice, time.Now())
	row.ID = 72
	noHolder := fmt.Errorf("publish notice: %w", notify.ErrNoHolder)

	start := mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Key, Role: claim.RoleArchitect,
		Generation: root.GenerationOf("start", claim.RoleArchitect), Task: "open the tree"}, time.Now())
	var startID int64
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		startID, err = records.EnqueueID(ctx, tx, start)
		return err
	}); err != nil {
		t.Fatalf("queue the architect's start: %v", err)
	}
	if held := runner.noticeAnswered(context.Background(), row, notice, tree, architect, noHolder); !errors.Is(held, errNoticeWaits) {
		t.Fatalf("answer for an architect whose start is queued = %v, want the notice held for it (errNoticeWaits)", held)
	}

	if _, err := pool.Exec(context.Background(), `delete from outbox where id = $1`, startID); err != nil {
		t.Fatalf("finish the architect's start: %v", err)
	}
	if finished := runner.noticeAnswered(context.Background(), row, notice, tree, architect, noHolder); finished != nil {
		t.Fatalf("answer for an architect with no claim and no start queued = %v, want the notice finished undelivered", finished)
	}
}

// A notice for an owning architect whose claim failed is held too while a start that brings it
// work is queued: a failed child architect starts again at its child's next phase start
// (workflow's reviveArchitect), so the generation's one branch-refused notice waits for it rather
// than finishing undelivered to nobody. The second claim read is not used for a failed claim,
// which is never empty, so the hold rests on the queued start alone. The control is the same
// failed claim with no start queued, which finishes the notice undelivered.
func TestANoticeWaitsForAFailedArchitectWhoseStartIsQueued(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	root := record.Issue{Key: "LEGION-2", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-2",
		Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "A"}
	putOutboxIssue(t, pool, records, root)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	runner := &outbox{supervisor: sup, records: records, pool: pool, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	architect, err := claim.NewToken("legion", root.Key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: architect, Project: "legion", Tree: root.Key, Issue: root.Key,
		Role: claim.RoleArchitect, Generation: root.GenerationOf("start", claim.RoleArchitect), State: supervise.StateFailed}, ""); err != nil {
		t.Fatalf("make the architect's failed claim: %v", err)
	}
	tree := treeSnapshot{noticeRoute: noticeRoute{project: "legion", root: root, issues: map[string]record.Issue{root.Key: root}}}
	notice := record.Notice{Kind: record.BranchRefusedNotice, Role: claim.RoleArchitect, Reason: "GitHub refused the branch's create"}
	row := mustOutboxRow(t, root.Key, notice, time.Now())
	row.ID = 74
	noHolder := fmt.Errorf("publish notice: %w", notify.ErrNoHolder)

	start := mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Key, Role: claim.RoleArchitect,
		Generation: root.GenerationOf("start", claim.RoleArchitect), Task: "open the tree"}, time.Now())
	var startID int64
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		startID, err = records.EnqueueID(ctx, tx, start)
		return err
	}); err != nil {
		t.Fatalf("queue the architect's start: %v", err)
	}
	if held := runner.noticeAnswered(context.Background(), row, notice, tree, architect, noHolder); !errors.Is(held, errNoticeWaits) || !routineWait(held) {
		t.Fatalf("answer for a failed architect whose start is queued = %v, want the notice held for it as a routine wait (errNoticeWaits)", held)
	}

	if _, err := pool.Exec(context.Background(), `delete from outbox where id = $1`, startID); err != nil {
		t.Fatalf("finish the architect's start: %v", err)
	}
	if finished := runner.noticeAnswered(context.Background(), row, notice, tree, architect, noHolder); finished != nil {
		t.Fatalf("answer for a failed architect with no start queued = %v, want the notice finished undelivered", finished)
	}
}

// startBetweenReads is the record store with the run of the owning architect's start landing
// inside the notice's read of the architect's role run: land runs once, at the first RoleRun,
// before the store reads the run, and makes the start's claim and finishes its row, in the order
// the outbox's run of a start does (the claim made, then the row finished).
type startBetweenReads struct {
	record.Store
	land func()
}

func (s *startBetweenReads) RoleRun(ctx context.Context, tx pgx.Tx, token claim.Token, issue record.Issue, role claim.Role) (record.RoleRun, error) {
	if land := s.land; land != nil {
		s.land = nil
		land()
	}
	return s.Store.RoleRun(ctx, tx, token, issue, role)
}

// A start of the owning architect that makes its claim and finishes its row after the notice read
// the claim, and before it read the start rows, leaves neither read showing the architect: the
// first saw no claim, the second no queued start. The notice is held for that architect all the
// same, as the claim is read again after the rows, the order a role run is read in
// (record.Postgres.RoleRuns). With the claim read before the rows alone, the notice finished
// undelivered to an architect that had just come, and a branch-refused notice, which its record
// tells once a generation, was then lost for good.
func TestANoticeWaitsForAnArchitectWhoseStartRunsBetweenItsReads(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	root := record.Issue{Key: "LEGION-2", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-2",
		Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "A"}
	putOutboxIssue(t, pool, records, root)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architect, err := claim.NewToken("legion", root.Key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	start := mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Key, Role: claim.RoleArchitect,
		Generation: root.GenerationOf("start", claim.RoleArchitect), Task: "open the tree"}, time.Now())
	var startID int64
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		startID, err = records.EnqueueID(ctx, tx, start)
		return err
	}); err != nil {
		t.Fatalf("queue the architect's start: %v", err)
	}
	landing := &startBetweenReads{Store: records, land: func() {
		if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: architect, Project: "legion", Tree: root.Key, Issue: root.Key,
			Role: claim.RoleArchitect, State: supervise.StateQueued}, ""); err != nil {
			t.Errorf("make the architect's claim: %v", err)
		}
		if _, err := pool.Exec(context.Background(), `delete from outbox where id = $1`, startID); err != nil {
			t.Errorf("finish the architect's start: %v", err)
		}
	}}
	runner := &outbox{supervisor: sup, records: landing, pool: pool, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	tree := treeSnapshot{noticeRoute: noticeRoute{project: "legion", root: root, issues: map[string]record.Issue{root.Key: root}}}
	notice := record.Notice{Kind: record.BranchRefusedNotice, Role: claim.RoleArchitect, Reason: "GitHub refused the branch's create"}
	row := mustOutboxRow(t, root.Key, notice, time.Now())
	row.ID = 73
	noHolder := fmt.Errorf("publish notice: %w", notify.ErrNoHolder)

	if held := runner.noticeAnswered(context.Background(), row, notice, tree, architect, noHolder); !errors.Is(held, errNoticeWaits) {
		t.Fatalf("answer for an architect whose start made its claim between the notice's two reads = %v, want the notice held for it (errNoticeWaits)", held)
	}
	if landing.land != nil {
		t.Fatal("the notice never read the architect's role run, so the start never landed between its reads")
	}
}

// What the outbox then logs for such a row: the wait line, naming the holder and the state the
// listener reported, and never "outbox row failed" — an unresponsive holder is the session's box
// under load, not a fault of the daemon's, and the row is tried again until its heartbeats land.
func TestAnUnresponsiveArchitectsNoticeIsLoggedAsAWaitNotAFailedRow(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, "LEGION-1", supervise.StateReady, "ses_architect")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":"role legion-LEGION-1-architect holder ses_architect lapsed; claim retained","reason":"holder_lapsed",`+
			`"holder":"ses_architect","holder_state":"unresponsive","last_seen":1,"claim_released":false}`)
	}))
	defer server.Close()
	clock := time.Now()
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "phase-finished", Role: claim.RolePlanner, Phase: phase.Planning}, clock))
	var logged bytes.Buffer
	runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION", records: records,
		notices: notify.New(server.URL, ""), supervisor: sup, project: "legion", now: func() time.Time { return clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}

	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run: %v", err)
	}

	if strings.Contains(logged.String(), "level=ERROR") || strings.Contains(logged.String(), `msg="outbox row failed"`) {
		t.Errorf("the notice of an unresponsive architect was logged as a failure:\n%s", logged.String())
	}
	if !strings.Contains(logged.String(), `msg="outbox row waits" row=1 kind=notice`) ||
		!strings.Contains(logged.String(), "ses_architect") || !strings.Contains(logged.String(), "unresponsive") {
		t.Errorf("no wait line naming the holder and its state:\n%s", logged.String())
	}
	if rows := outboxRows(t, pool); rows != 1 {
		t.Errorf("outbox rows = %d, want the notice kept for the session to answer for itself", rows)
	}
}
