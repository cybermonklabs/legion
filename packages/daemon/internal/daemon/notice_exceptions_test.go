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
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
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

// architectClaimOn creates issue's architect claim in state, registered as session. A claim
// launching, shim connected, registered or suspended has been launched, so it is at its first
// launch's generation, as supervise's writeTry gives each launch try one: the role-wait gate
// publishes nothing to a registered or suspended claim with no launch (roleWaitGate), and a
// launch in progress registers at the generation it was launched at (comesUp).
func architectClaimOn(t *testing.T, sup *supervisor, issue string, state supervise.ClaimState, session string) {
	t.Helper()
	token := mustClaimToken(t, issue, claim.RoleArchitect)
	c := supervise.Claim{
		Token: token, Project: "legion", Tree: "LEGION-1", Issue: issue, Role: claim.RoleArchitect,
		State: state, Session: session,
	}
	launching := state == supervise.StateLaunching || state == supervise.StateShimConnected
	if launching || state == supervise.StateRegistered || state == supervise.StateSuspended {
		c.Generation = 1
	}
	if launching {
		c.Locator = &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: token, Incarnation: "1:1",
			Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"}}
	}
	if _, _, err := sup.Create(context.Background(), c, ""); err != nil {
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
// again to release it; otherwise it waits the first step of the capped backoff
// (record.RoleWaitBackoff).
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
		{"a holder that lapsed, the claim relaunching", "no_holder", supervise.StateLaunching, "", "", record.RoleWaitBackoff(0)},
		{"a late receipt while the claim relaunches", "receipt_timeout", supervise.StateLaunching, "", "ses_stopped", record.RoleWaitBackoff(0)},
		{"a late receipt from the stopped session after the new one registered", "receipt_timeout", supervise.StateRegistered, "ses_new", "ses_stopped", record.RoleWaitBackoff(0)},
		{"a late receipt from the stopped session after the new one is ready", "receipt_timeout", supervise.StateReady, "ses_new", "ses_stopped", 0},
		{"a late receipt from a resumed session before it said ready", "receipt_timeout", supervise.StateRegistered, "ses_arch", "ses_arch", record.RoleWaitBackoff(0)},
		{"a late receipt from a resumed session that said ready inside the receipt window", "receipt_timeout", supervise.StateReady, "ses_arch", "ses_arch", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaimOn(t, sup, "LEGION-1", tc.architect, tc.session)
			architect := architectTopicToken(t, "LEGION-1")
			clock := time.Now()
			publisher := &holderPublisher{}
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion",
				now: func() time.Time { return clock }}
			notice := record.Notice{Kind: "pr-blocked", Role: claim.RoleArchitect, Reason: "review_round_cap"}
			report := laneReport{"evt-exception", tc.reason, architectTopic(t, "LEGION-1"), "pr-blocked on LEGION-2", notice, "legion-outbox:7", tc.recipient}

			if err := runner.rehold(context.Background(), report.envelope(t)); err != nil {
				t.Fatalf("rehold: %v", err)
			}
			var nextAt time.Time
			if err := pool.QueryRow(context.Background(), "select next_at from outbox where kind = 'notice'").Scan(&nextAt); err != nil {
				t.Fatalf("read the re-held row: %v", err)
			}
			want := `LEGION-2 {"kind": "pr-blocked", "role": "architect", "reason": "review_round_cap", "resends": 1, "resend_of": 7}`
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
				if supervise.Unregistered(tc.architect) {
					// The relaunch registers its session before the copy runs so roleWaitGate
					// admits the publish.
					machine, _ := sup.Machine(architect)
					sup.deps.Conns.(*fake.Conns).Register(architect, fake.NewConn())
					comesUp(t, machine, false)
				}
			}
			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatalf("run once due: %v", err)
			}
			_, delivered := publisher.snapshot()
			if fmt.Sprint(deliveredKinds(t, delivered)) != "[pr-blocked to LEGION-1]" || outboxRows(t, pool) != 0 {
				t.Fatalf("delivered %v with %d rows left, want the re-held notice at the root architect", deliveredKinds(t, delivered), outboxRows(t, pool))
			}
			if sent := delivered[0]; sent.key != "legion-outbox:7" || sent.payload.(record.Notice).ResendOf != 0 {
				t.Fatalf("the copy went out under key %q with payload %+v; want the key of row 7, and the notice without the row it copies", sent.key, sent.payload)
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
			architect := architectTopicToken(t, "LEGION-1")
			clock := microClock()
			publisher := &holderPublisher{}
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", notices: publisher, supervisor: sup, project: "legion"}
			runner.records = wakingRecords(runner)
			runLanes(t, runner, clock)

			notice := record.Notice{Kind: "pr-blocked", Role: claim.RoleArchitect, Reason: "review_round_cap"}
			report := laneReport{"evt-exception", tc.reason, architectTopic(t, "LEGION-1"), "pr-blocked on LEGION-2", notice, "legion-outbox:7", tc.recipient}
			delay := record.RoleWaitBackoff(0)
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
				if supervise.Unregistered(tc.architect) {
					machine, _ := sup.Machine(architect)
					sup.deps.Conns.(*fake.Conns).Register(architect, fake.NewConn())
					comesUp(t, machine, false)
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
			if fmt.Sprint(deliveredKinds(t, delivered)) != "[pr-blocked to LEGION-1]" || delivered[0].key != "legion-outbox:7" {
				t.Fatalf("delivered %v under key %q, want the re-held notice at the root architect under the key of the row it copies", deliveredKinds(t, delivered), delivered[0].key)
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
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion", now: time.Now}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "pr-blocked", Role: claim.RoleArchitect, Reason: "review_round_cap"}, time.Now()))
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
	published, _ := record.ParseOutboxKey(sent.key)
	want := fmt.Sprintf(`LEGION-2 {"kind": "pr-blocked", "role": "architect", "reason": "review_round_cap", "resends": 1, "resend_of": %d}`, published)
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
	notice := record.Notice{Kind: "pr-blocked", Role: claim.RoleArchitect, Reason: "review_round_cap"}
	root := "notifications.role.legion-legion-legion-1-architect"
	for _, tc := range []struct {
		name   string
		report laneReport
	}{
		{"another project's architect", laneReport{"evt-exception", "delivery_failed", "notifications.role.legion-other-legion-1-architect", "pr-blocked on LEGION-2", notice, "legion-outbox:7", "ses_live"}},
		{"another project's issue", laneReport{"evt-exception", "delivery_failed", root, "pr-blocked on OTHER-2", notice, "legion-outbox:7", "ses_live"}},
		{"a phase worker's role", laneReport{"evt-exception", "delivery_failed", "notifications.role.legion-legion-legion-2-planner", "pr-blocked on LEGION-2", notice, "legion-outbox:7", "ses_live"}},
		{"the merge queue's READY", laneReport{"evt-exception", "delivery_failed", "notifications.role.merge-queue", "READY #42 at abc123", "READY #42 at abc123", "legion-outbox:7", "ses_live"}},
		{"another publisher's key", laneReport{"evt-exception", "delivery_failed", root, "pr-blocked on LEGION-2", notice, "envoy.agent.42", "ses_live"}},
		{"a summary of another kind", laneReport{"evt-exception", "delivery_failed", root, "held on LEGION-2", notice, "legion-outbox:7", "ses_live"}},
		{"a summary naming no issue", laneReport{"evt-exception", "delivery_failed", root, "pr-blocked on everything", notice, "legion-outbox:7", "ses_live"}},
		{"a payload that is not a notice", laneReport{"evt-exception", "delivery_failed", root, "pr-blocked on LEGION-2", map[string]string{"kind": "pr-blocked", "packet": "READY"}, "legion-outbox:7", "ses_live"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaimOn(t, sup, "LEGION-1", supervise.StateWorking, "ses_live")
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: record.NewStore(), supervisor: sup, project: "legion", now: time.Now}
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
	notice := record.Notice{Kind: "pr-blocked", Role: claim.RoleArchitect, Reason: "review_round_cap"}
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
				supervisor: sup, project: "legion", now: time.Now}
			report := laneReport{"evt-refused", tc.reason, topic, "pr-blocked on LEGION-2", notice, "legion-outbox:7", tc.recipient}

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

// One completed publish of a row is queued again once, however many reports name it: a publish
// whose 200 was lost is retried under the same row key, and the listener reports each failed
// forward with a fresh event id. A report of a copy whose row is still queued and not leased adds
// nothing, since that row runs again by itself; once the copy's publish has finished, its report
// queues one more copy. A report that arrives while the publish of a notice other than a no-reader
// notice is still in flight queues a copy at once, since that row's finish keeps nothing for the
// report. Reports that cannot be read are refused and change nothing.
func TestARowCopyIsQueuedOnceAndAnUnreadableReportIsRefused(t *testing.T) {
	t.Parallel()
	t.Run("completed_publish", func(t *testing.T) {
		ctx := context.Background()
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		noticeTree(t, pool, records, false)
		sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
		architectClaimOn(t, sup, "LEGION-1", supervise.StateWorking, "ses_live")
		publisher := &holderPublisher{}
		clock := time.Now().UTC().Truncate(time.Microsecond)
		runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records,
			notices: publisher, supervisor: sup, project: "legion", now: func() time.Time { return clock }}
		notice := record.Notice{Kind: "pr-blocked", Role: claim.RoleArchitect, Reason: "review_round_cap"}
		enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", notice, clock))
		original := noticeRowID(t, pool)
		key := record.OutboxKey(original)
		topic := architectTopic(t, "LEGION-1")
		waitFor := record.WaitForReady(architectTopicToken(t, "LEGION-1"))
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatalf("publish the original notice: %v", err)
		}
		_, delivered := publisher.snapshot()
		if len(delivered) != 1 || outboxRows(t, pool) != 0 {
			t.Fatalf("published %+v with %d rows left, want the original publish finished", delivered, outboxRows(t, pool))
		}
		sent := delivered[0]
		if sent.topic != topic || sent.message != "pr-blocked on LEGION-2" || sent.key != key ||
			!reflect.DeepEqual(sent.payload, notice) {
			t.Fatalf("published %+v, want the original notice at its owning architect under %q", sent, key)
		}
		for _, eventID := range []string{"evt-first-forward", "evt-retried-forward", "evt-retried-forward"} {
			report := laneReport{eventID, "delivery_failed", sent.topic, sent.message, sent.payload, sent.key, "ses_live"}
			if err := runner.rehold(ctx, report.envelope(t)); err != nil {
				t.Fatalf("rehold the completed publish: %v", err)
			}
		}
		if got := queuedNotices(t, pool); len(got) != 1 {
			t.Fatalf("queued %v after three reports of one completed publish, want one copy", got)
		}
		first := oneCopyOfNotice(t, pool, original)
		if first.resends != 1 || first.waitFor != waitFor {
			t.Fatalf("the first copy is %+v, want one resend waiting for %q", first, waitFor)
		}
		copied := notice
		copied.Resends = 1
		report := laneReport{"evt-copy-forward", "delivery_failed", sent.topic, sent.message, copied, sent.key, "ses_live"}
		if err := runner.rehold(ctx, report.envelope(t)); err != nil {
			t.Fatalf("report the still-queued copy: %v", err)
		}
		if got := queuedNotices(t, pool); len(got) != 1 || noticeRowID(t, pool) != first.id {
			t.Fatalf("queued %v after a report of the still-queued copy, want the same row %d alone", got, first.id)
		}
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatalf("publish the first copy: %v", err)
		}
		_, delivered = publisher.snapshot()
		if len(delivered) != 2 || outboxRows(t, pool) != 0 {
			t.Fatalf("published %+v with %d rows left, want the original and its first copy finished", delivered, outboxRows(t, pool))
		}
		sent = delivered[1]
		if sent.topic != topic || sent.message != "pr-blocked on LEGION-2" || sent.key != key ||
			!reflect.DeepEqual(sent.payload, copied) {
			t.Fatalf("published %+v, want the first copy at its owning architect under the original key %q", sent, key)
		}
		// The report sent while the copy was queued marked nothing, so the same event now queues
		// the next copy.
		if err := runner.rehold(ctx, report.envelope(t)); err != nil {
			t.Fatalf("report the completed copy: %v", err)
		}
		report.eventID = "evt-copy-forward-again"
		if err := runner.rehold(ctx, report.envelope(t)); err != nil {
			t.Fatalf("repeat the report of the completed copy: %v", err)
		}
		if got := queuedNotices(t, pool); len(got) != 1 {
			t.Fatalf("queued %v after reports of the completed copy, want one new copy", got)
		}
		second := oneCopyOfNotice(t, pool, original)
		if second.id == first.id || second.resends != 2 || second.waitFor != waitFor {
			t.Fatalf("the next copy is %+v, want a new row with two resends waiting for %q", second, waitFor)
		}
		for _, malformed := range [][]byte{[]byte("not json"), []byte(`{"event_id":"evt-2","source":"agent","payload":"{}"}`), []byte(`{"event_id":"evt-3","source":"envoy","payload":"not json"}`)} {
			if err := runner.rehold(ctx, malformed); !errors.Is(err, errNoticeException) {
				t.Fatalf("rehold(%s) = %v, want a malformed-report refusal", malformed, err)
			}
		}
		if got := queuedNotices(t, pool); len(got) != 1 || noticeRowID(t, pool) != second.id {
			t.Fatalf("queued %v after the malformed reports, want the same row %d alone", got, second.id)
		}
		clock = second.due
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatalf("publish the second copy: %v", err)
		}
		_, delivered = publisher.snapshot()
		if len(delivered) != 3 || outboxRows(t, pool) != 0 {
			t.Fatalf("published %+v with %d rows left, want the original and both copies finished", delivered, outboxRows(t, pool))
		}
		copied.Resends = 2
		sent = delivered[2]
		if sent.topic != topic || sent.message != "pr-blocked on LEGION-2" || sent.key != key ||
			!reflect.DeepEqual(sent.payload, copied) {
			t.Fatalf("published %+v, want the second copy at its owning architect under the original key %q", sent, key)
		}
	})
	t.Run("failed_forward_before_publish_answer", func(t *testing.T) {
		ctx := context.Background()
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		noticeTree(t, pool, records, false)
		sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
		architectClaimOn(t, sup, "LEGION-1", supervise.StateWorking, "ses_live")
		publisher := &gatedPublisher{holderPublisher: &holderPublisher{}, gate: newGate()}
		clock := time.Now().UTC().Truncate(time.Microsecond)
		runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records,
			notices: publisher, supervisor: sup, project: "legion", now: func() time.Time { return clock }}
		notice := record.Notice{Kind: "pr-blocked", Role: claim.RoleArchitect, Reason: "review_round_cap"}
		enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", notice, clock))
		original := noticeRowID(t, pool)
		key := record.OutboxKey(original)
		topic := architectTopic(t, "LEGION-1")
		var runErr error
		done := make(chan struct{})
		go func() {
			runErr = runner.RunOnce(ctx)
			close(done)
		}()
		t.Cleanup(func() {
			publisher.gate.open()
			testwait.Receive(t, "the blocked publish to finish", done)
		})
		testwait.Eventually(t, "the ordinary notice to reach the blocked publisher", func() bool {
			return publisher.gate.entries() == 1
		})
		var lease string
		if err := pool.QueryRow(ctx, "select lease_token from outbox where id = $1", original).Scan(&lease); err != nil {
			t.Fatalf("read the blocked notice's lease: %v", err)
		}
		if lease == "" {
			t.Fatal("the blocked ordinary notice has no lease")
		}
		report := laneReport{"evt-before-publish-answer", "delivery_failed", topic, "pr-blocked on LEGION-2", notice, key, "ses_live"}
		for _, eventID := range []string{"evt-before-publish-answer", "evt-before-publish-answer-again", "evt-before-publish-answer-again"} {
			report.eventID = eventID
			if err := runner.rehold(ctx, report.envelope(t)); err != nil {
				t.Fatalf("report the failed forward before its publish answers: %v", err)
			}
		}
		early := oneCopyOfNotice(t, pool, original)
		if early.resends != 1 || early.waitFor != record.WaitForReady(architectTopicToken(t, "LEGION-1")) {
			t.Fatalf("the early report queued %+v, want one resend waiting for its owning architect", early)
		}
		if _, delivered := publisher.snapshot(); len(delivered) != 0 || outboxRows(t, pool) != 2 {
			t.Fatalf("published %+v with %d rows left before the answer, want the leased original and one copy", delivered, outboxRows(t, pool))
		}
		publisher.gate.open()
		testwait.Receive(t, "the original publish and finish to return", done)
		if runErr != nil {
			t.Fatalf("publish and finish the original notice: %v", runErr)
		}
		if got := queuedNotices(t, pool); len(got) != 1 || noticeRowID(t, pool) != early.id {
			t.Fatalf("queued %v after the original finished, want its early copy %d alone", got, early.id)
		}
		if err := runner.rehold(ctx, report.envelope(t)); err != nil {
			t.Fatalf("repeat the original's report after its finish: %v", err)
		}
		if got := queuedNotices(t, pool); len(got) != 1 || noticeRowID(t, pool) != early.id {
			t.Fatalf("queued %v after the late duplicate report, want the same copy %d alone", got, early.id)
		}
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatalf("publish the copy retained by the early report: %v", err)
		}
		_, delivered := publisher.snapshot()
		if len(delivered) != 2 || outboxRows(t, pool) != 0 {
			t.Fatalf("published %+v with %d rows left, want the original attempt and its one copy finished", delivered, outboxRows(t, pool))
		}
		for i, sent := range delivered {
			expected := notice
			expected.Resends = i
			if sent.topic != topic || sent.message != "pr-blocked on LEGION-2" || sent.key != key ||
				!reflect.DeepEqual(sent.payload, expected) {
				t.Fatalf("publish %d was %+v, want its notice at the owning architect under the original key %q", i, sent, key)
			}
		}
	})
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

// A listener that confirms a role message before it answers says when it could not forward a
// notice at all (504 delivery_failed): no live holder to forward to, a read that failed or ran out
// of time, a forward not shown to reach the server, as while the hub is down. The row is not
// re-held and no copy is queued: it waits for its architect (roleWait) and is retried on the
// capped backoff of a role wait as long as the answer lasts, so an outage drops nothing, and goes
// once the listener
// can forward it. It is no notice held for an architect that holds no role (errNoticeWaits).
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
		now: func() time.Time { return clock }}
	notice := record.Notice{Kind: "pr-blocked", Role: claim.RoleArchitect, Reason: "review_round_cap"}
	row := mustOutboxRow(t, "LEGION-2", notice, clock)
	enqueueOutbox(t, pool, records, row)
	row.ID = noticeRowID(t, pool)
	row.LeaseToken = leaseOutboxRow(t, pool, row.ID)
	var notDelivered notify.ErrNotDelivered
	if err := runner.execute(context.Background(), row); !errors.As(err, &notDelivered) || notDelivered.Reason != notify.ReasonDeliveryFailed ||
		errors.Is(err, errNoticeWaits) || !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("execute = %v, want the listener's delivery_failed answer kept as a wait for the architect", err)
	}
	if _, err := pool.Exec(context.Background(), "update outbox set lease_token = '', lease_until = null where id = $1", row.ID); err != nil {
		t.Fatalf("release the lease: %v", err)
	}

	const ticks = 5
	for tick := range ticks {
		if err := runner.RunOnce(context.Background()); err != nil {
			t.Fatalf("tick %d: %v", tick, err)
		}
		clock = clock.Add(2 * time.Minute)
	}
	want := `LEGION-2 {"kind": "pr-blocked", "role": "architect", "reason": "review_round_cap"}`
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
	runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion", now: time.Now}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "pr-blocked", Role: claim.RoleArchitect, Reason: "review_round_cap"}, time.Now()))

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
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: notify.New(listener.URL, ""), supervisor: sup, project: "legion", now: time.Now}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "pr-blocked", Role: claim.RoleArchitect, Reason: "review_round_cap"}, time.Now()))

	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run: %v", err)
	}
	if rows := outboxRows(t, pool); rows != 0 {
		t.Fatalf("%d rows left after the listener answered 403 publish_denied, want the row finished undelivered: the denial repeats until an operator changes the grant", rows)
	}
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
				project: "legion", now: time.Now}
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
		project: "legion", now: time.Now}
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
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, project: "legion", now: time.Now}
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
// to the stopped session's registration and reports each copy as a late receipt from it. The
// copies have no limit and go on the capped backoff of the copies sent before them
// (record.RoleWaitBackoff), at 0, 5, 10, 15, 25, 45, 80, 145, 275 and 535 s, so an architect that
// takes the role back after four minutes, or after seven, still receives the notice once, and
// nothing is dropped. The stopped session's registration lapses 5 minutes after it stopped, and
// the listener refuses a publish from then until the relaunch; no copy falls in that window at
// either relaunch, so no refused publish is exercised here (a refused notice's wait is the role
// wait tests', TestRoleWaitCapDoublesToFiveMinutesForEveryRefusal among them).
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
				now: func() time.Time { return clock }}
			enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "pr-blocked", Role: claim.RoleArchitect, Reason: "review_round_cap"}, start))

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

// Once the architect's claim is ready again, the copy waiting out its re-send delay is due at once:
// the ready's release makes it due (the end of the ready's decision tells the claim-change hook,
// workflowRuntime.claimChanged), and it arrives at the relaunch itself rather than at its delay's
// end. So a notice written after the relaunch is not held behind that copy by the per-architect
// fence for minutes: it arrives within seconds, after the waiting copy, and the waiting copy
// arrives once. A Go relaunch resumes the claim's session file, so the relaunched agent registers
// the same session id the stopped one had; a relaunch onto a new session is released the same way.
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
			hooks := &workflowRuntime{log: quietLogger(), changed: newWakeSet[string]()}
			sup.deps.ClaimChanged = hooks.claimChanged
			architectClaimOn(t, sup, "LEGION-1", supervise.StateRegistered, tc.stopped)
			architect := architectTopicToken(t, "LEGION-1")
			start := time.Now()
			clock := start
			relaunched := start.Add(4 * time.Minute)
			written := relaunched.Add(30 * time.Second)
			publisher := &holderPublisher{}
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion",
				now: func() time.Time { return clock }}
			hooks.outbox = runner
			enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "pr-blocked", Role: claim.RoleArchitect, Reason: "review_round_cap"}, start))

			taken, received, readyDone, writtenDone := 0, []string{}, false, false
			var arrivedA, arrivedB time.Time
			for clock.Before(start.Add(15*time.Minute)) && arrivedB.IsZero() {
				if !readyDone && !clock.Before(relaunched) {
					// The relaunched agent takes the role back and says it is ready; the end of that
					// decision tells the claim-change hook, whose release runs here.
					machine, _ := sup.Machine(architect)
					if err := machine.Handle(context.Background(), supervise.RequestReady{Claim: architect, Generation: machine.Claim().Generation, Session: machine.Claim().Session}); err != nil {
						t.Fatalf("ready at %s: %v", clock.Sub(start), err)
					}
					machine.Wait()
					keys, _ := hooks.changed.take(context.Background())
					if err := runner.releaseChanged(context.Background(), keys); err != nil {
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
					switch kind {
					case "pr-blocked":
						arrivedA = clock
					case "design-approved":
						arrivedB = clock
					}
				}
				taken = len(delivered)
				clock = clock.Add(5 * time.Second)
			}
			if fmt.Sprint(received) != "[pr-blocked design-approved]" || !arrivedA.Equal(relaunched) || arrivedB.IsZero() || arrivedB.Sub(written) > 10*time.Second {
				t.Fatalf("received %v, the waiting copy %s after the start (the relaunch at %s), the later notice %s after it was written; want the waiting copy at the relaunch, then the later notice within seconds",
					received, arrivedA.Sub(start), relaunched.Sub(start), arrivedB.Sub(written))
			}
		})
	}
}

// architectTopicToken is issue's architect claim token.
func architectTopicToken(t *testing.T, issue string) claim.Token {
	t.Helper()
	return mustClaimToken(t, issue, claim.RoleArchitect)
}

// architectsWaitingNotices enqueues, due at later, the notices of
// TestAReadyArchitectReleasesOnlyItsOwnNotices, each waiting for the architect its last run found
// (record.OutboxWait.WaitFor): a re-held copy of the root's and one of another tree's root's, which
// wait for their architect's ready as every copy does (reholdNotice); the root's own, held while
// its architect had not said it was ready, which waits for any change of that claim; and a copy of
// the sub-architect's, which waits for the sub-architect's ready.
func architectsWaitingNotices(t *testing.T, pool *store.Pool, records record.Store, later time.Time) {
	t.Helper()
	for _, c := range []struct {
		issue, architect string
		resends          int
		waits            func(claim.Token) string
	}{
		{"LEGION-1", "LEGION-1", 1, record.WaitForReady}, // a re-held copy of the root's
		{"LEGION-1", "LEGION-1", 0, record.WaitForClaim}, // the root's, held while its architect was not ready
		{"LEGION-3", "LEGION-2", 1, record.WaitForReady}, // the sub-architect's: LEGION-3 is under LEGION-2, whose sub-architect runs
		{"LEGION-9", "LEGION-9", 1, record.WaitForReady}, // another tree's root's
	} {
		row := mustOutboxRow(t, c.issue, record.Notice{Kind: "pr-blocked", Role: claim.RoleArchitect, Resends: c.resends}, later)
		row.Wait.WaitFor = c.waits(architectTopicToken(t, c.architect))
		enqueueOutbox(t, pool, records, row)
	}
}

// A ready releases every notice that waits for its architect, a re-held copy or one held while
// the architect was away; a notice that waits for another architect of the tree keeps its time.
// One release serves every architect that became ready, each in its own tree.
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
	architectsWaitingNotices(t, pool, records, now.Add(record.RoleWaitBackoffMost))
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, project: "legion", now: func() time.Time { return now }}
	if err := releaseReadies(context.Background(), runner, architectTopicToken(t, "LEGION-1"), architectTopicToken(t, "LEGION-9")); err != nil {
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

// The end of a ready's decision tells the claim-change hook, which only records the ready's keys
// (workflowRuntime.claimChanged), so the machine's decision, and the ready route that waits on it,
// is answered without waiting on a release; the workflow's release loop then releases the
// architect's waiting notice.
func TestAReadyArchitectsNoticesAreReleasedOffItsDecision(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, project: "legion", now: time.Now}
	w := &workflowRuntime{outbox: runner, log: quietLogger(), changed: newWakeSet[string]()}
	sup.deps.ClaimChanged = w.claimChanged
	architectClaimOn(t, sup, "LEGION-1", supervise.StateRegistered, "ses_arch")
	architect := architectTopicToken(t, "LEGION-1")
	copied := mustOutboxRow(t, "LEGION-1", record.Notice{Kind: "pr-blocked", Role: claim.RoleArchitect, Resends: 1}, time.Now().Add(record.RoleWaitBackoffMost))
	copied.Wait.WaitFor = record.WaitForReady(architect)
	enqueueOutbox(t, pool, records, copied)
	due := func() bool {
		t.Helper()
		var due bool
		if err := pool.QueryRow(context.Background(), "select next_at <= $1 from outbox where "+notStateRows, time.Now()).Scan(&due); err != nil {
			t.Fatalf("read the waiting notice: %v", err)
		}
		return due
	}

	machine, _ := sup.Machine(architect)
	if err := machine.Handle(context.Background(), supervise.RequestReady{Claim: architect, Generation: machine.Claim().Generation, Session: "ses_arch"}); err != nil {
		t.Fatalf("the architect's ready: %v", err)
	}
	machine.Wait()
	if due() {
		t.Fatalf("the hook released the notice itself, so the ready's decision waited on the release")
	}
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		w.releaseChanged(ctx)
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
		{"the report names the claim's own ready session", "receipt_timeout", "ses_new", record.RoleWaitBackoff(1)},
		{"a lapsed holder, naming no session", "no_holder", "", record.RoleWaitBackoff(1)},
		{"a failed holder read, naming no session", "delivery_failed", "", record.RoleWaitBackoff(1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaimOn(t, sup, "LEGION-1", supervise.StateReady, "ses_new")
			clock := time.Now()
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: record.NewStore(), supervisor: sup, project: "legion", now: func() time.Time { return clock }}
			copied := record.Notice{Kind: "pr-blocked", Role: claim.RoleArchitect, Reason: "review_round_cap", Resends: 1}
			report := laneReport{"evt-exception", tc.reason, architectTopic(t, "LEGION-1"), "pr-blocked on LEGION-2", copied, "legion-outbox:7", tc.recipient}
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
		{"a third copy, another session", claimOn(supervise.StateWorking), 2, "ses_old", true},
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
			if _, _, err := sup.Create(context.Background(), supervise.Claim{
				Token: mustClaimToken(t, "LEGION-1", claim.RoleArchitect), Project: "legion", Tree: "LEGION-1", Issue: "LEGION-1", Role: claim.RoleArchitect,
				State: tc.state, Session: "ses_new", Generation: tc.launch,
			}, ""); err != nil {
				t.Fatalf("create the architect claim: %v", err)
			}
			var logged bytes.Buffer
			runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION", records: records, notices: &holderPublisher{},
				supervisor: sup, project: "legion", now: time.Now}
			notice := record.Notice{Kind: "catch-up", Role: claim.RoleArchitect, Reason: "generation 1",
				CatchUp: &record.CatchUp{Generation: 1, Launch: 2, Gates: []record.CatchUpGate{{Step: record.DesignStepSpec, Gated: true, Unregistered: true}}, Issues: []record.CatchUpIssue{}}}
			report := laneReport{"evt-exception", "receipt_timeout", architectTopic(t, "LEGION-1"), "catch-up on LEGION-1", notice, "legion-outbox:7", "ses_stopped"}

			if err := runner.rehold(context.Background(), report.envelope(t)); err != nil {
				t.Fatalf("rehold: %v", err)
			}
			queued := queuedNotices(t, pool)
			superseded := strings.Contains(logged.String(), `msg="outbox catch-up not re-held: a newer catch-up supersedes it"`)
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
	if _, _, err := sup.Create(context.Background(), supervise.Claim{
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
		supervisor: sup, project: "legion", now: func() time.Time { return clock }, engine: wakeEngine(records, nil, func() time.Time { return clock })}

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
// kept and waits for its architect (roleWait), tried again on the capped backoff of a role wait
// (record.RoleWaitBackoff), so the notice reaches that session once its heartbeats land, and no
// copy of it is queued. The answer is a wait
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
	runner := &outbox{supervisor: sup, log: quietLogger()}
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

	kept := runner.noticeAnswered(context.Background(), row, notice, treeSnapshot{}, architect, supervise.ClaimView{}, refused())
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
	if dropped := runner.noticeAnswered(context.Background(), row, notice, treeSnapshot{}, architect, supervise.ClaimView{}, refused()); dropped != nil {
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
	runner := &outbox{supervisor: sup, records: records, pool: pool, log: quietLogger()}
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
	if held := runner.noticeAnswered(context.Background(), row, notice, tree, architect, supervise.ClaimView{}, noHolder); !errors.Is(held, errNoticeWaits) {
		t.Fatalf("answer for an architect whose start is queued = %v, want the notice held for it (errNoticeWaits)", held)
	}

	if _, err := pool.Exec(context.Background(), `delete from outbox where id = $1`, startID); err != nil {
		t.Fatalf("finish the architect's start: %v", err)
	}
	if finished := runner.noticeAnswered(context.Background(), row, notice, tree, architect, supervise.ClaimView{}, noHolder); finished != nil {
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
	runner := &outbox{supervisor: sup, records: records, pool: pool, log: quietLogger()}
	architect, err := claim.NewToken("legion", root.Key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := sup.Create(context.Background(), supervise.Claim{Token: architect, Project: "legion", Tree: root.Key, Issue: root.Key,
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
	if held := runner.noticeAnswered(context.Background(), row, notice, tree, architect, supervise.ClaimView{State: supervise.StateFailed}, noHolder); !errors.Is(held, errNoticeWaits) {
		t.Fatalf("answer for a failed architect whose start is queued = %v, want the notice held for its claim (errNoticeWaits)", held)
	}

	if _, err := pool.Exec(context.Background(), `delete from outbox where id = $1`, startID); err != nil {
		t.Fatalf("finish the architect's start: %v", err)
	}
	if finished := runner.noticeAnswered(context.Background(), row, notice, tree, architect, supervise.ClaimView{State: supervise.StateFailed}, noHolder); finished != nil {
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
		if _, _, err := sup.Create(context.Background(), supervise.Claim{Token: architect, Project: "legion", Tree: root.Key, Issue: root.Key,
			Role: claim.RoleArchitect, State: supervise.StateQueued}, ""); err != nil {
			t.Errorf("make the architect's claim: %v", err)
		}
		if _, err := pool.Exec(context.Background(), `delete from outbox where id = $1`, startID); err != nil {
			t.Errorf("finish the architect's start: %v", err)
		}
	}}
	runner := &outbox{supervisor: sup, records: landing, pool: pool, log: quietLogger()}
	tree := treeSnapshot{noticeRoute: noticeRoute{project: "legion", root: root, issues: map[string]record.Issue{root.Key: root}}}
	notice := record.Notice{Kind: record.BranchRefusedNotice, Role: claim.RoleArchitect, Reason: "GitHub refused the branch's create"}
	row := mustOutboxRow(t, root.Key, notice, time.Now())
	row.ID = 73
	noHolder := fmt.Errorf("publish notice: %w", notify.ErrNoHolder)

	if held := runner.noticeAnswered(context.Background(), row, notice, tree, architect, supervise.ClaimView{}, noHolder); !errors.Is(held, errNoticeWaits) {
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
		notices: notify.New(server.URL, ""), supervisor: sup, project: "legion", now: func() time.Time { return clock }}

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
