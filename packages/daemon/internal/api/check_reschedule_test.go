package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

func TestRescheduleProductionCheck(t *testing.T) {
	t.Parallel()
	const (
		key             = "LEGION-209"
		task            = "merged-task"
		controllerRoute = "/legion/v1/checks/reschedule"
		operatorRoute   = "/legion/v1/operator/checks/reschedule"
	)
	opened := time.Date(2026, 12, 7, 15, 7, 25, 851290000, time.UTC)
	bound := opened.Add(21 * 24 * time.Hour)
	want := time.Date(2026, 12, 26, 21, 0, 0, 0, time.UTC)

	for _, withNamedWake := range []bool{false, true} {
		name := "bound-only"
		if withNamedWake {
			name = "replace-named-wake"
		}
		t.Run(name, func(t *testing.T) {
			now := time.Date(2026, 12, 25, 21, 20, 0, 0, time.UTC)
			const attempt = "0888d1f0-7f77-4cd5-aad7-b6fcc04f1a10"
			board := &taskRegistrationDispatch{statusRecorder: &statusRecorder{}, snapshot: dispatch.WorkflowSnapshot{
				Issue: key, Project: testDispatchProject, Revision: 47,
				Tasks: []dispatch.WorkflowTaskSlot{{ID: task, Key: task, Role: "implementer", Attempt: attempt, ClosedAt: &opened}},
				Attempts: []dispatch.WorkflowAttempt{{ID: attempt, Task: task, TaskKey: task, TeamIssue: key,
					TeamProject: testDispatchProject, Decision: "pass", Delivered: true, Current: true}},
			}}
			h, engine, _ := newWorkflowHarnessWith(t, workflow.Config{
				Project: testDispatchProject, Repositories: testRepositories,
				Clock: func() time.Time { return now },
			}, func(options *Options) {
				options.DispatchProject, options.Dispatch = testDispatchProject, board
			})
			h.recordIssue(record.Issue{Key: key, Tree: key, Project: testDispatchProject,
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Title: key,
				Phase: phase.Done, Generation: 1, Status: "backlog", DispatchStatus: "backlog"})
			merge := record.PullRequest{Issue: key, Repo: "acme/widgets", Number: 42, Branch: "legion/LEGION-209",
				State: record.PullRequestMerged, MergeSHA: "a1b2c3d4e5f6a7b8c9d0a1b2c3d4e5f6a7b8c9d0", Failing: []string{}}
			old := bound.Add(-time.Hour)
			last := now.Add(-time.Hour)
			check := record.ProductionCheck{
				Issue: key, Project: testDispatchProject, Tree: key, Task: task,
				Repo: merge.Repo, Number: merge.Number, MergeSHA: merge.MergeSHA, Generation: 1, OpenedGeneration: 1,
				Role: claim.RoleTester, OpenedAt: opened, BoundAt: bound, Looks: 21, ResultFloor: 300,
				LastWakeKind: "named", LastWakeDetail: "previous evidence window", LastWakeAt: &last,
			}
			var priorWake record.CheckWakeDue
			recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
				if err := records.PutPullRequest(ctx, tx, merge); err != nil {
					return err
				}
				boundRow, err := record.NewOutboxRow(key, record.CheckBound{OpenedAt: opened}, bound)
				if err != nil {
					return err
				}
				if err := records.Enqueue(ctx, tx, boundRow); err != nil {
					return err
				}
				if withNamedWake {
					check.WakeAt = &old
					priorWake = record.CheckWakeDue{Look: 21, OpenedAt: opened, WakeAt: old, Reason: "previous evidence window"}
					row, err := record.NewOutboxRow(key, priorWake, old)
					if err != nil {
						return err
					}
					if err := records.Enqueue(ctx, tx, row); err != nil {
						return err
					}
				}
				if err := records.PutProductionCheck(ctx, tx, check); err != nil {
					return err
				}
				_, err = tx.Exec(ctx, `update production_checks set owed_closes = '[{"futureEvidence":"kept"}]' where issue = $1`, key)
				return err
			})
			tester := newLiveClaim(t, h, key, claim.RoleTester)
			machine, ok := h.supervisor.Machine(tester.token)
			if !ok {
				t.Fatal("tester has no claim")
			}
			if err := machine.Handle(t.Context(), supervise.StreamTurnEnd{Claim: tester.token}); err != nil {
				t.Fatal(err)
			}
			workerBefore := machine.Claim()
			if workerBefore.State != supervise.StateIdle {
				t.Fatalf("tester state = %s, want idle", workerBefore.State)
			}
			before := recordedCheck(t, h, key)
			taskSnapshot := func() []byte {
				t.Helper()
				standing, err := board.WorkflowSnapshot(t.Context(), key)
				if err != nil || len(standing.Tasks) != 1 || standing.Tasks[0].ClosedAt == nil ||
					len(standing.Attempts) != 1 || !standing.Attempts[0].Delivered {
					t.Fatalf("native task is not closed and delivered: %+v, %v", standing, err)
				}
				raw, err := json.Marshal(standing)
				if err != nil {
					t.Fatal(err)
				}
				return raw
			}
			tasksBefore := taskSnapshot()
			if before.LookOpen || before.Looks != 21 || !before.Open() {
				t.Fatalf("fixture check %+v, want a waiting check after look 21", before)
			}
			outboxBefore := outboxRows(t, h, key)
			eventsBefore := checkEvents(t, h, key)
			snapshot := func() []byte {
				t.Helper()
				var raw []byte
				if err := h.store.Pool().QueryRow(t.Context(), `select jsonb_build_array(to_jsonb(c) - 'wake_at', to_jsonb(i), to_jsonb(p))
					from production_checks c join issues i on i.key = c.issue join pull_requests p on p.issue = i.key
					where i.key = $1`, key).Scan(&raw); err != nil {
					t.Fatal(err)
				}
				return raw
			}
			recordsBefore := snapshot()
			body := map[string]any{"issue": key, "openedAt": opened, "looks": 21, "wakeAt": want}
			request := func(path string, header http.Header, code int) {
				t.Helper()
				res := h.request(http.MethodPost, path, body, header)
				if res.Code != code {
					t.Fatalf("POST %s = %d, want %d; body %s", path, res.Code, code, res.Body)
				}
			}
			assertCheck := func(wake *time.Time) {
				t.Helper()
				after := recordedCheck(t, h, key)
				expected := before
				expected.WakeAt = wake
				if got, want := checkRecordJSON(t, after), checkRecordJSON(t, expected); !bytes.Equal(got, want) {
					t.Fatalf("production check record = %s, want %s", got, want)
				}
				if got := snapshot(); !bytes.Equal(got, recordsBefore) {
					t.Fatalf("the raw check, issue or merge record changed outside wake_at:\nbefore %s\nafter %s", recordsBefore, got)
				}
			}
			workerGrant, controllerGrant := tester.grant(t), h.controllerSession()
			route, header := operatorRoute, bearer
			if !withNamedWake {
				route, header = controllerRoute, nil
				body["grantId"] = controllerGrant
			}
			start := make(chan struct{})
			responses := make(chan *httptest.ResponseRecorder, 2)
			for range 2 {
				go func() {
					<-start
					responses <- h.requestUnsettled(http.MethodPost, route, body, header)
				}()
			}
			close(start)
			for range 2 {
				if res := <-responses; res.Code != http.StatusOK {
					t.Errorf("concurrent POST %s = %d, want 200; body %s", route, res.Code, res.Body)
				}
			}
			assertCheck(&want)
			t.Log("only wakeAt changed in the production check record")

			delete(body, "grantId")
			request(operatorRoute, bearer, http.StatusOK)
			body["grantId"] = controllerGrant
			request(controllerRoute, nil, http.StatusOK)
			body["wakeAt"] = want.Add(-time.Hour)
			body["grantId"] = workerGrant
			request(controllerRoute, nil, http.StatusForbidden)
			delete(body, "grantId")
			request(operatorRoute, nil, http.StatusForbidden)
			t.Log("both routes refused callers without their required authority")
			body["wakeAt"] = want.Add(time.Hour)
			request(operatorRoute, bearer, http.StatusConflict)
			body["wakeAt"] = now
			request(operatorRoute, bearer, http.StatusConflict)
			body["wakeAt"] = want.Add(-time.Hour)
			body["lookId"] = "fabricated"
			request(operatorRoute, bearer, http.StatusBadRequest)
			delete(body, "lookId")
			body["wakeAt"], body["looks"] = want.Add(-time.Hour), 20
			request(operatorRoute, bearer, http.StatusConflict)
			assertCheck(&want)

			var matching int
			if err := h.store.Pool().QueryRow(t.Context(), `select count(*) from outbox where issue=$1 and kind=$2 and next_at=$3`,
				key, record.OutboxKindCheckWake, want).Scan(&matching); err != nil || matching != 1 {
				t.Fatalf("wakes scheduled at %s = %d, want exactly one: %v", want, matching, err)
			}
			outboxAfter := outboxRows(t, h, key)
			delete(outboxAfter, string(record.OutboxKindCheckWake))
			delete(outboxBefore, string(record.OutboxKindCheckWake))
			if !reflect.DeepEqual(outboxAfter, outboxBefore) || !bytes.Equal(taskSnapshot(), tasksBefore) ||
				!reflect.DeepEqual(machine.Claim(), workerBefore) || checkEvents(t, h, key) != eventsBefore {
				t.Fatalf("rescheduling touched non-wake outbox, task, tester, or completion records (outbox before %v, after %v)", outboxBefore, outboxAfter)
			}
			t.Log("duplicate calls left one wake and left the bound row, merged task, idle tester and completion records intact")

			now = want
			if withNamedWake {
				applyEntryFact(t, h, engine, "superseded-wake", intake.CheckWakeOf(key, priorWake))
				assertCheck(&want)
			}
			var payload []byte
			if err := h.store.Pool().QueryRow(t.Context(), `select payload from outbox where issue=$1 and kind=$2 and next_at=$3`,
				key, record.OutboxKindCheckWake, want).Scan(&payload); err != nil {
				t.Fatal(err)
			}
			var queued record.CheckWakeDue
			if err := json.Unmarshal(payload, &queued); err != nil {
				t.Fatal(err)
			}
			applyEntryFact(t, h, engine, "rescheduled-wake", intake.CheckWakeOf(key, queued))
			applyEntryFact(t, h, engine, "rescheduled-wake-second-delivery", intake.CheckWakeOf(key, queued))
			var starts int
			if err := h.store.Pool().QueryRow(t.Context(), `select count(*) from outbox where issue=$1 and kind='supervise'
				and payload->>'op'='start' and payload->>'checkLook'='22'`, key).Scan(&starts); err != nil || starts != 1 {
				t.Fatalf("look 22 start rows after repeat delivery = %d, want exactly one: %v", starts, err)
			}
			if after := recordedCheck(t, h, key); after.Looks != 22 || !after.LookOpen || after.Last {
				t.Fatalf("ordinary wake left check %+v, want ordinary look 22 open", after)
			}
		})
	}
}

func TestRescheduleRefusesQueuedStartHoldRetry(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-209"
	now := time.Date(2026, 12, 25, 21, 20, 0, 0, time.UTC)
	opened := now.Add(-time.Hour)
	heldDue := now.Add(2 * time.Hour)
	h, _, _ := newWorkflowHarness(t, workflow.Config{
		Project: testDispatchProject, Repositories: testRepositories, Clock: func() time.Time { return now },
	})
	h.recordIssue(record.Issue{Key: issue, Tree: issue, Project: testDispatchProject,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Title: issue,
		Phase: phase.Done, Generation: 1, Status: "backlog", DispatchStatus: "backlog"})
	check := record.ProductionCheck{
		Issue: issue, Project: testDispatchProject, Tree: issue, Repo: "acme/widgets", Number: 42,
		MergeSHA: "a1b2c3d4", Generation: 1, OpenedGeneration: 1, Role: claim.RoleTester,
		OpenedAt: opened, BoundAt: now.Add(24 * time.Hour), Looks: 21,
	}
	recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		if err := records.PutProductionCheck(ctx, tx, check); err != nil {
			return err
		}
		row, err := record.NewOutboxRow(issue, record.CheckWakeDue{
			Look: check.Looks, OpenedAt: check.OpenedAt, Reason: "the production check's start hold cleared", RecheckHold: true,
		}, heldDue)
		if err != nil {
			return err
		}
		return records.Enqueue(ctx, tx, row)
	})
	snapshot := func() []byte {
		t.Helper()
		var raw []byte
		err := h.store.Pool().QueryRow(t.Context(), `
			select coalesce(jsonb_agg(to_jsonb(o) order by id), '[]'::jsonb)
			from outbox o where o.issue = $1 and o.kind = 'check_wake'`, issue).Scan(&raw)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	before := snapshot()
	if got := recordedCheck(t, h, issue); got.WakeAt != nil || got.LookOpen || bytes.Equal(before, []byte("[]")) {
		t.Fatalf("fixture has check %+v and wake rows %s, want waiting with a queued hold retry at %s", got, before, heldDue)
	}
	look := check.Looks
	later := now.Add(23 * time.Hour)
	response := h.request(http.MethodPost, OperatorCheckRescheduleRoute, OperatorCheckRescheduleRequest{
		Issue: issue, OpenedAt: opened, Looks: &look, WakeAt: later,
	}, bearer)
	if response.Code != http.StatusConflict {
		t.Errorf("request to replace hold retry due %s with %s = %d %s, want 409", heldDue, later, response.Code, response.Body)
	}
	if after := snapshot(); !bytes.Equal(after, before) {
		t.Errorf("reschedule changed the held retry: before %s, after %s", before, after)
	}
	if after := recordedCheck(t, h, issue); after.WakeAt != nil || after.Looks != look || after.LookOpen {
		t.Fatalf("reschedule left check %+v, want the same waiting look without a named wake", after)
	}
}

func TestRescheduleRefusesParkedVerification(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-209"
	now := time.Date(2026, 12, 26, 15, 0, 0, 0, time.UTC)
	opened := now.Add(-time.Hour)
	h, _, _ := newWorkflowHarness(t, workflow.Config{
		Project: testDispatchProject, Repositories: testRepositories, Clock: func() time.Time { return now },
	})
	h.recordIssue(record.Issue{Key: issue, Tree: issue, Project: testDispatchProject,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Title: issue,
		Phase: phase.Verifying, Generation: 1, Status: "backlog", DispatchStatus: "backlog"})
	recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		standing, err := records.Issue(ctx, tx, issue)
		if err != nil {
			return err
		}
		if standing == nil || !record.VerificationParked(*standing) {
			t.Fatalf("fixture issue is not parked in verification: %+v", standing)
		}
		return records.PutProductionCheck(ctx, tx, record.ProductionCheck{
			Issue: issue, Project: testDispatchProject, Tree: issue, Repo: "acme/widgets", Number: 42,
			MergeSHA: "a1b2c3d4", Generation: 1, OpenedGeneration: 1, Role: claim.RoleTester,
			OpenedAt: opened, BoundAt: now.Add(24 * time.Hour), Looks: 21,
		})
	})
	looks := 21
	response := h.request(http.MethodPost, OperatorCheckRescheduleRoute, OperatorCheckRescheduleRequest{
		Issue: issue, OpenedAt: opened, Looks: &looks, WakeAt: now.Add(time.Hour),
	}, bearer)
	if response.Code != http.StatusConflict || !bytes.Contains(response.Body.Bytes(), []byte("CHECK_WAKE_PARKED")) {
		t.Fatalf("reschedule of parked verification = %d %s, want 409 CHECK_WAKE_PARKED", response.Code, response.Body)
	}
	if check := recordedCheck(t, h, issue); check.WakeAt != nil || check.LookOpen || check.Looks != looks {
		t.Fatalf("the parked check changed after rescheduling: %+v", check)
	}
	if wakes := outboxRows(t, h, issue)[string(record.OutboxKindCheckWake)]; wakes != 0 {
		t.Fatalf("parked check queued %d wake rows", wakes)
	}
}

func checkRecordJSON(t *testing.T, check record.ProductionCheck) []byte {
	t.Helper()
	data, err := json.Marshal(check)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// recordWrite was review_assignment_test.go's helper; that file left with the
// review routes (4a71b4203ec), so the reschedule tests keep their own copy.
func recordWrite(t *testing.T, pool *store.Pool, fn func(ctx context.Context, tx pgx.Tx, records record.Store) error) {
	t.Helper()
	records := record.NewStore()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, tx, records)
	}); err != nil {
		t.Errorf("write the record: %v", err)
	}
}
