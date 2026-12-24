package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func fixtureEscalationBoard(t *testing.T, issue func(string) (record.Issue, int)) dispatch.Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		key, ok := strings.CutPrefix(req.URL.Path, "/api/v2/issues/")
		if req.Method != http.MethodGet || !ok {
			t.Errorf("unexpected Dispatch request %s %s", req.Method, req.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		key, holders := strings.CutSuffix(key, "/role-holder-session-set")
		row, status := issue(key)
		if status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if holders {
			_ = json.NewEncoder(w).Encode(map[string]any{"issue": key, "holders": []dispatch.RoleHolder{{
				Role: "architect", Claim: "legion-legion-" + strings.ToLower(key) + "-architect", Session: "ses-" + key,
			}}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"key": key, "project": row.Project, "status": row.Status, "parent": row.Parent})
	}))
	t.Cleanup(server.Close)
	return dispatch.New(server.URL, dispatch.BearerTransport("fixture-token", nil))
}

func TestAnOldMarkedEscalationReachesImmediateParentOnce(t *testing.T) {
	t.Parallel()
	for _, order := range []string{"queued first", "report first"} {
		t.Run(order, func(t *testing.T) {
			now := time.Now().UTC().Truncate(time.Microsecond)
			runner, listener := routedOutbox(t, &bytes.Buffer{}, func() time.Time { return now.Add(time.Second) })
			installFaultCopyArchitect(t, runner)
			const parent, child = "LEGION-2", "LEGION-3"
			parentKey := parent
			runner.dispatch = fixtureEscalationBoard(t, func(key string) (record.Issue, int) {
				row := record.Issue{Key: key, Project: "LEGION", Status: "in_progress"}
				if key == child {
					row.Parent = &parentKey
				}
				return row, http.StatusOK
			})
			const words = "Decide whether the runner may use the artifact store"
			copy := record.ControllerNotice{Kind: "held", Phase: phase.Testing, Reason: "escalated", Escalation: words}
			id := enqueueFaultCopy(t, runner, child, copy, now.Add(-time.Minute), now)
			key := retainFaultCopy(t, runner, id, child, copy, now.Add(-time.Minute), now)
			w := workflowRuntime{pool: runner.pool, dispatch: runner.dispatch, dispatchProject: runner.dispatchProject}
			h := controllerNoticeDeadLetters{project: runner.dispatchProject, log: runner.log, records: runner.records}
			report := func(event string) {
				t.Helper()
				letter, err := w.prepareControllerNoticeDeadLetter(t.Context(), intake.ControllerNoticeDeadLetter{Key: key})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := intake.ApplyFact(t.Context(), runner.pool, "envoy-controller-report", event, letter, h); err != nil {
					t.Fatal(err)
				}
			}
			if order == "report first" {
				report("first")
			}
			drainFaultCopies(t, runner)
			report("replay")
			drainFaultCopies(t, runner)
			got := requireFaultCopyPublish(t, listener, architectTopic(t, parent), "parent-escalation on "+child)
			if got.Claim != mustClaimToken(t, parent, claim.RoleArchitect) || !strings.Contains(got.Reason, words) || outboxRows(t, runner.pool) != 0 {
				t.Fatalf("delivery = %+v; want the parent and the original wording, with no rows left", got)
			}
		})
	}
}

func TestAnOldEscalationDistinguishesAbsentFromUnreadParent(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusOK, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var log bytes.Buffer
			now := time.Now().UTC().Truncate(time.Microsecond)
			runner, listener := routedOutbox(t, &log, func() time.Time { return now.Add(time.Second) })
			runner.dispatch = fixtureEscalationBoard(t, func(key string) (record.Issue, int) {
				return record.Issue{Key: key, Project: "LEGION", Status: "in_progress"}, status
			})
			id := enqueueFaultCopy(t, runner, "LEGION-1", record.ControllerNotice{Kind: record.ArchitectEscalationNotice,
				Role: claim.RoleArchitect, Reason: "Decide whether to stop the build"}, now.Add(-time.Minute), now)
			if err := runner.RunOnce(t.Context()); err != nil {
				t.Fatal(err)
			}
			wantRows := 0
			if status != http.StatusOK {
				wantRows = 1
				var lastError string
				if err := runner.pool.QueryRow(t.Context(), "select last_error from outbox where id = $1", id).Scan(&lastError); err != nil || !strings.Contains(lastError, "read the parent") {
					t.Fatalf("unread original row %d: last_error %q, %v", id, lastError, err)
				}
			}
			if got := outboxRows(t, runner.pool); got != wantRows || len(listener.attemptedTopics()) != 0 {
				t.Fatalf("%d rows, want %d; attempted delivery on %v, want none", got, wantRows, listener.attemptedTopics())
			}
			if logged := strings.Contains(log.String(), "finished without an eligible immediate parent"); logged != (status == http.StatusOK) {
				t.Fatalf("terminal parent log = %t for Dispatch status %d: %s", logged, status, log.String())
			}
		})
	}
}

func TestAnOldEscalationWithATargetReceiptQueuesNoSecondAction(t *testing.T) {
	t.Parallel()
	for _, target := range []string{"parent", "person"} {
		t.Run(target, func(t *testing.T) {
			now := time.Now().UTC().Truncate(time.Microsecond)
			runner, listener := routedOutbox(t, &bytes.Buffer{}, func() time.Time { return now.Add(time.Second) })
			copy := record.ControllerNotice{Kind: record.ArchitectEscalationNotice, Role: claim.RoleArchitect, Reason: "A decision is needed"}
			at := now.Add(-time.Minute)
			id := enqueueFaultCopy(t, runner, "LEGION-2", copy, at, now)
			if err := store.Transact(t.Context(), runner.pool, func(ctx context.Context, tx pgx.Tx) error {
				_, err := runner.records.MarkProcessed(ctx, tx, "routed-escalation:"+target, record.OutboxPublishKey(id, at))
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if err := runner.RunOnce(t.Context()); err != nil {
				t.Fatal(err)
			}
			if got := outboxRows(t, runner.pool); got != 0 || len(listener.attemptedTopics()) != 0 {
				t.Fatalf("the old copy for %s left %d rows or attempted delivery on %v", target, got, listener.attemptedTopics())
			}
		})
	}
}

func TestAnOldEscalationReportWithoutATimeDoesNotRoute(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Truncate(time.Microsecond)
	runner, _ := routedOutbox(t, &bytes.Buffer{}, func() time.Time { return now })
	const id int64 = 57
	key := record.OutboxKey(id)
	notice, err := json.Marshal(markedNotice{
		Notice: record.Notice{Kind: record.ArchitectEscalationNotice, Role: claim.RoleArchitect, Reason: "A decision is needed"},
		Origin: "daemon", Class: "escalation", Key: key,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RetainControllerNotice(t.Context(), runner.pool, runner.dispatchProject, id, "LEGION-2", notice, now); err != nil {
		t.Fatal(err)
	}
	w := workflowRuntime{pool: runner.pool, dispatchProject: runner.dispatchProject}
	letter, err := w.prepareControllerNoticeDeadLetter(t.Context(), intake.ControllerNoticeDeadLetter{Key: key})
	if err != nil {
		t.Fatalf("the id-only report attempted to read custody: %v", err)
	}
	h := controllerNoticeDeadLetters{project: runner.dispatchProject, log: runner.log, records: runner.records}
	if _, err := intake.ApplyFact(t.Context(), runner.pool, "envoy-controller-report", "old-report", letter, h); err != nil {
		t.Fatal(err)
	}
	if left := outboxRows(t, runner.pool); left != 0 {
		t.Fatalf("the id-only report queued %d rows; want no replacement action", left)
	}
}
