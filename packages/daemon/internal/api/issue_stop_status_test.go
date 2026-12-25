package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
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
				h.recordIssue(record.Issue{Key: statusRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: statusRoot,
					Project: testDispatchProject, Title: statusRoot, Phase: phase.Done, Generation: 1, Status: "backlog", DispatchStatus: "backlog",
					Rank: "A", HandedOver: true, LastDispatchSeq: 3})
				shown := statuses.issues[statusRoot]
				shown.Status = "backlog"
				statuses.issues[statusRoot] = shown
			}
			grant := controllerGrant(t, h).GrantID
			if !tc.operator {
				registration := h.registeredController(h.mintedSecret(), "ses_controller")
				recorder := h.controllerSessionGrant("ses_controller", registration.Secret)
				var minted GrantResponse
				decodeInto(t, recorder, &minted)
				grant = minted.GrantID
			}
			recorder := h.request(http.MethodPost, "/legion/v1/issues/status", IssueStatusRequest{GrantID: grant, Issue: statusRoot, Status: "todo", ExpectedSequence: 3}, nil)
			if tc.taken {
				if recorder.Code != http.StatusOK || len(statuses.writes) != 1 {
					t.Fatalf("set_status todo = %d %s with writes %#v, want 200 and one write", recorder.Code, recorder.Body, statuses.writes)
				}
				return
			}
			refused(t, recorder, http.StatusConflict, "ROOT_STOPPED")
			if len(statuses.writes) != 0 {
				t.Fatalf("the refused set_status wrote %#v in Dispatch, want nothing", statuses.writes)
			}
		})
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
