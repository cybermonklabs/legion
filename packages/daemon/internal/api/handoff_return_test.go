package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

// returnToNeedsFail is the refusal of a returnTo on what names it, as returnToRefusal writes it.
func returnToNeedsFail(what string) string {
	return what + " cannot name a return step. Send it again without returnTo. Nothing was recorded."
}

// completionKeys is the key of each completion of key the intake processed, in order.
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

// A tester can name a return step without a verdict. A different return step carries a distinct
// completion key, so correcting a refused choice can reach the workflow.
func TestATesterNamesTheStepItReturnsToIfChecksFail(t *testing.T) {
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	seedIssueAt(t, h, "LEGION-208", phase.Testing)
	tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
	written := tester.writeHandoff("test", 1)
	report := func(returnTo *int) *httptest.ResponseRecorder {
		t.Helper()
		return h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests finished",
			Commit: headSHA, HandoffID: written, HandoffVersion: 1, ReturnTo: returnTo})
	}
	needsFail := returnToNeedsFail("this completion of phase testing of LEGION-208")

	for _, place := range []int{0, -1} {
		want := fmt.Sprintf("returnTo is %d, and it names a step of the task by its place, 1 for its first; nothing was recorded", place)
		if message := refused(t, report(new(place)), http.StatusBadRequest, "INVALID_RETURN_TO"); message != want {
			t.Fatalf("a completion naming returnTo %d was refused with %q, want %q", place, message, want)
		}
	}
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	if message := refused(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Commit: "c0ffee", ReturnTo: new(1)}),
		http.StatusBadRequest, "RETURN_TO_NEEDS_FAIL"); message != needsFail {
		t.Fatalf("the implementer's completion naming returnTo was refused with %q, want %q", message, needsFail)
	}
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("facts after the refusals = %#v, want none", got)
	}

	completion(t, report(new(1)))
	completion(t, report(new(2)))
	completion(t, report(nil))
	var named []int
	for _, fact := range facts.recorded() {
		completed, ok := fact.(intake.HandoffComplete)
		if !ok {
			t.Fatalf("the fact recorded is %T, want a completion", fact)
		}
		named = append(named, completed.ReturnTo)
	}
	if want := []int{1, 2, 0}; !reflect.DeepEqual(named, want) {
		t.Fatalf("the completions' ReturnTo = %v, want %v", named, want)
	}
	// The seed stands the issue on the default plan, whose one task its completion's key names
	// (recordtest.SeedAt, answerCompletion).
	today := "handoff:LEGION-208:1:1:1:tester:testing:" + plan.DefaultTask + ":0:" + written + ":"
	if got, want := completionKeys(t, h, "LEGION-208"), []string{today, today + ":1", today + ":2"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the completion keys = %q, want %q", got, want)
	}
}

// A tester whose plugin is below the testing completion contract still sends a verdict, which the
// route takes and ignores, and it may name a step to return to whatever that verdict is: pass,
// fail or none. Each completion is recorded with its step and no verdict, under a key whose verdict
// segment stays empty.
func TestATesterOnTheContractBeforeNamesAReturnStepWhateverItsVerdict(t *testing.T) {
	for _, verdict := range []string{"pass", "fail", ""} {
		name := verdict
		if name == "" {
			name = "none"
		}
		t.Run("verdict "+name, func(t *testing.T) {
			h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
			seedIssueAt(t, h, "LEGION-208", phase.Testing)
			tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
			written := tester.writeHandoff("test", 1)
			grant := tester.grant(t)
			h.makeStale(t, tester.token, tester.session, tester.secret, entryNumber(testingCompletionContract)-1)

			completion(t, h.complete(HandoffCompleteRequest{GrantID: grant, Summary: "tests finished", Verdict: verdict,
				Commit: headSHA, HandoffID: written, HandoffVersion: 1, ReturnTo: new(1)}))
			if fact := lastCompletion(t, facts); fact.ReturnTo != 1 || fact.Verdict != "" {
				t.Fatalf("the completion = %+v, want it naming step 1 and no verdict", fact)
			}
			want := []string{"handoff:LEGION-208:1:1:1:tester:testing:" + plan.DefaultTask + ":0:" + written + "::1"}
			if got := completionKeys(t, h, "LEGION-208"); !reflect.DeepEqual(got, want) {
				t.Fatalf("the completion keys = %q, want %q", got, want)
			}
		})
	}
}

// A production check's report is no step, so it names no step to return to: a report naming
// returnTo is refused, whatever its verdict, and nothing is recorded. Control: the same report
// without it is taken.
func TestACheckReportNamesNoStepToReturnTo(t *testing.T) {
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
