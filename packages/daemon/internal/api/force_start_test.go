package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/signals"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const apiForceTarget, apiForceOther, apiForceHolder, apiForceRoot = "LEGION-950", "LEGION-949", "LEGION-948", "LEGION-940"

type apiForceDispatch struct {
	dispatch.Client
	request dispatch.ForceStartRequest
	err     error
	reads   int
}

func (d *apiForceDispatch) ForceStartRequest(context.Context, string, string) (dispatch.ForceStartRequestState, error) {
	d.reads++
	return dispatch.ForceStartRequestState{Request: d.request}, d.err
}
func (*apiForceDispatch) PutForceStartState(context.Context, dispatch.ForceStartResult) error {
	panic("unexpected dispatch.Client.PutForceStartState in apiForceDispatch; the route only queues publication")
}
func (d *apiForceDispatch) EventsAfter(context.Context, string, int64) ([]json.RawMessage, error) {
	return nil, d.err
}

// This installs the real mirror/engine/admission chain, not newHarness's bare
// API, using the harness's own isolated store. No rank-drain helper runs a
// project promotion behind the target-only operation.
func newForceStartHarness(t *testing.T, child bool) (*harness, *apiForceDispatch, *admit.Admission) {
	t.Helper()
	h := newHarness(t)
	records := record.NewStore()
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	engine := workflow.New(records, workflow.Config{Project: testDispatchProject, Steps: config.DesignGateRootIssues.Steps()}, quiet, workflowtest.Core)
	admission := admit.New(records, engine, 1, testDispatchProject, quiet)
	admission.UseForceStart(true)
	admission.UseSignals(func(context.Context, pgx.Tx, time.Time) (signals.Snapshot, bool, error) {
		return signals.Snapshot{Readings: map[string]signals.Reading{signals.Kills: {Value: signals.Value{Recorded: true, Value: 2}, Limit: new(2.0)}}}, true, nil
	})
	for _, key := range []string{apiForceHolder, apiForceOther, apiForceTarget} {
		at, status, rank := phase.Admitted, "todo", "Z"
		if key == apiForceHolder {
			at, status, rank = phase.Implementing, "in_progress", "A"
		}
		if key == apiForceOther {
			rank = "B"
		}
		row := record.Issue{Key: key, Project: testDispatchProject, Tree: key, Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Title: key,
			Generation: 1, Phase: at, Status: status, DispatchStatus: status, Rank: rank, Priority: record.P2, HandedOver: true, LastDispatchSeq: 2}
		if child && key == apiForceTarget {
			row.Tree = apiForceRoot
			row.Parent = new(apiForceRoot)
			row.HandedOver = false
		}
		h.recordIssue(row)
	}
	if child {
		h.recordIssue(record.Issue{Key: apiForceRoot, Project: testDispatchProject, Tree: apiForceRoot, Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Title: apiForceRoot,
			Generation: 1, Phase: phase.Accepting, Status: "needs_review", DispatchStatus: "needs_review", HandedOver: true, Priority: record.P2})
		h.openTree(t, testDispatchProject, apiForceRoot)
	}
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if child {
			if err := records.PutGate(ctx, tx, record.DesignGate{Issue: apiForceRoot, ArtifactID: "force-gate", LatestVersion: 1, ApprovedVersion: new(1)}); err != nil {
				return err
			}
		}
		return records.PutSlot(ctx, tx, record.Slot{Issue: apiForceHolder, Index: 0, AdmittedAt: time.Now().UTC()})
	}); err != nil {
		t.Fatal(err)
	}
	labels := []string{"legion"}
	if child {
		labels = nil
	}
	now := time.Now().UTC()
	d := &apiForceDispatch{request: dispatch.ForceStartRequest{RequestID: uuid.NewString(), Issue: apiForceTarget, Project: testDispatchProject, LastSeq: 3, Labels: labels,
		Actor: dispatch.ForceStartActor{Kind: "user", ID: "owner@example.test", Proven: true}, CredentialKind: "cookie", Scopes: []string{"force-start"}, CreatedAt: now, Deadline: now.Add(time.Minute)}}
	h.handler = NewServer("127.0.0.1", 8437, Options{Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, DispatchProject: testDispatchProject,
		Controller: h.store, Pool: h.store.Pool(), Record: records, Dispatch: d, Handlers: admit.Handlers(records, testDispatchProject, engine, admission), Log: quiet}).Handler
	return h, d, admission
}

func apiForceIssue(t *testing.T, h *harness, key string) record.Issue {
	t.Helper()
	got, err := store.ReadOnly(t.Context(), h.store.Pool(), "read force test issue", func(ctx context.Context, tx pgx.Tx) (*record.Issue, error) {
		return record.NewStore().Issue(ctx, tx, key)
	})
	if err != nil || got == nil {
		t.Fatalf("read %s: %+v %v", key, got, err)
	}
	return *got
}
func apiForceResult(t *testing.T, h *harness, id string) dispatch.ForceStartResult {
	t.Helper()
	response := h.request(http.MethodPost, "/legion/v1/issues/"+apiForceTarget+"/force-start", ForceStartRequest{RequestID: id}, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("Force start route = %d: %s", response.Code, response.Body)
	}
	var result dispatch.ForceStartResult
	decodeInto(t, response, &result)
	return result
}
func apiForceNoStart(t *testing.T, h *harness, before record.Issue) {
	t.Helper()
	after := apiForceIssue(t, h, before.Key)
	var slots, starts int
	if err := h.store.Pool().QueryRow(t.Context(), `select (select count(*) from slots where issue = $1), (select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start')`, before.Key).Scan(&slots, &starts); err != nil {
		t.Fatal(err)
	}
	if after.RunPermit != nil || after.Phase != before.Phase || after.Status != before.Status || slots != 0 || starts != 0 {
		t.Fatalf("refusal left start effects: %+v slots=%d starts=%d", after, slots, starts)
	}
}

func TestForceStartStartsAnEligibleRunOutsideCapacity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, kind, session string
		act                 *dispatch.ForceStartAct
	}{
		{name: "cookie", kind: "cookie"},
		{name: "personal", kind: "personal_token", act: &dispatch.ForceStartAct{TokenID: "personal", TokenName: "explicit"}},
		{name: "broker", kind: "broker_token", session: "proven", act: &dispatch.ForceStartAct{Session: "proven", SessionProven: true}},
		{name: "asserted", kind: "personal_token", act: &dispatch.ForceStartAct{Session: "unproven", TokenID: "personal", TokenName: "explicit"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, d, _ := newForceStartHarness(t, false)
			d.request.CredentialKind, d.request.Actor.Act = tc.kind, tc.act
			before, other := apiForceIssue(t, h, apiForceTarget), apiForceIssue(t, h, apiForceOther)
			got := apiForceResult(t, h, d.request.RequestID)
			if got.State != "started" || got.RequestID != d.request.RequestID || got.Generation == nil || *got.Generation != 1 {
				t.Fatalf("started answer = %+v", got)
			}
			after := apiForceIssue(t, h, apiForceTarget)
			if after.RunPermit == nil || after.RunPermit.Source != record.RunPermitForce || after.RunPermit.Owner != d.request.Actor.ID || after.RunPermit.Session != tc.session {
				t.Fatalf("permit attribution = %+v", after.RunPermit)
			}
			started, err := store.ReadOnly(t.Context(), h.store.Pool(), "read initial work", func(ctx context.Context, tx pgx.Tx) (bool, error) {
				return record.NewStore().InitialStartQueued(ctx, tx, apiForceTarget, 1)
			})
			if err != nil || !started {
				t.Fatalf("real initial task/entry = %t, %v", started, err)
			}
			var holders int
			if err := h.store.Pool().QueryRow(t.Context(), `select count(*) from slots`).Scan(&holders); err != nil {
				t.Fatal(err)
			}
			if holders != 2 {
				t.Fatalf("run count = %d, want full cap one plus one force run", holders)
			}
			if after.Rank != before.Rank || after.Priority != before.Priority || !reflect.DeepEqual(after.Resolved, before.Resolved) || !reflect.DeepEqual(apiForceIssue(t, h, apiForceOther), other) {
				t.Fatal("Force start changed rank/preference or another issue")
			}
		})
	}
}

func TestForceStartRefusesAndNamesAPrerequisite(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, code string
		child      bool
		change     func(*testing.T, *harness, *admit.Admission)
	}{
		{name: "paused project", code: "PROJECT_PAUSED", change: func(t *testing.T, h *harness, _ *admit.Admission) {
			svc, err := pause.New(pause.Options{Store: h.store, Records: record.NewStore(), Project: testDispatchProject,
				Config: pauseCapable(), Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := svc.Pause(t.Context(), store.PauseActor{Kind: store.PauseByOperator}, "test pause"); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "closed gate", code: "DESIGN_GATE", child: true, change: func(t *testing.T, h *harness, _ *admit.Admission) {
			if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				return record.NewStore().PutGate(ctx, tx, record.DesignGate{Issue: apiForceRoot, ArtifactID: "force-gate", LatestVersion: 2})
			}); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "unfinished dependency", code: "DISPATCH_BLOCKER", change: func(t *testing.T, h *harness, _ *admit.Admission) {
			if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				return record.NewStore().PutDispatchIssue(ctx, tx, record.DispatchReading{Key: apiForceTarget, Project: testDispatchProject, Seq: 4, Status: record.Carry("todo"), Blockers: record.Carry([]string{"LEGION-999"})})
			}); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "outside workflow", code: "OUTSIDE_WORKFLOW", change: func(t *testing.T, h *harness, _ *admit.Admission) {
			i := apiForceIssue(t, h, apiForceTarget)
			i.Status = "backlog"
			h.recordIssue(i)
		}},
		{name: "intake hold", code: "INTAKE_HELD", child: true, change: func(_ *testing.T, _ *harness, a *admit.Admission) { a.HoldForCatchUp(apiForceRoot) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, d, a := newForceStartHarness(t, tc.child)
			tc.change(t, h, a)
			before := apiForceIssue(t, h, apiForceTarget)
			got := apiForceResult(t, h, d.request.RequestID)
			if got.State != "refused" || !strings.Contains(got.Code, tc.code) || got.Message == "" {
				t.Fatalf("named prerequisite = %+v; want %s", got, tc.code)
			}
			apiForceNoStart(t, h, before)
		})
	}
	t.Run("already started", func(t *testing.T) {
		h, d, _ := newForceStartHarness(t, false)
		if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			_, err := record.NewStore().GrantRunPermit(ctx, tx, apiForceTarget, record.RunPermit{Generation: 1, GrantedAt: time.Now().UTC(), Source: record.RunPermitAdmission})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		got := apiForceResult(t, h, d.request.RequestID)
		if got.State != "refused" || got.Code != "FORCE_START_ALREADY_STARTED" {
			t.Fatalf("already-started refusal = %+v", got)
		}
		if permit := apiForceIssue(t, h, apiForceTarget).RunPermit; permit == nil || permit.Source != record.RunPermitAdmission {
			t.Fatal("Force start replaced an existing grant")
		}
	})
}

func TestForceStartRouteRejectsAssertedAuthorityAndReplaysWithoutDispatch(t *testing.T) {
	t.Parallel()
	h, d, _ := newForceStartHarness(t, false)
	path := "/legion/v1/issues/" + apiForceTarget + "/force-start"
	for _, field := range []string{"force", "owner", "session", "scopes", "grantId", "actor"} {
		response := h.request(http.MethodPost, path, map[string]any{"request_id": d.request.RequestID, field: "asserted"}, nil)
		if response.Code != http.StatusBadRequest {
			t.Fatalf("asserted %s = %d, want 400: %s", field, response.Code, response.Body)
		}
	}
	first := apiForceResult(t, h, d.request.RequestID)
	reads := d.reads
	d.err = errors.New("Dispatch is unreachable")
	changed := apiForceIssue(t, h, apiForceTarget)
	changed.Generation++
	h.recordIssue(changed)
	second := apiForceResult(t, h, d.request.RequestID)
	if !reflect.DeepEqual(first, second) || d.reads != reads {
		t.Fatalf("route replay changed or depended on Dispatch: first=%+v second=%+v reads=%d/%d", first, second, reads, d.reads)
	}
}

func TestForceStartRouteRejectsMissingAndForeignRequests(t *testing.T) {
	t.Parallel()
	for _, missing := range []bool{true, false} {
		t.Run(map[bool]string{true: "missing", false: "foreign"}[missing], func(t *testing.T) {
			h, d, _ := newForceStartHarness(t, false)
			before := apiForceIssue(t, h, apiForceTarget)
			if missing {
				d.err = &dispatch.Error{Status: 404, Code: "FORCE_START_REQUEST_NOT_FOUND"}
			} else {
				d.request.Project = "OTHER"
			}
			response := h.request(http.MethodPost, "/legion/v1/issues/"+apiForceTarget+"/force-start", ForceStartRequest{RequestID: d.request.RequestID}, nil)
			if response.Code == http.StatusOK {
				t.Fatalf("fabricated request answered success: %s", response.Body)
			}
			apiForceNoStart(t, h, before)
		})
	}
}
