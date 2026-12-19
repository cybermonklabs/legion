package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestR1OwedContactReadOnly(t *testing.T) {
	for _, tc := range []struct {
		name       string
		lease      any
		include    bool
		unreadable bool
		status     int
	}{
		{name: "lease_omitted", status: http.StatusOK},
		{name: "lease_false", lease: false, include: true, status: http.StatusOK},
		{name: "lease_true", lease: true, include: true, status: http.StatusOK},
		{name: "application_refusal", lease: true, include: true, unreadable: true, status: http.StatusInternalServerError},
		{name: "invalid_lease_type", lease: "true", include: true, status: http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			clock := &renewals{}
			h.supervisor.deps.Clock = clock
			seedIssueAt(t, h, "LEGION-208", phase.Implementing)
			worker := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
			at := clock.Now()
			reminder := at.Add(5 * time.Minute)
			activity := h.request(http.MethodPost, "/legion/v1/claims/activity", claim.ActivityRequest{
				ClaimToken: worker.token, SessionID: worker.session, Secret: worker.secret,
				Activity: claim.SessionActivity{
					At: at, BackgroundWork: claim.BackgroundWork{Running: true, Kinds: []string{"async-job"}},
					Phase: claim.PhaseActivity{NextReminderAt: &reminder},
				},
			}, nil)
			if activity.Code != http.StatusNoContent {
				t.Fatalf("record activity = %d; body %s", activity.Code, activity.Body)
			}
			if known, err := h.store.PutClaimStep(h.ctx, worker.token, supervise.StepRecord{
				At: at, TurnStartedAt: at.Add(-time.Minute), Tool: "bash", CallID: "contact-read-call",
				ArgsBytes: 12, ArgsHash: "9f2b7c0d1e3a4b5c", StartedAt: at,
			}); err != nil || !known {
				t.Fatalf("record tool step = %t, %v", known, err)
			}
			machine := h.supervisor.restart(t, worker.token)
			if tc.unreadable {
				serveOwedOver(h, nil, record.NewStore())
			}
			server := httptest.NewServer(h.handler)
			t.Cleanup(server.Close)
			body := map[string]any{
				"claimToken": worker.token, "sessionId": worker.session, "secret": worker.secret,
			}
			if tc.include {
				body["lease"] = tc.lease
			}
			clock.mu.Lock()
			clock.now = at.Add(30 * time.Second)
			clock.mu.Unlock()
			machine.Wait()
			before := r1ContactSnapshot(t, h, worker)

			got := r1Post(server.Client(), h.ctx, server.URL+"/legion/v1/claims/owed", body, "")

			if got.err != nil || got.status != tc.status {
				t.Errorf("owed = %d, %v; want %d; body %s", got.status, got.err, tc.status, got.body)
			}
			if got.err == nil && got.status == http.StatusOK {
				answer := r1Decode[OwedResponse](t, got)
				if !answer.Owes || answer.Work != "the implementing phase of LEGION-208" {
					t.Errorf("owed = %+v, want the implementing phase of LEGION-208", answer)
				}
			}
			after := r1ContactSnapshot(t, h, worker)
			for name, want := range before {
				if after[name] != want {
					t.Errorf("owed changed %s", name)
				}
			}
		})
	}
}

func r1ContactSnapshot(t *testing.T, h *harness, worker liveClaim) map[string]string {
	t.Helper()
	var row string
	if err := h.store.Pool().QueryRow(h.ctx, `select to_jsonb(c)::text from claims c where token = $1`,
		string(worker.token)).Scan(&row); err != nil {
		t.Fatalf("read the durable claim including its activity, ready, tool-step and updated_at fields: %v", err)
	}
	var issue *record.Issue
	if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, err = record.NewStore().Issue(ctx, tx, worker.issue)
		return err
	}); err != nil {
		t.Fatalf("read the workflow record: %v", err)
	}
	if issue == nil {
		t.Fatal("the workflow holds no issue for the contact read")
	}
	return map[string]string{
		"durable claim row": row,
		"machine claim":     asJSON(t, worker.claimNow(t)),
		"stored claim":      asJSON(t, h.stored(worker.token)),
		"workflow record":   asJSON(t, issue),
		"runtime calls":     asJSON(t, h.runtime.Calls()),
		"ready callbacks":   asJSON(t, *h.readied),
	}
}
