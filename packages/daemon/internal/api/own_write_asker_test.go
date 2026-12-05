package api

import (
	"maps"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// askerOf is who asked for a route's own status write of key, as the event of that write names it:
// every status write of the daemon's is a queued status row (decision 5 of dispatch://INFRA-4730),
// and the outbox's status executor puts on the write's event the asker the row's call names
// (intake.StatusRowAsker, intake.OwnWriteFact). It reads the newest status row a call queued for
// key.
func askerOf(t *testing.T, h *harness, key string) intake.DispatchIssue {
	t.Helper()
	rows := statusRows(t, h, key)
	ids := slices.Sorted(maps.Keys(rows))
	for i := len(ids) - 1; i >= 0; i-- {
		if write := rows[ids[i]]; write.Call != "" {
			requester, person := intake.StatusRowAsker(write)
			return intake.DispatchIssue{Key: key, Requester: requester, PersonActor: person}
		}
	}
	t.Fatalf("no status row a call queued for %s: %+v", key, rows)
	return intake.DispatchIssue{}
}

// A route's own status write says who asked for it on the event of the write
// (intake.DispatchIssue.Requester): the controller's set_status is the controller's, the same
// route with the operator's grant (`legion issue status`) is a person's, and rerun_child and
// release_children are an architect's. Only the operator's names the person who asked
// (PersonActor): Dispatch records every such write as the daemon's own.
func TestTheRoutesOwnWriteSaysWhoAsked(t *testing.T) {
	t.Parallel()
	asked := func(t *testing.T, got intake.DispatchIssue, requester claim.Role, person string) {
		t.Helper()
		if got.Requester != requester || got.PersonActor != person {
			t.Fatalf("the own write's fact says Requester %q and PersonActor %q, want %q and %q", got.Requester, got.PersonActor, requester, person)
		}
	}

	t.Run("set_status with a controller session's grant is the controller's", func(t *testing.T) {
		t.Parallel()
		h, _, _ := statusHarness(t)
		registration := h.registeredController(h.mintedSecret(), "ses_controller")
		recorder := h.controllerSessionGrant("ses_controller", registration.Secret)
		if recorder.Code != http.StatusOK {
			t.Fatalf("controller-session grant = %d; body %s", recorder.Code, recorder.Body)
		}
		var grant GrantResponse
		decodeInto(t, recorder, &grant)
		// set_status names the sequence it read the child at, as statusHarness seeds it (4).
		request := IssueStatusRequest{GrantID: grant.GrantID, Issue: statusChild, Status: "backlog", ExpectedSequence: 4}
		if status := h.request(http.MethodPost, "/legion/v1/issues/status", request, nil); status.Code != http.StatusOK {
			t.Fatalf("set_status = %d %s, want 200", status.Code, status.Body)
		}
		asked(t, askerOf(t, h, statusChild), claim.RoleController, "")
	})

	t.Run("set_status with the operator's grant is a person's", func(t *testing.T) {
		t.Parallel()
		h, _, _ := statusHarness(t)
		grant := controllerGrant(t, h)
		request := IssueStatusRequest{GrantID: grant.GrantID, Issue: statusChild, Status: "backlog", ExpectedSequence: 4}
		if status := h.request(http.MethodPost, "/legion/v1/issues/status", request, nil); status.Code != http.StatusOK {
			t.Fatalf("set_status = %d %s, want 200", status.Code, status.Body)
		}
		asked(t, askerOf(t, h, statusChild), record.RequesterPerson, "operator")
	})

	t.Run("rerun_child is an architect's", func(t *testing.T) {
		t.Parallel()
		h, handlers, statuses := statusHarness(t)
		architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
		ownersBacklog(t, h, handlers, statuses, architect, statusChild)
		if recorder := h.request(http.MethodPost, "/legion/v1/children/rerun", map[string]any{"grantId": architect.grant(t), "issue": statusChild}, nil); recorder.Code != http.StatusOK {
			t.Fatalf("rerun = %d %s, want 200", recorder.Code, recorder.Body)
		}
		asked(t, askerOf(t, h, statusChild), claim.RoleArchitect, "")
	})

	t.Run("release_children is an architect's", func(t *testing.T) {
		t.Parallel()
		h, _, statuses := statusHarness(t)
		const released = "LEGION-210"
		root := statusRoot
		statuses.issues[released] = dispatch.Issue{Key: released, ResolvedRepo: "acme/widgets", Title: "a released child", Status: "backlog", Parent: &root, Rank: "C", LastSeq: 2}
		architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
		if recorder := h.request(http.MethodPost, "/legion/v1/waves/release", map[string]any{"grantId": architect.grant(t), "issues": []string{released}}, nil); recorder.Code != http.StatusOK {
			t.Fatalf("wave release = %d %s, want 200", recorder.Code, recorder.Body)
		}
		asked(t, askerOf(t, h, released), claim.RoleArchitect, "")
	})
}
