package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

// SAMI-1: the daemon names no wake of a production check, since it starts no production look. Each
// reschedule, on the controller's route and the operator's, is refused with CHECK_NOT_WAITING and
// changes nothing, whatever wake a release before SAMI-1 left: none, a named wake, a queued start
// hold's recheck, or a parked verification's check.
func TestEachRescheduleOfAProductionCheckIsRefusedAndChangesNothing(t *testing.T) {
	t.Parallel()
	const key = "LEGION-209"
	now := time.Date(2026, 12, 25, 21, 20, 0, 0, time.UTC)
	opened := time.Date(2026, 12, 7, 15, 7, 25, 851290000, time.UTC)
	later := time.Date(2026, 12, 26, 21, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name     string
		at       phase.Phase
		wake     *time.Time
		queued   record.CheckWakeDue
		operator bool
	}{
		{name: "a waiting check with no named wake, on the controller's route", at: phase.Done},
		{name: "a waiting check with a named wake, on the operator's route", at: phase.Done, operator: true,
			wake: new(now.Add(time.Hour)), queued: record.CheckWakeDue{Look: 21, OpenedAt: opened, WakeAt: now.Add(time.Hour), Reason: "previous evidence window"}},
		{name: "a waiting check with a queued start hold's recheck", at: phase.Done, operator: true,
			queued: record.CheckWakeDue{Look: 21, OpenedAt: opened, Reason: "the production check's start hold cleared", RecheckHold: true}},
		{name: "the check of a parked verification", at: phase.Verifying, operator: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, _, _ := newWorkflowHarness(t, workflow.Config{
				Project: testDispatchProject, Repositories: testRepositories, Clock: func() time.Time { return now },
			})
			h.recordIssue(record.Issue{Key: key, Tree: key, Project: testDispatchProject,
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Title: key,
				Phase: tc.at, Generation: 1, Status: "backlog", DispatchStatus: "backlog"})
			check := record.ProductionCheck{
				Issue: key, Project: testDispatchProject, Tree: key, Repo: "acme/widgets", Number: 42,
				MergeSHA: "a1b2c3d4", Generation: 1, OpenedGeneration: 1, Role: claim.RoleTester,
				OpenedAt: opened, BoundAt: opened.Add(336 * time.Hour), Looks: 21, WakeAt: tc.wake,
			}
			recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
				if err := records.PutProductionCheck(ctx, tx, check); err != nil {
					return err
				}
				if tc.queued.Look == 0 {
					return nil
				}
				due := now.Add(2 * time.Hour)
				if !tc.queued.WakeAt.IsZero() {
					due = tc.queued.WakeAt
				}
				row, err := record.NewOutboxRow(key, tc.queued, due)
				if err != nil {
					return err
				}
				return records.Enqueue(ctx, tx, row)
			})
			tester := newLiveClaim(t, h, key, claim.RoleTester)
			machine, ok := h.supervisor.Machine(tester.token)
			if !ok {
				t.Fatal("the tester has no claim")
			}
			if err := machine.Handle(t.Context(), supervise.StreamTurnEnd{Claim: tester.token}); err != nil {
				t.Fatal(err)
			}
			workerBefore := machine.Claim()
			before := recordedCheck(t, h, key)
			if before.LookOpen || before.Looks != 21 || !before.Open() {
				t.Fatalf("premise: the check %+v, want it waiting after look 21", before)
			}
			outboxBefore, eventsBefore := outboxRows(t, h, key), checkEvents(t, h, key)
			wakesBefore := checkWakeRowsJSON(t, h, key)

			looks := 21
			body := OperatorCheckRescheduleRequest{Issue: key, OpenedAt: opened, Looks: &looks, WakeAt: later}
			route, header := OperatorCheckRescheduleRoute, bearer
			var request any = body
			if !tc.operator {
				route, header = checkRescheduleRoute, nil
				request = CheckRescheduleRequest{GrantID: h.controllerSession(), OperatorCheckRescheduleRequest: body}
			}
			if message := refused(t, h.request(http.MethodPost, route, request, header), http.StatusConflict, "CHECK_NOT_WAITING"); !bytes.Contains([]byte(message), []byte("changed nothing")) {
				t.Fatalf("the refusal = %q, want it to say the request changed nothing", message)
			}
			if after := recordedCheck(t, h, key); !bytes.Equal(checkRecordJSON(t, after), checkRecordJSON(t, before)) {
				t.Fatalf("the check after the refused reschedule = %+v, want it as it stood: %+v", after, before)
			}
			if after := checkWakeRowsJSON(t, h, key); !bytes.Equal(after, wakesBefore) {
				t.Fatalf("the check_wake rows after the refused reschedule = %s, want them as they stood: %s", after, wakesBefore)
			}
			if after := outboxRows(t, h, key); len(after) != len(outboxBefore) || checkEvents(t, h, key) != eventsBefore {
				t.Fatalf("the outbox after the refused reschedule = %v, want %v, and no check event", after, outboxBefore)
			}
			for kind, count := range outboxBefore {
				if outboxRows(t, h, key)[kind] != count {
					t.Fatalf("the %s rows after the refused reschedule changed from %d", kind, count)
				}
			}
			if got := machine.Claim(); !reflect.DeepEqual(got, workerBefore) {
				t.Fatalf("the tester after the refused reschedule = %+v, want it as it stood: %+v", got, workerBefore)
			}
		})
	}
}

// Each route still answers a caller without its authority with 403, before it reads any check. The
// open check an earlier release opened keeps the tester's work, so a grant is minted for it.
func TestARescheduleWithoutItsAuthorityIsForbidden(t *testing.T) {
	t.Parallel()
	const key = "LEGION-209"
	now := time.Date(2026, 12, 25, 21, 20, 0, 0, time.UTC)
	opened := now.Add(-time.Hour)
	h, _, _ := newWorkflowHarness(t, workflow.Config{
		Project: testDispatchProject, Repositories: testRepositories, Clock: func() time.Time { return now },
	})
	h.recordIssue(record.Issue{Key: key, Tree: key, Project: testDispatchProject,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Title: key,
		Phase: phase.Done, Generation: 1, Status: "backlog", DispatchStatus: "backlog"})
	recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		return records.PutProductionCheck(ctx, tx, record.ProductionCheck{
			Issue: key, Project: testDispatchProject, Tree: key, Repo: "acme/widgets", Number: 42,
			MergeSHA: "a1b2c3d4", Generation: 1, OpenedGeneration: 1, Role: claim.RoleTester,
			OpenedAt: opened, BoundAt: opened.Add(336 * time.Hour), Looks: 21,
		})
	})
	tester := newLiveClaim(t, h, key, claim.RoleTester)
	looks := 21
	body := OperatorCheckRescheduleRequest{Issue: key, OpenedAt: opened, Looks: &looks, WakeAt: now.Add(time.Hour)}
	if res := h.request(http.MethodPost, checkRescheduleRoute, CheckRescheduleRequest{GrantID: tester.grant(t), OperatorCheckRescheduleRequest: body}, nil); res.Code != http.StatusForbidden {
		t.Fatalf("a worker's reschedule = %d %s, want 403", res.Code, res.Body)
	}
	if res := h.request(http.MethodPost, OperatorCheckRescheduleRoute, body, nil); res.Code != http.StatusForbidden {
		t.Fatalf("a reschedule with no operator token = %d %s, want 403", res.Code, res.Body)
	}
}

func checkWakeRowsJSON(t *testing.T, h *harness, issue string) []byte {
	t.Helper()
	var raw []byte
	if err := h.store.Pool().QueryRow(t.Context(), `
		select coalesce(jsonb_agg(to_jsonb(o) order by id), '[]'::jsonb)
		from outbox o where o.issue = $1 and o.kind = 'check_wake'`, issue).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	return raw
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
