package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestTheControllerCannotResumeAStoppedLegionRoot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		operator bool
		stopped  bool
		taken    bool
	}{
		{name: "the controller's todo of a root a person stopped", stopped: true},
		{name: "control: the operator's todo of a root a person stopped", operator: true, stopped: true, taken: true},
		{name: "control: the controller's todo of a root that runs", taken: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, _, statuses := statusHarness(t)
			if tc.stopped {
				parked := h.request(http.MethodPost, "/legion/v1/issues/status", IssueStatusRequest{
					GrantID: controllerGrant(t, h).GrantID, Issue: statusRoot, Status: "backlog", ExpectedSequence: 3,
				}, nil)
				if parked.Code != http.StatusOK {
					t.Fatalf("operator backlog of %s = %d %s, want 200", statusRoot, parked.Code, parked.Body)
				}
				if got := recordedChild(t, h, statusRoot); got.StoppedBy != statusRoot {
					t.Fatalf("%s is stopped by %q after the operator's backlog, want itself", statusRoot, got.StoppedBy)
				}
			}
			grant := controllerGrant(t, h).GrantID
			if !tc.operator {
				registration := h.registeredController(h.mintedSecret(), "ses_controller")
				recorder := h.controllerSessionGrant("ses_controller", registration.Secret)
				var minted GrantResponse
				decodeInto(t, recorder, &minted)
				grant = minted.GrantID
			}
			writes := len(statuses.writes)
			recorder := h.request(http.MethodPost, "/legion/v1/issues/status", IssueStatusRequest{
				GrantID: grant, Issue: statusRoot, Status: "todo", ExpectedSequence: statuses.issues[statusRoot].LastSeq,
			}, nil)
			if tc.taken {
				if recorder.Code != http.StatusOK || len(statuses.writes) != writes+1 {
					t.Fatalf("set_status todo = %d %s with writes %#v, want 200 and one write", recorder.Code, recorder.Body, statuses.writes)
				}
				return
			}
			refused(t, recorder, http.StatusConflict, "ROOT_STOPPED")
			if len(statuses.writes) != writes {
				t.Fatalf("the refused set_status wrote %#v in Dispatch, want nothing", statuses.writes[writes:])
			}
		})
	}
}

func TestTheControllerCannotResumeAVerifyingRootItParked(t *testing.T) {
	t.Parallel()
	h, handlers, statuses := statusHarness(t)
	merger := newLiveClaim(t, h, statusRoot, claim.RoleMerger)
	mergedWithItsMergerAtWork(t, h, handlers, merger.token)
	shown := statuses.issues[statusRoot]
	shown.Status = "testing"
	statuses.issues[statusRoot] = shown
	controller := h.registeredController(h.mintedSecret(), "ses_controller")
	set := func(status string, seq int64) *httptest.ResponseRecorder {
		t.Helper()
		var grant GrantResponse
		decodeInto(t, h.controllerSessionGrant("ses_controller", controller.Secret), &grant)
		return h.request(http.MethodPost, "/legion/v1/issues/status", IssueStatusRequest{GrantID: grant.GrantID,
			Issue: statusRoot, Status: status, ExpectedSequence: seq}, nil)
	}
	parked := set("backlog", shown.LastSeq)
	if got := recordedChild(t, h, statusRoot); parked.Code != http.StatusOK || got.Status != "backlog" || got.Phase != phase.Verifying {
		t.Fatalf("controller backlog = %d %s, root at %s/%s; want 200 and verifying/backlog", parked.Code, parked.Body, got.Phase, got.Status)
	}
	writes := len(statuses.writes)
	resumed := set("todo", statuses.issues[statusRoot].LastSeq)
	refused(t, resumed, http.StatusConflict, "ROOT_STOPPED")
	if got := recordedChild(t, h, statusRoot); len(statuses.writes) != writes || got.Status != "backlog" || got.StoppedBy != statusRoot {
		t.Fatalf("controller todo left the root at %s, stopped by %q, after %d writes; want backlog, stopped by %s and no new writes",
			got.Status, got.StoppedBy, len(statuses.writes), statusRoot)
	}
}

func TestAnArchitectsRerunOfAChildAStopLeftWritesNothing(t *testing.T) {
	t.Parallel()
	h, handlers, statuses := statusHarness(t)
	architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
	ownersBacklog(t, h, handlers, statuses, architect, statusChild)
	if _, err := h.store.Pool().Exec(context.Background(), `update issues set stopped_by = $2 where key = $1`, statusChild, "LEGION-207"); err != nil {
		t.Fatalf("record the stop that holds %s: %v", statusChild, err)
	}
	rerun := map[string]any{"grantId": architect.grant(t), "issue": statusChild}
	refused(t, h.request(http.MethodPost, "/legion/v1/children/rerun", rerun, nil), http.StatusConflict, "CHILD_STOPPED")
	if len(statuses.writes) != 0 {
		t.Fatalf("the refused rerun wrote %#v in Dispatch, want nothing", statuses.writes)
	}
	if _, err := h.store.Pool().Exec(context.Background(), `update issues set stopped_by = '' where key = $1`, statusChild); err != nil {
		t.Fatalf("clear the stop that holds %s: %v", statusChild, err)
	}
	rerun["grantId"] = architect.grant(t)
	if recorder := h.request(http.MethodPost, "/legion/v1/children/rerun", rerun, nil); recorder.Code != http.StatusOK || len(statuses.writes) != 1 {
		t.Fatalf("control: the rerun of %s that no stop holds = %d %s with writes %#v, want 200 and one write", statusChild, recorder.Code, recorder.Body, statuses.writes)
	}
}
