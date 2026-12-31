package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

func returnToNeedsFail(what string) string {
	return what + " names returnTo, and only the completion of a step that failed, with the verdict fail, names the step its task returns to: send it again without returnTo; nothing was recorded"
}

func completionKeys(t *testing.T, h *harness, key string) []string {
	t.Helper()
	rows, err := h.store.Pool().Query(context.Background(), "select event_id from processed_events where event_id like $1 order by event_id", "handoff:"+key+":%")
	if err != nil {
		t.Fatalf("read the completion keys of %s: %v", key, err)
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("read a completion key of %s: %v", key, err)
		}
		keys = append(keys, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the completion keys of %s: %v", key, err)
	}
	return keys
}

func TestACheckReportNamesNoStepToReturnTo(t *testing.T) {
	t.Parallel()
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	seedIssueAt(t, h, "LEGION-208", phase.Done)
	seedCheck(t, h, "LEGION-208", claim.RoleTester, false, false)
	tester := newCheckLookClaim(t, h, "LEGION-208", claim.RoleTester, 2)
	want := returnToNeedsFail("this report on look 2 of LEGION-208's production check")
	for _, verdict := range []string{"pass", "fail"} {
		if message := refused(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "looked", Verdict: verdict, ReturnTo: new(1), CheckOpenedAt: &checkOpenedAt, LookID: checkLookID}),
			http.StatusBadRequest, "RETURN_TO_NEEDS_FAIL"); message != want {
			t.Fatalf("a %s report naming returnTo was refused with %q, want %q", verdict, message, want)
		}
	}
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("facts after the refusals = %#v, want none", got)
	}
	completion(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "looked", Verdict: "pass", CheckOpenedAt: &checkOpenedAt, LookID: checkLookID}))
	if got := facts.recorded(); len(got) != 1 {
		t.Fatalf("facts after the report without returnTo = %#v, want one", got)
	}
}
