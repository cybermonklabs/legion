package api

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

const nulText = "a\x00b"

func nulError(place string, at int) string {
	return fmt.Sprintf("%s holds a NUL character (U+0000) at character %d, which the daemon API refuses rather than store it as U+FFFD", place, at)
}

func TestTheBodyDecoderRefusesAStringHoldingANul(t *testing.T) {
	t.Parallel()
	type task struct {
		Text string `json:"text"`
	}
	type body struct {
		Tasks []task `json:"tasks"`
	}
	decode := func(raw string, strict bool) error {
		var into body
		_, err := decodeJSON(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", strings.NewReader(raw)), &into, strict)
		return err
	}

	for _, row := range []struct {
		name, body, place string
		at                int
		lenientOnly       bool
	}{
		{name: "a member of an array's object", body: `{"tasks":[{"text":"a"},{"text":"\ud83d\ude00\u0000"}]}`, place: "tasks[1].text", at: 2},
		{name: "a member's name", body: `{"a\u0000b":"x"}`, place: `a\u0000b`, at: 2, lenientOnly: true},
	} {
		for _, strict := range []bool{true, false} {
			if strict && row.lenientOnly {
				continue
			}
			t.Run(fmt.Sprintf("%s, strict %t", row.name, strict), func(t *testing.T) {
				err := decode(row.body, strict)
				if want := nulError(row.place, row.at); err == nil || err.Error() != want {
					t.Fatalf("decode %s = %v, want %q", row.body, err, want)
				}
				if strings.Contains(err.Error(), "\x00") {
					t.Fatalf("the refusal %q carries the NUL itself", err)
				}
			})
		}
	}

	for _, strict := range []bool{true, false} {
		if err := decode(`{"tasks":[{"text":"a"},{"text":"\ud83d\ude00"}]}`, strict); err != nil {
			t.Fatalf("decode the body with no NUL, strict %t = %v, want it taken", strict, err)
		}
	}
}

func TestACompletionSummaryWithANulIsRefusedAsInput(t *testing.T) {
	t.Parallel()
	const attempt = "68c0264a-86dd-427f-ad84-771ab8b393f0"
	github := newHandoffGitHub(t)
	h := newWorkflowHandoffHarness(t, github, io.Discard)
	seedIssueAt(t, h, "LEGION-208", phase.Implementing)
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	generation := seedImportedHandoffClaim(t, h, implementer, claim.RoleImplementer, attempt)
	written := implementer.report("implement", 1)
	complete := func(summary string) *httptest.ResponseRecorder {
		t.Helper()
		return h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: summary, Commit: headSHA, Report: written})
	}

	wantRefusal(t, complete("implemented"+nulText), http.StatusBadRequest, "invalid request body: "+nulError("summary", 13))
	if at, row, pr := handoffRecord(t, h, "LEGION-208"); at != phase.Implementing || row != nil || pr != nil {
		t.Fatalf("after the refusal LEGION-208 is in %s with implementer row %+v and pull request %+v, want implementing with neither", at, row, pr)
	}
	if got := stagedHandoffs(t, h, implementer.issue); len(got) != 0 {
		t.Fatalf("a summary containing NUL staged reports %+v, want none", got)
	}
	if served := github.serves(); len(served) != 0 {
		t.Fatalf("GitHub was asked for %v for a completion refused for its body, want nothing", served)
	}

	completion(t, complete("implemented"))
	got := stagedHandoffs(t, h, implementer.issue)
	if len(got) != 1 || got[0].Attempt != attempt || got[0].Launch != generation || got[0].Session != implementer.session ||
		got[0].Facts.Summary != "implemented" || got[0].Facts.Commit != headSHA || got[0].Facts.Body != written {
		t.Fatalf("the corrected report staged %+v, want the imported worker's exact attempt and evidence", got)
	}
	if at, row, pr := handoffRecord(t, h, implementer.issue); at != phase.Implementing || row != nil || pr != nil {
		t.Fatalf("the corrected report changed the positional record to %s, %+v, %+v", at, row, pr)
	}
	if served := github.serves(); len(served) != 0 {
		t.Fatalf("staging the old worker's report read GitHub: %v", served)
	}
}

func TestACompletionHidesNoNulBehindARepeatedMember(t *testing.T) {
	t.Parallel()
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	implementer, run := newRetroAfterCloseClaim(t, h)

	for _, tc := range []struct {
		name, commit, members, place string
		at                           int
	}{
		{name: "planReason", commit: "c0ffee01", members: `"summary":"retro done","planRating":4,"planReason":"fit\u0000","planReason":null`, place: "planReason", at: 4},
		{name: "summary", commit: "c0ffee02", members: `"summary":"retro\u0000 done","summary":null,"planRating":4,"planReason":"fit"`, place: "summary", at: 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantRefusal(t, h.completeRaw(implementer.grant(t), fmt.Sprintf(`,"commit":%q,%s`, tc.commit, tc.members)), http.StatusBadRequest,
				"invalid request body: "+nulError(tc.place, tc.at))
			if got := facts.recorded(); len(got) != 0 {
				t.Fatalf("facts after the refusal = %#v, want none applied", got)
			}
		})
	}

	completion(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "retro done",
		PlanRating: new(4), PlanReason: new("fit")}))
	want := ratedReport(implementer.issue, implementer.token, run)
	want.PlanRating.Reason = "fit"
	if got := facts.recorded(); !oneRetroReport(got, want) {
		t.Fatalf("the corrected retro reached intake as %+v, want the one authorized rating %+v", got, want)
	}
}

func TestNoRouteTakesABodyStringHoldingANul(t *testing.T) {
	t.Parallel()
	h, _ := newStaleHarness(t)
	type nulRow struct {
		body    any
		refusal string
	}
	reads := func(member string) nulRow { return nulRow{map[string]any{member: nulText}, nulError(member, 2)} }
	unread := map[string]any{"note": nulText}
	noString := nulRow{unread, `json: unknown field "note"`}
	noBody := nulRow{unread, ""}
	taskReads := nulRow{
		map[string]any{"claimToken": "legion-legion-1-implementer", "sessionId": nulText, "secret": "secret"},
		nulError("sessionId", 2),
	}
	rows := map[string]nulRow{
		"/":                                  noBody,
		"GET /legion/v1/state":               noBody,
		"GET /legion/v1/issues/{key}/record": noBody,
		"GET /healthz":                       noBody,
		"GET /readyz":                        noBody,

		"POST /legion/v1/claims/register":                        reads("bootToken"),
		"POST /legion/v1/claims/ready":                           reads("sessionId"),
		"POST /legion/v1/claims/ready-for-update":                reads("sessionId"),
		"POST /legion/v1/claims/exit":                            reads("reason"),
		"POST /legion/v1/claims/turn-outcome":                    reads("message"),
		"POST /legion/v1/claims/activity":                        reads("sessionId"),
		"POST /legion/v1/claims/owed":                            reads("sessionId"),
		"POST /legion/v1/claims/task":                            taskReads,
		"POST /legion/v1/claims/release-records":                 reads("since"),
		"POST /legion/v1/claims/wait":                            reads("waitingOn"),
		"POST /legion/v1/claims/wait-news":                       reads("waitId"),
		"POST /legion/v1/repositories/visibility":                reads("bootToken"),
		"POST /legion/v1/grants":                                 reads("sessionId"),
		"POST /legion/v1/controller/secret":                      noString,
		"POST /legion/v1/controller/notice":                      noString,
		"POST /legion/v1/controller/github-credential":           reads("secret"),
		"POST /legion/v1/handoff/complete":                       reads("summary"),
		"POST /legion/v1/reviews/submit":                         reads("body"),
		"POST " + linkedDependencyMergePath:                      reads("repo"),
		"POST /legion/v1/issues/status":                          reads("status"),
		"POST /legion/v1/claims/fresh-session":                   reads("issue"),
		"POST /legion/v1/claims/compact":                         reads("issue"),
		"POST /legion/v1/agents/stop":                            reads("issue"),
		"POST /legion/v1/agents/retry":                           reads("issue"),
		"POST /legion/v1/agents/suspend":                         reads("issue"),
		"POST /legion/v1/agents/resume":                          reads("issue"),
		"POST /legion/v1/issues/pod-update":                      reads("issue"),
		"POST /legion/v1/project/pause":                          reads("reason"),
		"POST /legion/v1/project/resume":                         reads("grantId"),
		"POST /legion/v1/project/p0-bound":                       reads("reason"),
		"POST /legion/v1/project/p0-bound/clear":                 reads("reason"),
		"POST /legion/v1/gates/register":                         reads("artifactId"),
		"POST /legion/v1/plans/register":                         reads("artifactId"),
		"POST /legion/v1/tasks/take":                             reads("task"),
		"POST /legion/v1/tasks/stop":                             reads("task"),
		"POST /legion/v1/waves/release":                          {map[string]any{"issues": []string{nulText}}, nulError("issues[0]", 2)},
		"POST /legion/v1/phase/backward":                         reads("reason"),
		"POST /legion/v1/phase/retry":                            noBody,
		"POST /legion/v1/escalations":                            reads("reason"),
		"POST /legion/v1/stall/stopped":                          reads("tool"),
		"POST /legion/v1/signoff":                                reads("issue"),
		"POST /legion/v1/roots/close":                            reads("reason"),
		"POST /legion/v1/defects/report":                         reads("defect"),
		"POST /legion/v1/defects/withdraw":                       reads("reason"),
		"POST /legion/v1/children/park":                          noBody,
		"POST /legion/v1/children/rerun":                         reads("issue"),
		"POST /legion/v1/reviews/assign":                         reads("repo"),
		"POST /legion/v1/intake/replay":                          reads("consumer"),
		"POST /legion/v1/intake/discard":                         reads("reason"),
		"POST /legion/v1/operator/claims":                        reads("tree"),
		"GET /legion/v1/operator/claims":                         noBody,
		"POST /legion/v1/operator/claims/{token}/deliver":        reads("task"),
		"POST /legion/v1/operator/claims/{token}/suspend":        noBody,
		"POST /legion/v1/operator/claims/{token}/resume":         noBody,
		"POST /legion/v1/operator/claims/{token}/stop":           noBody,
		"POST /legion/v1/operator/claims/{token}/retry":          noString,
		"POST /legion/v1/operator/claims/{token}/compact":        noBody,
		"POST /legion/v1/operator/claims/{token}/forget-session": reads("session"),
		"POST /legion/v1/operator/claims/{token}/release-names":  noBody,
		"POST /legion/v1/operator/claims/{token}/close":          noBody,
		"POST /legion/v1/operator/intake/replay":                 reads("consumer"),
		"POST /legion/v1/operator/intake/discard":                reads("reason"),
		"POST /legion/v1/operator/project/pause":                 reads("reason"),
		"POST /legion/v1/operator/project/resume":                noString,
		"POST /legion/v1/operator/project/release":               reads("bound"),
		"GET /legion/v1/operator/project/release":                noBody,
		"POST /legion/v1/operator/project/p0-bound":              reads("reason"),
		"POST /legion/v1/operator/project/p0-bound/clear":        reads("reason"),

		"POST /legion/v1/issues/pod-release-confirmation":          reads("podUid"),
		"GET /legion/v1/issues/pod-release-records":                noBody,
		"POST /legion/v1/operator/issues/pod-release-confirmation": reads("reason"),
		"GET /legion/v1/operator/issues/pod-release-records":       noBody,
	}

	served := (&server{}).routes()
	if len(served) == 0 {
		t.Fatal("the server's table holds no route: the test read nothing")
	}
	walked := map[string]bool{}
	for i, route := range served {
		pattern := route.pattern
		walked[pattern] = true
		row, ok := rows[pattern]
		if !ok {
			t.Errorf("%s has no row: say which string of its body it reads, or that it reads none", pattern)
			continue
		}
		t.Run(pattern, func(t *testing.T) {
			method, target, named := strings.Cut(pattern, " ")
			if !named {
				method, target = http.MethodPost, pattern
			}
			if strings.Contains(target, "{token}") {
				token, _ := h.launch(fmt.Sprintf("LEGION-%d", 300+i), claim.RoleImplementer)
				target = strings.Replace(target, "{token}", string(token), 1)
			}
			recorder := h.operator(method, target, row.body)
			if recorder.Code >= http.StatusInternalServerError {
				t.Fatalf("%s answered a body holding a NUL %d %s, want no 5xx", pattern, recorder.Code, recorder.Body)
			}
			if row.refusal != "" {
				wantRefusal(t, recorder, http.StatusBadRequest, "invalid request body: "+row.refusal)
				return
			}
			if strings.Contains(recorder.Body.String(), "invalid request body") {
				t.Fatalf("%s, which its row says reads no body, answered %d %s: give it the member it reads", pattern, recorder.Code, recorder.Body)
			}
		})
	}
	for pattern := range rows {
		if !walked[pattern] {
			t.Errorf("the row for %s names no route the server mounts", pattern)
		}
	}
}
