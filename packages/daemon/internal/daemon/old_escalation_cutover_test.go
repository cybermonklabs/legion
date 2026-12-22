package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/escalation"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const oldEscalationWords = "Decide whether to allow the runner to reach the artifact store"

func TestAPendingEscalationWithNoTargetReachesTheParent(t *testing.T) {
	t.Parallel()
	var logged bytes.Buffer
	runner, listener := routedOutbox(t, &logged, time.Now)
	const parent = "LEGION-2"
	issue := seedOldEscalationHold(t, runner, "LEGION-1", parent, "LEGION-3")
	enqueueOldHeldEscalation(t, runner, issue.Key)

	drainOldEscalation(t, runner, listener, &logged)
	assertOldParentEscalation(t, listener, parent, issue.Key)
}

func TestAPendingRootEscalationWithNoTargetOpensOneAsk(t *testing.T) {
	t.Parallel()
	var logged bytes.Buffer
	runner, listener := routedOutbox(t, &logged, time.Now)
	root := seedOldEscalationHold(t, runner, "LEGION-1")
	opened := captureOldEscalationAsks(t, runner, root.Key)
	enqueueOldHeldEscalation(t, runner, root.Key)

	drainOldEscalation(t, runner, listener, &logged)
	if got := opened.Load(); got != 1 {
		t.Errorf("opened %d Dispatch asks on %s; want one\n%s", got, root.Key, logged.String())
	}
	if got := listener.attemptedTopics(); len(got) != 0 {
		t.Errorf("root escalation attempted Envoy delivery to %v; want only the Dispatch ask", got)
	}
}

func TestAPendingRoutedEscalationDoesNotSendItsTargetTwice(t *testing.T) {
	t.Parallel()
	for _, target := range []intake.EscalationTarget{intake.EscalationParent, intake.EscalationPerson} {
		t.Run(string(target), func(t *testing.T) {
			var logged bytes.Buffer
			runner, listener := routedOutbox(t, &logged, time.Now)
			const parent = "LEGION-2"
			issue := seedOldEscalationHold(t, runner, "LEGION-1", parent, "LEGION-3")
			opened := captureOldEscalationAsks(t, runner, issue.Key)
			at := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Minute)
			copy := datedOutboxRow(t, issue.Key, record.ControllerNotice{
				Kind: record.ArchitectEscalationNotice, Role: claim.RoleArchitect, Reason: oldEscalationWords,
			}, at)
			if err := store.Transact(t.Context(), runner.pool, func(ctx context.Context, tx pgx.Tx) error {
				// The old producer wrote the target action and its controller copy in one transaction.
				routed, refusal, err := escalation.Route(ctx, tx, runner.records, escalation.Request{
					Issue: &issue, By: mustClaimToken(t, issue.Key, claim.RoleArchitect), To: target,
					Reason: oldEscalationWords, RequestID: escalationRequestID,
				}, at)
				if err != nil || refusal != nil || !routed {
					return fmt.Errorf("record original escalation to %s: routed %t, refusal %v, error %v", target, routed, refusal, err)
				}
				id, err := runner.records.EnqueueID(ctx, tx, copy)
				if err != nil {
					return err
				}
				_, err = runner.records.MarkProcessed(ctx, tx, "routed-escalation:"+string(target), record.OutboxPublishKey(id, at))
				return err
			}); err != nil {
				t.Fatal(err)
			}

			drainOldEscalation(t, runner, listener, &logged)
			if target == intake.EscalationParent {
				assertOldParentEscalation(t, listener, parent, issue.Key)
				if got := opened.Load(); got != 0 {
					t.Errorf("opened %d Dispatch asks; want only the original parent notice", got)
				}
			} else {
				if got := opened.Load(); got != 1 {
					t.Errorf("opened %d Dispatch asks; want only the original ask on %s", got, issue.Key)
				}
				if got := listener.attemptedTopics(); len(got) != 0 {
					t.Errorf("already-routed escalation attempted Envoy delivery to %v; want only the original ask", got)
				}
			}
		})
	}
}

func TestAnOldHeldCopyWithoutAMarkerStillOpensItsAsk(t *testing.T) {
	t.Parallel()
	for _, retained := range []bool{false, true} {
		t.Run(fmt.Sprintf("retained=%t", retained), func(t *testing.T) {
			now := time.Now().UTC().Truncate(time.Microsecond)
			runner, listener := routedOutbox(t, &bytes.Buffer{}, func() time.Time { return now })
			issue := seedOldEscalationHold(t, runner, "LEGION-1")
			const reason = "The architect asks whether to wait for the reviewer"
			copy := record.ControllerNotice{Kind: "held", Role: claim.RoleArchitect, Phase: phase.Implementing, Reason: reason}
			if retained {
				key := retainFaultCopy(t, runner, 330, issue.Key, copy, now.Add(-time.Minute), now)
				applyFaultCopyDeadLetter(t, runner, "old-held-publication", key)
			} else {
				runOldAskControllerCopy(t, runner, issue.Key, copy, now.Add(-time.Minute))
			}
			var ask record.PersonAsk
			err := runner.pool.QueryRow(t.Context(), `select payload from outbox where issue = $1 and kind = 'person_ask'`, issue.Key).Scan(&ask)
			if err != nil || !strings.Contains(ask.Question, reason) || outboxRowsOfKindAnywhere(t, runner.pool, record.OutboxKindPersonAsk) != 1 {
				t.Fatalf("old unmarked hold did not retain one person ask with its reason: %+v, %v", ask, err)
			}
			if got := listener.attemptedTopics(); len(got) != 0 {
				t.Fatalf("old unmarked hold attempted an Envoy delivery: %v", got)
			}
		})
	}
}

func TestAParentEscalationWaitsForItsParentNotAnAncestor(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Truncate(time.Microsecond)
	runner, listener := routedOutbox(t, &bytes.Buffer{}, func() time.Time { return now })
	const parent = "LEGION-2"
	issue := seedOldEscalationHoldWithFailedArchitect(t, runner, parent, "LEGION-1", parent, "LEGION-3")
	listener.answer("", "")
	enqueueOldHeldEscalation(t, runner, issue.Key)
	for range 2 {
		if err := runner.RunOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	want := architectTopic(t, parent)
	if got := listener.attemptedTopics(); !slices.Equal(got, []string{want}) {
		t.Fatalf("the only attempted delivery was %v; want %s, not the working root or controller", got, want)
	}
	if got := outboxRowsOfKindAnywhere(t, runner.pool, record.OutboxKindNotice); got != 1 {
		t.Fatalf("without a parent session the outbox retained %d notices; want one waiting for its parent", got)
	}
	listener.answer("ses-recovered-parent", notify.StateLive)
	now = now.Add(fault.BackoffMost + time.Second)
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertOldParentEscalation(t, listener, parent, issue.Key)
	if got := outboxRows(t, runner.pool); got != 0 {
		t.Fatalf("after delivery the outbox retains %d rows, want none", got)
	}
}

func seedOldEscalationHold(t *testing.T, runner *outbox, rootToIssue ...string) record.Issue {
	t.Helper()
	return seedOldEscalationHoldWithFailedArchitect(t, runner, "", rootToIssue...)
}

func seedOldEscalationHoldWithFailedArchitect(t *testing.T, runner *outbox, failed string, rootToIssue ...string) record.Issue {
	t.Helper()
	root := retroRunningTree()
	root.Tree = rootToIssue[0]
	trees := outboxTreeStore(t, runner.pool, root.Tree)
	runner.supervisor, _ = newOutboxSupervisor(t, "legion", t.TempDir())
	runner.supervisor.store, runner.supervisor.deps.Store = trees, trees
	var issue record.Issue
	for i, key := range rootToIssue {
		issue = root
		issue.Key = key
		if i > 0 {
			issue.Parent = &rootToIssue[i-1]
		}
		if i == len(rootToIssue)-1 {
			issue.Phase = phase.Held
			issue.Hold = &record.Hold{From: phase.Implementing, Reason: record.HoldEscalated}
		}
		putOutboxIssue(t, runner.pool, runner.records, issue)
		state := supervise.StateWorking
		if key == failed {
			state = supervise.StateFailed
		}
		if _, _, err := createPinnedForTest(t, runner.supervisor, t.Context(), supervise.Claim{
			Token: mustClaimToken(t, key, claim.RoleArchitect), Project: "legion", Tree: root.Tree, Issue: key,
			Role: claim.RoleArchitect, State: state, Generation: 1,
			Session: "ses-" + key + "-architect", SessionFile: "/sessions/" + key + "-architect.jsonl",
		}, ""); err != nil {
			t.Fatalf("seed the architect claim on %s: %v", key, err)
		}
	}
	return issue
}

func enqueueOldHeldEscalation(t *testing.T, runner *outbox, issue string) {
	t.Helper()
	// The issue's own held notice has already gone out. Only the controller copy is pending.
	row := datedOutboxRow(t, issue, record.ControllerNotice{
		Kind: "held", Phase: phase.Implementing, Reason: "escalated",
		Escalation: oldEscalationWords, Summary: "task default, step 2",
	}, time.Now().UTC().Add(-time.Minute))
	enqueueOutbox(t, runner.pool, runner.records, row)
}

func drainOldEscalation(t *testing.T, runner *outbox, listener *controllerRoleListener, logged *bytes.Buffer) {
	t.Helper()
	// One pass sees the old row. The next sees any destination row it wrote.
	for range 2 {
		if err := runner.RunOnce(t.Context()); err != nil {
			t.Fatalf("run the outbox: %v", err)
		}
	}
	if got := listener.attemptedTopics(); slices.Contains(got, controllerRoleTopic) {
		t.Fatalf("old escalation attempted controller delivery on %v; want none", got)
	}
	var retained int
	if err := runner.pool.QueryRow(t.Context(), `select count(*) from published_controller_notices`).Scan(&retained); err != nil || retained != 0 {
		t.Fatalf("retained %d controller notices for read-back, error %v; want none", retained, err)
	}
	if got := outboxRows(t, runner.pool); got != 0 {
		t.Fatalf("old escalation left %d outbox rows; want none\n%s", got, logged.String())
	}
}

func assertOldParentEscalation(t *testing.T, listener *controllerRoleListener, parent, issue string) {
	t.Helper()
	published := listener.publishes()
	if topic := architectTopic(t, parent); len(published) != 1 || published[0].Topic != topic || published[0].Payload == nil {
		t.Fatalf("published %+v; want one notice with a payload on %s", published, topic)
	}
	var notice record.Notice
	if err := json.Unmarshal([]byte(*published[0].Payload), &notice); err != nil {
		t.Fatalf("decode parent notice: %v", err)
	}
	if notice.Kind != record.ParentEscalationNotice || notice.Role != claim.RoleArchitect ||
		!strings.Contains(notice.Reason, issue) || !strings.Contains(notice.Reason, oldEscalationWords) {
		t.Fatalf("parent notice = %+v; want the escalation of %s with the architect's reason", notice, issue)
	}
}

func captureOldEscalationAsks(t *testing.T, runner *outbox, issue string) *atomic.Int32 {
	t.Helper()
	var opened atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		opened.Add(1)
		if req.Method != http.MethodPost || req.URL.Path != "/api/v2/issues/"+issue+"/asks" {
			t.Errorf("Dispatch request = %s %s; want POST to the asks on %s", req.Method, req.URL.Path, issue)
		}
		var body struct {
			Question string          `json:"question"`
			AskedOf  json.RawMessage `json:"asked_of"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil || body.AskedOf != nil ||
			!strings.Contains(body.Question, issue) || !strings.Contains(body.Question, oldEscalationWords) {
			t.Errorf("Dispatch ask = %+v, error %v; want the escalation of %s with the architect's reason and no named recipient", body, err, issue)
		}
		key := req.Header.Get(dispatch.IdempotencyKeyHeader)
		if key == "" {
			t.Error("Dispatch ask has no idempotency key")
		}
		w.Header().Set(dispatch.IdempotencyKeyHeader, key)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"3e58cbd3-d03a-4a7e-a02f-a368968e7878"}`))
	}))
	t.Cleanup(server.Close)
	runner.dispatch = dispatch.New(server.URL, dispatch.BearerTransport("fixture-token", nil))
	return &opened
}

func TestAnOldUnreadMergeCopyAsksOnlyForItsStandingRead(t *testing.T) {
	t.Parallel()
	const readRequest = "Run the next change"
	for _, name := range []string{"same read", "later read", "finished read"} {
		t.Run(name, func(t *testing.T) {
			now := time.Now().UTC().Truncate(time.Microsecond)
			runner, listener := routedOutbox(t, &bytes.Buffer{}, func() time.Time { return now })
			child := seedOldEscalationHold(t, runner, "LEGION-1", "LEGION-2")
			read := datedOutboxRow(t, child.Key, record.MergeRead{
				Issue: child.Key, Generation: child.Generation, Requester: record.RequesterPerson, Request: readRequest,
				Progress: record.MergeReadProgress{
					Stage: record.MergeReadStageCandidates, State: record.MergeReadStateUnread, Resolved: child.Repo,
				},
			}, now.Add(time.Hour))
			copy := datedOutboxRow(t, child.Key, record.ControllerNotice{
				Kind: record.MergeUnreadNotice, Reason: "The merge read found no answering pull request.",
			}, now.Add(-time.Minute))
			if name == "same read" {
				enqueueOutbox(t, runner.pool, runner.records, read)
			}
			enqueueOutbox(t, runner.pool, runner.records, copy)
			if name == "later read" {
				enqueueOutbox(t, runner.pool, runner.records, read)
			}
			if err := runner.RunOnce(t.Context()); err != nil {
				t.Fatal(err)
			}
			if got := listener.attemptedTopics(); len(got) != 0 {
				t.Fatalf("old unread copy attempted delivery on %v", got)
			}
			var asks int
			if err := runner.pool.QueryRow(t.Context(), `select count(*) from outbox where kind = 'person_ask'`).Scan(&asks); err != nil {
				t.Fatal(err)
			}
			if name != "same read" {
				if asks != 0 {
					t.Fatalf("the historical copy opened %d asks for a different or finished read", asks)
				}
				return
			}
			var issue, question string
			if err := runner.pool.QueryRow(t.Context(), `select issue, payload->>'question' from outbox where kind = 'person_ask'`).
				Scan(&issue, &question); err != nil || asks != 1 || issue != child.Tree ||
				!strings.Contains(question, child.Key) || !strings.Contains(question, readRequest) {
				t.Fatalf("the original unread copy produced %d asks on %s with question %q, %v; want one on %s about %s", asks, issue, question, err, child.Tree, child.Key)
			}
		})
	}
}
