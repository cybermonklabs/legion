package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func completeCheck(h *harness, req HandoffCompleteRequest, opened time.Time) *httptest.ResponseRecorder {
	return h.request(http.MethodPost, "/legion/v1/handoff/complete", struct {
		HandoffCompleteRequest
		CheckOpenedAt time.Time `json:"checkOpenedAt"`
	}{req, opened}, nil)
}

func TestALookOfADoneIssueIsReportedByNamingItsCheck(t *testing.T) {
	t.Parallel()
	testNamedLook(t, phase.Done)
}

func TestALookOfAnIssueThatIsNotDoneIsReportedByNamingItsCheck(t *testing.T) {
	t.Parallel()
	testNamedLook(t, phase.Implementing)
}

func testNamedLook(t *testing.T, at phase.Phase) {
	t.Helper()
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	seedIssueAt(t, h, "LEGION-208", at)
	seedCheck(t, h, "LEGION-208", claim.RoleTester, false, false)
	c := newCheckLookClaim(t, h, "LEGION-208", claim.RoleTester, 2)
	completion(t, completeCheck(h, HandoffCompleteRequest{GrantID: c.grant(t), Summary: "still checking", Verdict: "pending", WakeAt: &checkWakeAt, LookID: checkLookID}, checkOpenedAt))
	got := lastCheckReport(t, facts)
	if got.Look != 2 || got.Verdict != "pending" || !got.WakeAt.Equal(checkWakeAt) {
		t.Fatalf("report = %+v, want look 2 pending until %s", got, checkWakeAt)
	}
}

func TestADoneIssuesLookReportThatNamesNoCheckIsRefused(t *testing.T) {
	t.Parallel()
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	seedIssueAt(t, h, "LEGION-208", phase.Done)
	seedCheck(t, h, "LEGION-208", claim.RoleTester, false, false)
	c := newCheckLookClaim(t, h, "LEGION-208", claim.RoleTester, 2)
	message := refused(t, h.complete(HandoffCompleteRequest{GrantID: c.grant(t), Summary: "production passes", Verdict: "pass"}), http.StatusConflict, "CHECK_LOOK_NOT_SERVED")
	namesTheRuleAndNoLookID(t, h, "LEGION-208", message)
	assertNoNamedFact(t, h, facts)
}

func TestAVerifyingIssuesUnnamedLookReportAsksForItsCheckOpening(t *testing.T) {
	t.Parallel()
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	const key = "LEGION-208"
	seedIssueAt(t, h, key, phase.Verifying)
	seedCheck(t, h, key, claim.RoleTester, false, false)
	c := newCheckLookClaim(t, h, key, claim.RoleTester, 2)
	message := refused(t, h.complete(HandoffCompleteRequest{GrantID: c.grant(t), Summary: "production passes", Verdict: "pass",
		Commit: headSHA, Report: c.report("test", 1)}),
		http.StatusConflict, "CHECK_LOOK_NOT_SERVED")
	if !strings.Contains(message, "serves a look of "+key+"'s production check") ||
		!strings.Contains(message, "checkOpenedAt") || strings.Contains(message, "no phase of it is open") {
		t.Fatalf("refusal = %q, want it to say the claim serves a look and ask for checkOpenedAt", message)
	}
	assertNoNamedFact(t, h, facts)
}

func assertNoNamedFact(t *testing.T, h *harness, facts *factRecorder) {
	t.Helper()
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("facts = %#v, want none", got)
	}
	if got := checkEvents(t, h, "LEGION-208"); got != 0 {
		t.Fatalf("check events = %d, want none", got)
	}
}

func TestOneClaimsStepAndLookAreEachTheCallThatSaysSo(t *testing.T) {
	t.Parallel()
	for _, order := range []string{"step queued during look", "unconfirmed look"} {
		t.Run(order, func(t *testing.T) {
			h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
			seedIssueAt(t, h, "LEGION-208", phase.Testing)
			seedEntry(t, h, "LEGION-208", claim.RoleTester, 1)
			seedCheck(t, h, "LEGION-208", claim.RoleTester, false, false)
			c := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
			takeTask(t, h, c.token, "outbox:testing-1", "test it", 1, 1)
			m, _ := h.supervisor.Machine(c.token)
			look := func() {
				completion(t, completeCheck(h, HandoffCompleteRequest{GrantID: c.grant(t), Summary: "still checking", Verdict: "pending", WakeAt: &checkWakeAt, LookID: checkLookID}, checkOpenedAt))
				if got := lastCheckReport(t, facts); got.Look != 2 || got.Verdict != "pending" {
					t.Fatalf("report = %+v, want look 2 pending", got)
				}
			}
			switch order {
			case "step queued during look":
				c.worksLook(t, 2, checkOpenedAt)
				if err := m.Handle(t.Context(), supervise.RequestDeliver{Claim: c.token, ID: "outbox:testing-2", Task: "test again", Generation: 1, Phase: phase.Testing, Entry: 2}); err != nil {
					t.Fatal(err)
				}
				if p := m.Claim().Pending; p == nil || p.Phase != phase.Testing {
					t.Fatalf("pending = %+v, want testing", p)
				}
				look()
			case "unconfirmed look":
				if err := m.Handle(t.Context(), supervise.StreamTurnEnd{Claim: c.token}); err != nil {
					t.Fatal(err)
				}
				id := "outbox:look:2"
				if err := m.Handle(t.Context(), supervise.RequestDeliver{Claim: c.token, ID: id, Task: "check production", Generation: 1, CheckLook: supervise.CheckLook{Look: 2, OpenedAt: checkOpenedAt}, LookID: checkLookID}); err != nil {
					t.Fatal(err)
				}
				if err := m.Handle(t.Context(), supervise.PromptAcked{Claim: c.token, Generation: m.Claim().Generation, DeliveryID: id}); err != nil {
					t.Fatal(err)
				}
				if served := m.Claim().ServingCheck(); served.Look != 0 {
					t.Fatalf("the claim serves look %+v, want none: no turn confirmed the look's task", served)
				}
				look()
			}
		})
	}
}

func TestAReportNamingNoOpenCheckOfThatTimeIsRefused(t *testing.T) {
	t.Parallel()
	for _, which := range []string{"replaced", "wrong time", "closed", "absent", "step without a check"} {
		t.Run(which, func(t *testing.T) {
			h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
			closesAfterGrant := which == "closed" || which == "absent"
			at := phase.Done
			switch {
			case closesAfterGrant:
				at = phase.Admitted
			case which == "step without a check":
				at = phase.Testing
			}
			seedIssueAt(t, h, "LEGION-208", at)
			if which == "replaced" || which == "wrong time" || which == "closed" {
				seedCheck(t, h, "LEGION-208", claim.RoleTester, which == "closed", false)
			}
			c := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
			opened := checkOpenedAt
			if which == "replaced" {
				opened = opened.Add(-24 * time.Hour)
			}
			if which == "wrong time" {
				opened = opened.Add(time.Second)
			}
			if which == "step without a check" {
				seedEntry(t, h, "LEGION-208", claim.RoleTester, 1)
				takeTask(t, h, c.token, "outbox:testing-1", "test it", 1, 1)
			} else {
				c.worksLook(t, 2, opened)
			}
			grant := c.grant(t)
			if closesAfterGrant {
				seedIssueAt(t, h, "LEGION-208", phase.Done)
			}
			message := refused(t, completeCheck(h, HandoffCompleteRequest{GrantID: grant, Summary: "passes", Verdict: "pass", LookID: checkLookID}, opened), http.StatusConflict, "CHECK_NOT_OPEN")
			if which == "replaced" || which == "wrong time" {
				for _, detail := range []string{"production check is open", "look 2", intake.LookIDRule} {
					if !strings.Contains(message, detail) {
						t.Fatalf("refusal = %q, want the open check, its current look and the rule %q", message, detail)
					}
				}
				if strings.Contains(message, "read_record") || strings.Contains(message, checkLookID) {
					t.Fatalf("refusal = %q, want no read_record and no look id", message)
				}
			} else if strings.Contains(message, "production check is open") {
				t.Fatalf("refusal = %q, but no check is open", message)
			}
			assertNoNamedFact(t, h, facts)
		})
	}
}

func TestANamedCheckReportRefusesPhaseOnlyFields(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		req  HandoffCompleteRequest
	}{
		{"commit", HandoffCompleteRequest{Commit: headSHA}},
		{"report", HandoffCompleteRequest{Report: `{"note":"production passes"}`}},
		{"all phase fields", HandoffCompleteRequest{Commit: headSHA, Report: `{"note":"production passes"}`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
			seedIssueAt(t, h, "LEGION-208", phase.Done)
			seedCheck(t, h, "LEGION-208", claim.RoleTester, false, false)
			c := newCheckLookClaim(t, h, "LEGION-208", claim.RoleTester, 2)
			tc.req.GrantID, tc.req.Summary, tc.req.Verdict, tc.req.LookID = c.grant(t), "production passes", "pass", checkLookID
			refused(t, completeCheck(h, tc.req, checkOpenedAt), http.StatusBadRequest, "CHECK_PHASE_FIELDS_UNEXPECTED")
			assertNoNamedFact(t, h, facts)
		})
	}
}

func TestAReportNamingAnotherRolesCheckIsRefused(t *testing.T) {
	t.Parallel()
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	seedIssueAt(t, h, "LEGION-208", phase.Admitted)
	c := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
	grant := c.grant(t)
	seedIssueAt(t, h, "LEGION-208", phase.Done)
	seedCheck(t, h, "LEGION-208", claim.RoleImplementer, false, false)
	c.worksLook(t, 2, checkOpenedAt)
	refused(t, completeCheck(h, HandoffCompleteRequest{GrantID: grant, Summary: "passes", Verdict: "pass", LookID: checkLookID}, checkOpenedAt), http.StatusConflict, "CHECK_ROLE_MISMATCH")
	assertNoNamedFact(t, h, facts)
}
