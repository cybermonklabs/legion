package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestEachAlertKindIsAFault(t *testing.T) {
	for _, kind := range []record.NoticeKind{"claim-write-refused", "session-store-fault", "worker-stalled", "stall-stopped"} {
		for _, withTopic := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/topic=%t", kind, withTopic), func(t *testing.T) {
				t.Parallel()
				ctx := t.Context()
				now := time.Now()
				var logged bytes.Buffer
				runner, listener := routedOutbox(t, &logged, func() time.Time { return now })
				const issue = "LEGION-208"
				notice := record.ControllerNotice{Kind: kind, Role: claim.RoleArchitect, Phase: phase.Implementing, Reason: "Recover the failed architect claim."}
				enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, issue, notice, now))
				id := noticeRowID(t, runner.pool)
				topic := &pubsubStandin{refusing: true}
				if withTopic {
					runner.alerts = alertRouteTo(t, &logged, topic)
				} else {
					var err error
					runner.alerts, err = alertline.NewRoute(ctx, runner.log, "LEGION", "")
					if err != nil {
						t.Fatal(err)
					}
				}
				if err := runner.RunOnce(ctx); err != nil {
					t.Fatal(err)
				}
				assertAlertFault(t, runner, issue, id, notice)
				if withTopic {
					if alerts := alertRows(t, runner, id); alerts != 1 {
						t.Fatalf("the refused publish left %d alert rows, want 1 for retry", alerts)
					}
					topic.mu.Lock()
					topic.refusing = false
					topic.mu.Unlock()
					now = now.Add(2 * time.Minute)
					if err := runner.RunOnce(ctx); err != nil {
						t.Fatal(err)
					}
					attempts, messages := topic.state()
					if attempts != 2 || len(messages) != 1 || !strings.Contains(messages[0]["instructions"], `"phase":"implementing"`) {
						t.Fatalf("%d publishes, %v accepted; want one retry delivering the original evidence", attempts, messages)
					}
					assertAlertFault(t, runner, issue, id, notice)
				}
				if alerts := alertRows(t, runner, id); alerts != 0 {
					t.Fatalf("the alert still has %d rows after settlement", alerts)
				}
				if !withTopic {
					if err := runner.RunOnce(ctx); err != nil {
						t.Fatal(err)
					}
				}
				const operatorTopic = "notifications.role.legion-legion-operator"
				if topics := listener.attemptedTopics(); len(topics) != 1 || topics[0] != operatorTopic {
					t.Fatalf("alert notified Envoy topics %v, want only %s and no controller copy", topics, operatorTopic)
				}
				publishes := listener.publishes()
				if len(publishes) != 1 || publishes[0].Payload == nil {
					t.Fatalf("operator fault has no stored evidence: %+v", publishes)
				}
				var delivered struct {
					Issue, Kind string
					Evidence    record.ControllerNotice
				}
				if err := json.Unmarshal([]byte(*publishes[0].Payload), &delivered); err != nil ||
					delivered.Issue != issue || delivered.Kind != string(kind) || delivered.Evidence.Reason != notice.Reason {
					t.Fatalf("operator fault = %+v (%v), want %s on %s with the original reason", delivered, err, kind, issue)
				}
				wantPosts := 1
				if kind == "session-store-fault" {
					wantPosts = 0
				}
				if posts := matchingFaultIssuePosts(t, runner, issue, notice.Reason); posts != wantPosts {
					t.Fatalf("found %d issue messages, want %d", posts, wantPosts)
				}
			})
		}
	}
}

func TestAnAlertCannotPublishBeforeItsFaultCommits(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	var logged bytes.Buffer
	runner, _ := routedOutbox(t, &logged, time.Now)
	const issue = "LEGION-208"
	notice := record.ControllerNotice{Kind: record.StallStoppedNotice, Role: claim.RoleArchitect, Reason: "The stall watch cannot recover the tool call."}
	row := mustOutboxRow(t, issue, notice, time.Now())
	enqueueOutbox(t, runner.pool, runner.records, row)
	id := noticeRowID(t, runner.pool)
	row.ID, row.LeaseToken = id, "expired-lease"
	topic := &pubsubStandin{}
	runner.alerts = alertRouteToHandler(t, &logged, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var committed bool
		err := runner.pool.QueryRow(req.Context(), `select exists(select 1 from operator_faults where notice_row = $1)`, id).Scan(&committed)
		if err != nil || !committed {
			t.Errorf("fault visible from the alert topic before publish: %t (%v), want committed", committed, err)
		}
		topic.ServeHTTP(w, req)
	}))
	if err := runner.execute(ctx, row); err != nil {
		t.Fatalf("executing an alert under a stale lease: %v", err)
	}
	var faults int
	err := runner.pool.QueryRow(ctx, `select count(*) from operator_faults`).Scan(&faults)
	if attempts, _ := topic.state(); err != nil || faults != 0 || attempts != 0 {
		t.Fatalf("the stale lease recorded %d faults (%v) and sent %d alerts, want neither", faults, err, attempts)
	}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if attempts, messages := topic.state(); attempts != 1 || len(messages) != 1 {
		t.Fatalf("the topic saw %d publishes and accepted %d, want 1 of each", attempts, len(messages))
	}
}

func TestACoreObligationAlertIsNoFault(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	var logged bytes.Buffer
	runner, _ := routedOutbox(t, &logged, time.Now)
	topic := &pubsubStandin{}
	runner.alerts = alertRouteTo(t, &logged, topic)
	notice := record.ControllerNotice{Kind: record.CoreObligationAlertNotice, Reason: "The obligation is still open.",
		Obligation: &record.ObligationRef{Kind: "step", Subject: "LEGION-208/default/2/implementer/1", Episode: 1}}
	enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, "LEGION-208", notice, time.Now()))
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if attempts, messages := topic.state(); attempts != 1 || len(messages) != 1 || outboxRows(t, runner.pool) != 0 {
		t.Fatalf("core alert: %d publishes, %d accepted, %d rows left; want 1, 1, 0", attempts, len(messages), outboxRows(t, runner.pool))
	}
	var faults int
	if err := runner.pool.QueryRow(ctx, `select count(*) from operator_faults`).Scan(&faults); err != nil || faults != 0 {
		t.Fatalf("core alert left %d faults (%v), want 0", faults, err)
	}
}

func TestPodWaitsOfIdleReleaseAreFaults(t *testing.T) {
	for _, tc := range []struct {
		name, kind, why string
		decline         string
	}{
		{name: "disabled", kind: "idle-release-disabled", why: "idle_minutes: 0"},
		{name: "unpushed work", kind: "idle-release-declined", why: "no branch or tag on origin holds", decline: "work"},
		{name: "check failed", kind: "idle-release-declined", why: "The last workspace check failed.", decline: "unread"},
		{name: "no reader", kind: "idle-release-declined", why: "The workspace has no reader.", decline: "no-reader"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			const pod = "pod-1"
			runner, sup, _, issue := podWaitRunner(t, map[claim.Role]string{"checker": pod})
			runner.idleReleases = tc.decline != ""
			now := time.Now().UTC()
			checked := now.Add(-time.Minute).Truncate(time.Microsecond)
			if tc.decline != "" {
				var decline store.IdleReleaseDecline
				switch tc.decline {
				case "work":
					work := runtime.WorkspaceWork{Head: strings.Repeat("a", 40), Count: 1}
					decline = declineOf(claim.RoleArchitect, pod, checked, work, nil)
				case "unread":
					decline = declineOf(claim.RoleArchitect, pod, checked, runtime.WorkspaceWork{}, errors.New("the workspace read failed"))
				case "no-reader":
					var err error
					decline, err = noReaderDecline(issue.Key, claim.RoleArchitect, store.PodReleaseUpdateRound, checked, noReaderRead(issue.Key, pod), store.DeclinedWork{})
					if err != nil {
						t.Fatal(err)
					}
				}
				if _, err := sup.store.DeclinePodReplacement(ctx, runner.project, issue.Key, decline); err != nil {
					t.Fatalf("seed the pod decline: %v", err)
				}
			}
			row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: "checker", Task: "Check it.", Generation: issue.Generation}, now)
			enqueueOutbox(t, runner.pool, runner.records, row)
			if err := runner.pool.QueryRow(ctx, `select id from outbox where kind = 'supervise' and issue = $1`, issue.Key).Scan(&row.ID); err != nil {
				t.Fatal(err)
			}
			row.CreatedAt = rowCreatedAt(t, runner.pool, row.ID)
			for range 2 {
				if err := runner.execute(ctx, row); !errors.Is(err, runtime.ErrAwaitsPodUpdate) {
					t.Fatalf("start returned %v, want a wait for its pod", err)
				}
			}
			podWaitFaults(t, runner, issue.Key)
			var evidence record.ControllerNotice
			var linked *int64
			var faults int
			err := runner.pool.QueryRow(ctx, `select evidence, notice_row, count(*) over ()
				from operator_faults where issue = $1 and kind = $2`, issue.Key, tc.kind).Scan(&evidence, &linked, &faults)
			if err != nil || linked != nil || faults != 1 {
				t.Fatalf("pod wait fault after retry: count=%d notice_row=%v err=%v; want one fault without a controller copy", faults, linked, err)
			}
			if evidence.Kind != record.PodWaitHeldNotice || evidence.Role != "checker" || !strings.Contains(evidence.Reason, pod) || !strings.Contains(evidence.Reason, tc.why) {
				t.Fatalf("retained pod wait evidence = %+v, want role, pod and %q", evidence, tc.why)
			}
			if tc.decline != "" && !strings.Contains(evidence.Reason, checked.Format(time.RFC3339Nano)) {
				t.Fatalf("fault evidence does not identify the workspace decline: %q", evidence.Reason)
			}
			if got := matchingFaultIssuePosts(t, runner, issue.Key, evidence.Reason); got != 1 {
				t.Fatalf("pod wait queued %d issue messages, want 1", got)
			}
		})
	}
}

func TestAStartRecordsAnotherFaultWhenItBeginsWaitingAgain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	lacks := map[claim.Role]string{"checker": "pod-first"}
	runner, _, _, issue := podWaitRunner(t, lacks)
	now := time.Now().UTC()
	runner.now = func() time.Time { return now }
	row := datedOutboxRow(t, issue.Key, record.SuperviseRequest{
		Op: "start", Tree: issue.Tree, Role: "checker", Task: "Check it.", Generation: issue.Generation,
	}, now.Add(-time.Minute))
	enqueueOutbox(t, runner.pool, runner.records, row)
	if err := runner.pool.QueryRow(ctx, `select id from outbox where issue = $1 and kind = 'supervise'`, issue.Key).Scan(&row.ID); err != nil {
		t.Fatal(err)
	}
	if err := runner.runRow(ctx, row); err != nil {
		t.Fatal(err)
	}
	if got := podWaitFaults(t, runner, issue.Key); len(got) != 1 || !strings.Contains(got[0], "pod-first") {
		t.Fatalf("initial wait faults = %q, want one for the first pod", got)
	}
	now = now.Add(time.Hour)
	if err := store.Transact(ctx, runner.pool, func(ctx context.Context, tx pgx.Tx) error {
		leased, ok, err := runner.records.ClaimRow(ctx, tx, row.ID, now, time.Minute)
		if err != nil || !ok {
			return fmt.Errorf("claim the retry row: leased=%t: %v", ok, err)
		}
		return runner.records.RetryOutbox(ctx, tx, row.ID, leased.LeaseToken, now, "temporary start failure unrelated to a pod wait", nil)
	}); err != nil {
		t.Fatal(err)
	}
	lacks["checker"] = "pod-second"
	for range 2 {
		now = now.Add(time.Hour)
		if err := runner.runRow(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	if got := podWaitFaults(t, runner, issue.Key); len(got) != 2 || !strings.Contains(got[1], "pod-second") {
		t.Fatalf("renewed wait faults = %q, want one for each pod", got)
	}
}

func assertAlertFault(t *testing.T, runner *outbox, issue string, id int64, want record.ControllerNotice) {
	t.Helper()
	var raw []byte
	var count int
	if err := runner.pool.QueryRow(t.Context(), `select evidence, count(*) over () from operator_faults
		where issue = $1 and kind = $2 and notice_row = $3`, issue, string(want.Kind), id).Scan(&raw, &count); err != nil || count != 1 {
		t.Fatalf("alert %s has %d faults (%v), want one linked to row %d", want.Kind, count, err, id)
	}
	var got record.ControllerNotice
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Kind != want.Kind || got.Role != want.Role || got.Reason != want.Reason || got.Phase != want.Phase {
		t.Fatalf("fault evidence = %+v, want the original alert %+v", got, want)
	}
}

func alertRows(t *testing.T, runner *outbox, id int64) int {
	t.Helper()
	var count int
	if err := runner.pool.QueryRow(t.Context(), `select count(*) from outbox where id = $1`, id).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func matchingFaultIssuePosts(t *testing.T, runner *outbox, issue, reason string) int {
	t.Helper()
	var count int
	if err := runner.pool.QueryRow(t.Context(), `select count(*) from outbox where kind = $1 and issue = $2 and payload->>'body' = $3`,
		string(record.OutboxKindDispatchMessage), issue, reason).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}
