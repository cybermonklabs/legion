package daemon

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// podNoticeMessages is the bodies of the Dispatch messages the outbox queued on issue, oldest first:
// what writeUnheardPodNotice writes for a person to read.
func podNoticeMessages(t *testing.T, pool *store.Pool, issue string) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select coalesce(payload->>'body', '') from outbox
		where kind = 'dispatch_message' and issue = $1 order by id`, issue)
	if err != nil {
		t.Fatalf("read the messages on %s: %v", issue, err)
	}
	defer rows.Close()
	var bodies []string
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			t.Fatal(err)
		}
		bodies = append(bodies, body)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return bodies
}

// A pod notice whose owning architect is a claim of the notice's own pod, suspended by the operator
// or the controller, waits for nobody: that suspension holds the pod's update rounds and keeps the
// pod from the idle release, so it is itself what the notice reports, and the architect takes no
// notice until it is lifted. Before, the row waited for the architect while the round stood told.
// The notice is written on the issue instead, once, however often the row runs, with a person's
// steps and the command that resumes the architect (architectCannotTake, writeUnheardPodNotice),
// and the row ends. The idle release's pod-wait-held notice is the case here.
//
// The control is the same notice of the root's child, whose owner walk ends at the suspended root
// architect: that architect is no claim of the child's pod, so its suspension holds nothing the
// notice reports, and the row waits for it as every notice waits for an absent architect.
func TestAPodNoticeIsWrittenOnTheIssueWhenItsArchitectsSuspensionHoldsThePod(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		by    supervise.SuspendSource
		issue string
		// written is how many messages the run writes on the notice's issue, and waits whether the
		// row waits for its architect instead.
		written int
		waits   bool
	}{
		{name: "the_operator_suspended_the_root_architect", by: supervise.SuspendedByOperator, issue: "LEGION-1", written: 1},
		{name: "the_controller_suspended_the_root_architect", by: supervise.SuspendedByController, issue: "LEGION-1", written: 1},
		{name: "control:_a_notice_of_the_child's_pod", by: supervise.SuspendedByOperator, issue: "LEGION-2", waits: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architect := mustClaimToken(t, "LEGION-1", claim.RoleArchitect)
			if _, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: architect, Project: "legion", Tree: "LEGION-1", Issue: "LEGION-1",
				Role: claim.RoleArchitect, State: supervise.StateSuspended, SuspendedBy: tc.by}, ""); err != nil {
				t.Fatalf("create the root architect suspended by %s: %v", tc.by, err)
			}
			publisher := &holderPublisher{}
			publisher.setAbsent(architectTopic(t, "LEGION-1"))
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher,
				supervisor: sup, project: "legion", now: time.Now}
			waiting := record.Notice{Kind: record.PodWaitHeldNotice, Role: claim.RoleImplementer,
				Reason: "implementer of " + tc.issue + " cannot start. The pod of " + tc.issue + " was made before the deployment defined implementer, and no role runs in it."}
			row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, tc.issue, waiting, time.Now()))
			// The row runs twice, as a run whose finish was lost runs again.
			for range 2 {
				err := runner.notice(ctx, row, waiting)
				if tc.waits {
					if err == nil {
						t.Fatal("the notice of the child's pod ran to an end, want it to wait for the root architect")
					}
					continue
				}
				if err != nil {
					t.Fatalf("run the pod-wait-held notice: %v", err)
				}
			}
			messages := podNoticeMessages(t, pool, tc.issue)
			if len(messages) != tc.written {
				t.Fatalf("messages on %s = %q, want %d", tc.issue, messages, tc.written)
			}
			if _, delivered := publisher.snapshot(); len(delivered) != 0 {
				t.Fatalf("the notice was published %+v, want nothing: its architect holds no session", delivered)
			}
			if tc.waits {
				return
			}
			for _, want := range []string{"pod-wait-held notice", "suspended", waiting.Reason,
				"legion claims resume --claim " + string(architect)} {
				if !strings.Contains(messages[0], want) {
					t.Errorf("the message on the issue %q does not say %q", messages[0], want)
				}
			}
		})
	}
}

// A pod notice the listener will never forward to its architect ends with a person told: the
// architect's session does not take the notice's delivery mode, the listener's NATS grant denies the
// forward, or the last copy the re-hold schedule allows was not delivered either. Each of those
// endings repeats until something outside the daemon changes, so the notice is written on the issue
// once, beside the record of how it ended (writeUnheardPodNotice). Before, each ended with nobody
// told. The workspace-no-reader notice is the case here.
//
// The control is a publish the listener takes: the architect is told, and nothing is written on the
// issue.
func TestAPodNoticeTheListenerWillNeverForwardIsWrittenOnTheIssue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		// publisher is the listener the row is published to, run is how the notice ends, and
		// says is what the message on the issue says of why.
		publisher outboxNotices
		run       func(*testing.T, *noReaderReholdRig)
		says      string
		written   int
	}{
		{name: "its_architect's_session_does_not_take_the_delivery_mode", written: 1, says: "does not take the delivery mode",
			publisher: &outboxPublisher{err: fmt.Errorf(`publish notice: listener returned 403 Forbidden: %w`, notify.ErrRefusedByHolder{Holder: "ses_arch"})}},
		{name: "the_listener's_grant_denies_the_forward", written: 1, says: "NATS grant",
			publisher: &outboxPublisher{err: fmt.Errorf(`publish notice: listener returned 403 Forbidden: %w`,
				notify.ErrPublishDenied{Message: "envoy: the message bus denied the publish under this listener's own permissions"})}},
		{name: "the_last_copy_was_not_delivered", written: 1, says: "sent the notice again the most times", publisher: &holderPublisher{},
			run: func(t *testing.T, rig *noReaderReholdRig) {
				t.Helper()
				last := len(noticeReholdDelays)
				enqueueOutbox(t, rig.pool, rig.records, mustOutboxRow(t, "LEGION-1", rig.copyOf(last), rig.clock))
				if err := rig.runner.RunOnce(ctx); err != nil {
					t.Fatalf("run the architect's row and its last copy: %v", err)
				}
				for range 2 {
					if err := rig.runner.rehold(ctx, rig.report(t, "evt-failed", last)); err != nil {
						t.Fatalf("rehold: %v", err)
					}
				}
			}},
		{name: "control:_the_listener_takes_the_publish", publisher: &holderPublisher{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newNoReaderReholdRig(t, false, tc.publisher)
			if tc.run != nil {
				tc.run(t, rig)
			} else if err := rig.runner.RunOnce(ctx); err != nil {
				t.Fatalf("run the architect's row: %v", err)
			}
			messages := podNoticeMessages(t, rig.pool, "LEGION-1")
			if len(messages) != tc.written {
				t.Fatalf("messages on LEGION-1 = %q, want %d", messages, tc.written)
			}
			if tc.written == 0 {
				return
			}
			for _, want := range []string{"workspace-no-reader notice", tc.says, rig.notice.Reason} {
				if !strings.Contains(messages[0], want) {
					t.Errorf("the message on the issue %q does not say %q", messages[0], want)
				}
			}
		})
	}
}

func TestAnUnheardPodNoticeAlertsOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		notice  record.Notice
		heard   bool
		noTopic bool
		written int
	}{
		{name: "workspace-kept", written: 1, notice: record.Notice{Kind: record.WorkspaceKeptNotice,
			Role: claim.RoleArchitect, Reason: "The daemon kept the pod because its disk holds unpushed work."}},
		{name: "workspace-taken", written: 1, notice: record.Notice{Kind: record.WorkspaceTakenNotice,
			Role: claim.RoleArchitect, Reason: "The replacement took a disk that may hold unpushed work."}},
		{name: "workspace-no-reader", written: 1, notice: record.Notice{Kind: record.WorkspaceNoReaderNotice,
			Role: claim.RoleArchitect, Reason: "No path of the pod can read its workspace."}},
		{name: "update-stalled", written: 1, notice: record.Notice{Kind: record.UpdateStalledNotice,
			Reason: "The architect's suspension holds the pod's update round.",
			Update: &record.UpdateStalled{Round: "round-a", Pod: "pod-a", Reasons: "image changed",
				Waiting: []record.UpdateWaiting{{Claim: "legion-legion-1-architect", Role: claim.RoleArchitect, State: "suspended"}}}}},
		{name: "pod-wait-held", written: 1, notice: record.Notice{Kind: record.PodWaitHeldNotice,
			Role: claim.RoleImplementer, Reason: "The implementer waits on replacement of the issue's pod."}},
		{name: "no-alert-topic", written: 1, noTopic: true, notice: record.Notice{Kind: record.WorkspaceKeptNotice,
			Role: claim.RoleArchitect, Reason: "The daemon kept the pod because its disk holds unpushed work."}},
		{name: "non-pod-notice", notice: record.Notice{Kind: "phase-finished",
			Role: claim.RoleImplementer, Reason: "The implementer finished its step."}},
		{name: "architect-delivery", heard: true, notice: record.Notice{Kind: record.WorkspaceKeptNotice,
			Role: claim.RoleArchitect, Reason: "The daemon kept the pod because its disk holds unpushed work."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const issue = "LEGION-1"
			ctx := context.Background()
			now := time.Now().UTC().Truncate(time.Microsecond)
			clock := func() time.Time { return now }
			var logged bytes.Buffer
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaimOn(t, sup, issue, supervise.StateWorking, "ses_arch")
			registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
			publisher := &outboxPublisher{}
			publisher.holds(string(mustClaimToken(t, issue, claim.RoleArchitect)), "ses_arch")
			publisher.holds(legionController, "ses_controller")
			if !tc.heard {
				publisher.err = notify.ErrRefusedByHolder{Holder: "ses_arch"}
			}
			dispatch := &postingDispatch{}
			runner := &outbox{log: slog.New(slog.NewJSONHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION",
				records: records, dispatch: dispatch, notices: publisher, supervisor: sup, project: "legion",
				now: clock, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: clock}
			topic := &pubsubStandin{}
			if tc.noTopic {
				route, err := alertline.NewRoute(ctx, runner.log, "LEGION", "")
				if err != nil {
					t.Fatalf("make the alert route without a topic: %v", err)
				}
				runner.alerts = route
			} else {
				runner.alerts = alertRouteTo(t, &logged, topic)
			}
			drain := func() {
				t.Helper()
				if err := runner.RunOnce(ctx); err != nil {
					t.Fatalf("run the outbox: %v", err)
				}
			}

			enqueueOutbox(t, pool, records, mustOutboxRow(t, issue, tc.notice, now))
			original := noticeRowID(t, pool)
			drain()
			messages := podNoticeMessages(t, pool, issue)
			if len(messages) != tc.written || (tc.written == 1 && !strings.Contains(messages[0], tc.notice.Reason)) {
				t.Fatalf("messages queued on %s = %q, want %d with the notice's reason", issue, messages, tc.written)
			}
			architect := architectTopic(t, issue)
			if topics := publisher.topics(); len(topics) != 1 || topics[0] != architect {
				t.Fatalf("notice publishes = %v, want one attempt to %s", topics, architect)
			}
			drain()
			if n := dispatch.postsTo(issue); n != tc.written {
				t.Fatalf("Dispatch posts on %s = %d, want %d before replay", issue, n, tc.written)
			}
			_, firstAlerts := topic.state()
			firstLines := alertLines(t, &logged)

			if tc.written == 1 {
				// The copy has its own row ID but keeps the original notice's delivery key.
				copy := tc.notice
				copy.ResendOf, copy.Resends = original, 1
				enqueueOutbox(t, pool, records, mustOutboxRow(t, issue, copy, now))
				drain()
				drain()
			}
			if n := dispatch.postsTo(issue); n != tc.written {
				t.Fatalf("Dispatch posts on %s = %d, want %d after replay", issue, n, tc.written)
			}
			for _, published := range publisher.topics() {
				if published != architect {
					t.Fatalf("published to %s, want the architect to be the only role addressed", published)
				}
			}
			if left := outboxRows(t, pool); left != 0 {
				t.Fatalf("%d outbox rows remain after draining the notice and its effects\n%s", left, logged.String())
			}
			attempts, alerts := topic.state()
			wantTopic := tc.written
			if tc.noTopic {
				wantTopic = 0
			}
			if len(firstAlerts) != wantTopic || len(alerts) != wantTopic || attempts != wantTopic {
				t.Errorf("deployment topic took %d alerts before replay and %d in total (%d attempts), want %d", len(firstAlerts), len(alerts), attempts, wantTopic)
			}
			if len(alerts) == 1 && wantTopic == 1 &&
				(!strings.Contains(alerts[0]["summary"], issue) || !strings.Contains(alerts[0]["instructions"], tc.notice.Reason)) {
				t.Errorf("deployment alert = %v, want the issue and the notice's reason", alerts[0])
			}
			if tc.noTopic || tc.written == 0 {
				lines := alertLines(t, &logged)
				if len(firstLines) != tc.written || len(lines) != tc.written {
					t.Fatalf("logged %d alert lines before replay and %d in total, want %d", len(firstLines), len(lines), tc.written)
				}
				if tc.noTopic {
					text, _ := lines[0]["text"].(string)
					if lines[0]["issue"] != issue || !strings.Contains(text, tc.notice.Reason) {
						t.Errorf("logged alert = %v, want the issue and the notice's reason", lines[0])
					}
				}
			}
		})
	}
}
