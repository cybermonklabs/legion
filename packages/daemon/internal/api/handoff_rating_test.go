package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/steprecord"

	"github.com/sjawhar/legion/daemon/internal/claim"
	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func pluginContractOf(t *testing.T, h *harness, token claim.Token) int {
	t.Helper()
	machine, ok := h.supervisor.Machine(token)
	if !ok {
		t.Fatalf("no machine for %s", token)
	}
	return machine.Claim().PluginContract
}

func ratedAs(fact intake.HandoffComplete, score int, reason string) bool {
	return fact.PlanRating != nil && *fact.PlanRating == (record.PlanRating{Rating: score, Reason: reason})
}

func TestTheRetrosAgentGivesTheRating(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		at   phase.Phase
		held bool
	}{
		{name: "in retro", at: phase.Retro},
		{name: "in merging", at: phase.Merging},
		{name: "held from its retro", at: phase.Retro, held: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
			seedIssueAt(t, h, "LEGION-208", tc.at)
			implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
			if tc.held {
				holdFrom(t, h, "LEGION-208", tc.at)
			}

			completion(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "retro done", Commit: "c0ffee",
				PlanRating: new(4), PlanReason: new("The tester found the bug.")}))
			fact := lastCompletion(t, facts)
			if !ratedAs(fact, 4, "The tester found the bug.") {
				t.Fatalf("the retro's fact carries the rating %+v, want 4 with its reason", fact.PlanRating)
			}
		})
	}
}

func TestARatingOutsideTheRetroIsTakenAndDropped(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		at      phase.Phase
		role    claim.Role
		request func(c liveClaim) HandoffCompleteRequest
	}{
		{name: "the tester in testing", at: phase.Testing, role: claim.RoleTester, request: func(c liveClaim) HandoffCompleteRequest {
			return HandoffCompleteRequest{Summary: "tests pass", Verdict: "pass", Report: c.report("test", 1)}
		}},
		{name: "the implementer in implementing", at: phase.Implementing, role: claim.RoleImplementer, request: func(c liveClaim) HandoffCompleteRequest {
			return HandoffCompleteRequest{Summary: "implemented", Commit: headSHA, Report: c.report("implement", 1)}
		}},
		{name: "the merger in merging", at: phase.Merging, role: claim.RoleMerger, request: func(liveClaim) HandoffCompleteRequest {
			return HandoffCompleteRequest{Summary: "merged", Commit: "c0ffee"}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const issue = "LEGION-208"
			const attempt = "a564701f-fa19-4803-a174-7e3fd3a469e0"
			post := func(rated bool) store.StagedTaskWorkflowReport {
				t.Helper()
				h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
				seedIssueAt(t, h, issue, tc.at)
				worker := newLiveClaim(t, h, issue, tc.role)
				launch := seedImportedHandoffClaim(t, h, worker, tc.role, attempt)
				request := tc.request(worker)
				request.GrantID = worker.grant(t)
				if rated {
					request.PlanRating, request.PlanReason = new(3), new("The plan fit the work.")
				}
				completion(t, h.complete(request))
				reports, err := store.ReadTaskWorkflowReports(t.Context(), h.store.Pool(), issue)
				if err != nil || len(reports) != 1 {
					t.Fatalf("staged completion of %s (rated %t) = %+v, error %v, want one", tc.role, rated, reports, err)
				}
				got := reports[0]
				if got.Attempt != attempt || got.Launch != launch || got.Session != worker.session ||
					got.Facts.Summary != request.Summary || got.Facts.Verdict != request.Verdict ||
					got.Facts.Commit != request.Commit || got.Facts.Body != request.Report {
					t.Fatalf("staged completion of %s = %+v, want the original report on its exact launch", tc.role, got)
				}
				assertIssuePhase(t, h, tc.at)
				if got := ratedStepRecords(t, h, issue); got != 0 {
					t.Fatalf("%s has %d rated step records after the %s's completion (rated %t), want none: %v",
						issue, got, tc.role, rated, stepRecordPayloads(t, h, issue))
				}
				return got
			}
			rated, unrated := post(true), post(false)
			if !reflect.DeepEqual(rated, unrated) {
				t.Fatalf("the rated completion staged %+v and its unrated twin staged %+v, want the same run report", rated, unrated)
			}
		})
	}
}

func TestARatingOnAProductionChecksReportIsTakenAndDropped(t *testing.T) {
	t.Parallel()
	github := newHandoffGitHub(t)
	var records handoffRecordsWithoutPlan
	h, facts := newHandoffHarnessWith(t, github, nil, nil, func(opts *Options) {
		records.Store = opts.Record
		opts.Record = &records
	})
	seedIssueAt(t, h, "LEGION-208", phase.Done)
	seedCheck(t, h, "LEGION-208", claim.RoleImplementer, false, false)
	worker := newCheckLookClaim(t, h, "LEGION-208", claim.RoleImplementer, 2)
	invalidGrant, validGrant := worker.grant(t), worker.grant(t)
	records.planUnavailable.Store(true)
	message := refused(t, h.complete(HandoffCompleteRequest{GrantID: invalidGrant, Summary: "looked", Verdict: "pass",
		PlanReason: new(""), CheckOpenedAt: &checkOpenedAt, LookID: checkLookID}), http.StatusBadRequest, "PLAN_RATING_INPUT")
	for _, want := range []string{"planReason comes with no planRating", "nothing was recorded"} {
		if !strings.Contains(message, want) {
			t.Fatalf("the refusal = %q, want it to say %q", message, want)
		}
	}
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("facts after the refusal = %#v, want none applied", got)
	}
	if served := github.serves(); len(served) != 0 {
		t.Fatalf("GitHub was asked for %v before the refusal, want nothing: the rating's form is refused before any read", served)
	}

	completion(t, h.complete(HandoffCompleteRequest{GrantID: validGrant, Summary: "looked", Verdict: "pass",
		PlanRating: new(3), PlanReason: new("The plan fit the work."), CheckOpenedAt: &checkOpenedAt, LookID: checkLookID}))
	got := facts.recorded()
	if len(got) != 1 {
		t.Fatalf("facts after the rated report = %#v, want %s's one report", got, worker.token)
	}
	if report, ok := got[0].(intake.CheckReport); !ok || report.Claim != worker.token || report.Look != 2 || report.Verdict != "pass" {
		t.Fatalf("facts after the rated report = %#v, want %s's one pass report on look 2", got, worker.token)
	}
}

func TestAnArchitectsCompletionInTheRetroIsNotTheRetros(t *testing.T) {
	t.Parallel()
	h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
	seedIssueAt(t, h, "LEGION-208", phase.Retro)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	if of, ran := runPhaseOf(t, h, "LEGION-208", architect.token); !ran || of == phase.Retro {
		t.Fatalf("the architect's completion at retro is of %q (a run of its claim: %t), want the phase of a run before the retro: this case proves nothing", of, ran)
	}

	refused(t, h.complete(HandoffCompleteRequest{GrantID: architect.grant(t), Summary: "accepted", Commit: "c0ffee",
		PlanRating: new(3), PlanReason: new("The plan fit the work.")}), http.StatusConflict, "ACCEPTANCE_IS_SIGN_OFF")
	assertIssuePhase(t, h, phase.Retro)
	refused(t, h.complete(HandoffCompleteRequest{GrantID: architect.grant(t), Summary: "accepted", Commit: "c0ffee1"}),
		http.StatusConflict, "ACCEPTANCE_IS_SIGN_OFF")
	assertIssuePhase(t, h, phase.Retro)
}

func TestARatingIsOneToFiveWithAReason(t *testing.T) {
	t.Parallel()
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	seedIssueAt(t, h, "LEGION-208", phase.Retro)
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)

	for _, tc := range []struct {
		name   string
		rating *int
		reason *string
		says   string
	}{
		{name: "a rating of 0", rating: new(0), reason: new("The plan fit the work."), says: "planRating 0 is outside 1 to 5"},
		{name: "a rating of 6", rating: new(6), reason: new("The plan fit the work."), says: "planRating 6 is outside 1 to 5"},
		{name: "a rating with no reason", rating: new(4), says: "planRating 4 comes with no planReason"},
		{name: "a reason with no rating", reason: new("The plan fit the work."), says: "planReason comes with no planRating"},
		{name: "a blank reason", rating: new(4), reason: new(" \t\n"), says: "planReason is blank"},
		{name: "a reason too long", rating: new(4), reason: new(strings.Repeat("é", steprecord.RatingReasonMax+1)),
			says: "planReason is 2001 characters, and it holds at most 2000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			message := refused(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "retro done", Commit: "c0ffee",
				PlanRating: tc.rating, PlanReason: tc.reason}), http.StatusBadRequest, "PLAN_RATING_INPUT")
			for _, want := range []string{tc.says, "nothing was recorded"} {
				if !strings.Contains(message, want) {
					t.Fatalf("the refusal = %q, want it to say %q", message, want)
				}
			}
		})
	}
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("facts after the refusals = %#v, want none applied", got)
	}

	for i, taken := range []struct {
		rating int
		reason string
	}{
		{rating: 1, reason: "The plan cost the work."},
		{rating: 5, reason: strings.Repeat("é", steprecord.RatingReasonMax)},
	} {
		key := fmt.Sprintf("LEGION-%d", 300+i)
		seedIssueAt(t, h, key, phase.Retro)
		rater := newLiveClaim(t, h, key, claim.RoleImplementer)
		completion(t, h.complete(HandoffCompleteRequest{GrantID: rater.grant(t), Summary: "retro done", Commit: "c0ffee",
			PlanRating: new(taken.rating), PlanReason: new(taken.reason)}))
		if fact := lastCompletion(t, facts); fact.Issue != key || !ratedAs(fact, taken.rating, taken.reason) {
			t.Fatalf("the retro's fact is %s's, rated %t, want %s's carrying the rating %d with its reason of %d bytes", fact.Issue, fact.PlanRating != nil, key, taken.rating, len(taken.reason))
		}
	}
}

func TestAnEmptyPlanReasonIsAReasonNamed(t *testing.T) {
	t.Parallel()
	type rating struct {
		rating *int
		reason *string
	}
	complete := func(h *harness, grant string, r rating) *httptest.ResponseRecorder {
		return h.complete(HandoffCompleteRequest{GrantID: grant, Summary: "done", Commit: "c0ffee", PlanRating: r.rating, PlanReason: r.reason})
	}

	t.Run("outside the retro", func(t *testing.T) {
		h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
		seedIssueAt(t, h, "LEGION-208", phase.Merging)
		merger := newLiveClaim(t, h, "LEGION-208", claim.RoleMerger)
		for _, row := range []struct {
			named rating
			says  string
		}{
			{named: rating{reason: new("")}, says: "planReason comes with no planRating"},
			{named: rating{reason: new("fit")}, says: "planReason comes with no planRating"},
			{named: rating{rating: new(4)}, says: "planRating 4 comes with no planReason"},
		} {
			if message := refused(t, complete(h, merger.grant(t), row.named), http.StatusBadRequest, "PLAN_RATING_INPUT"); !strings.Contains(message, row.says) {
				t.Fatalf("the refusal = %q, want it to say %q", message, row.says)
			}
		}
		if got := facts.recorded(); len(got) != 0 {
			t.Fatalf("facts after the refusals = %#v, want none applied", got)
		}
		completion(t, h.completeRaw(merger.grant(t), `,"summary":"done","commit":"c0ffee","planRating":null,"planReason":null`))
		if fact := lastCompletion(t, facts); fact.PlanRating != nil {
			t.Fatalf("the completion writing both members null was taken rated %+v, want no rating", *fact.PlanRating)
		}
	})

	t.Run("in the retro", func(t *testing.T) {
		h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
		seedIssueAt(t, h, "LEGION-208", phase.Retro)
		implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
		for _, row := range []struct {
			named rating
			says  string
		}{
			{named: rating{reason: new("")}, says: "planReason comes with no planRating"},
			{named: rating{rating: new(4), reason: new("")}, says: "planReason is blank"},
		} {
			message := refused(t, complete(h, implementer.grant(t), row.named), http.StatusBadRequest, "PLAN_RATING_INPUT")
			if !strings.Contains(message, row.says) {
				t.Fatalf("the refusal = %q, want it to say %q", message, row.says)
			}
		}
		if got := facts.recorded(); len(got) != 0 {
			t.Fatalf("facts after the refusals = %#v, want none applied", got)
		}
		completion(t, complete(h, implementer.grant(t), rating{rating: new(4), reason: new("fit")}))
	})
}

func TestARatingReasonWithANULIsRefusedAsInput(t *testing.T) {
	t.Parallel()
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	seedIssueAt(t, h, "LEGION-208", phase.Retro)
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)

	wantRefusal(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "retro done", Commit: "c0ffee",
		PlanRating: new(4), PlanReason: new("The plan fit\x00 the work.")}), http.StatusBadRequest,
		"invalid request body: "+nulError("planReason", 13))
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("facts after the refusal = %#v, want none applied", got)
	}
}

func TestAnUnratedRetroIsTakenAtThisDaemonsContract(t *testing.T) {
	t.Parallel()
	h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
	seedIssueAt(t, h, "LEGION-208", phase.Retro)
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	if got := pluginContractOf(t, h, implementer.token); got != DaemonAPIVersion() {
		t.Fatalf("the implementer's plugin declared contract %d, not this daemon's %d: this case proves nothing", got, DaemonAPIVersion())
	}

	completion(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "retro done", Commit: "c0ffee"}))
	assertIssuePhase(t, h, phase.Merging)
	if row := phaseRowOf(t, h, "LEGION-208", claim.RoleImplementer); row == nil || !row.Completed() {
		t.Fatalf("the implementer's row after its retro's completion = %+v, want its completion recorded", row)
	}
	if got := ratedStepRecords(t, h, "LEGION-208"); got != 0 {
		t.Fatalf("LEGION-208 has %d rated step records after its retro's completion with no rating, want none: %v", got, stepRecordPayloads(t, h, "LEGION-208"))
	}

	seedIssueAt(t, h, "LEGION-209", phase.Retro)
	rater := newLiveClaim(t, h, "LEGION-209", claim.RoleImplementer)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: rater.grant(t), Summary: "retro done", Commit: "c0ffee",
		PlanRating: new(4), PlanReason: new("The plan fit the work.")}))
	if got := ratedStepRecords(t, h, "LEGION-209"); got != 1 {
		t.Fatalf("control: LEGION-209 has %d rated step records after its rated retro, want 1: %v", got, stepRecordPayloads(t, h, "LEGION-209"))
	}
}

func TestARetroReportWithNoRatingIsTaken(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, tc := range []struct {
		name   string
		open   func(t *testing.T, h *harness) (liveClaim, uint64)
		stands phase.Phase
	}{
		{name: "the retro after a close", open: newRetroAfterCloseClaim, stands: phase.Done},
		{name: "the retro beside the merge", open: newRetroBesideMergeClaim, stands: phase.Merging},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _, facts := newEntryHarness(t)
			implementer, run := tc.open(t, h)

			completion(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "the retro of the run", Commit: headSHA}))
			want := intake.RetroReport{Issue: key, Claim: implementer.token, Generation: run}
			if tc.stands == phase.Merging {
				want.Task = "a"
			}
			if got := facts.recorded(); !oneRetroReport(got, want) {
				t.Fatalf("facts = %#v, want the one report %#v, with no rating", got, want)
			}
			if retro := runRetroRow(t, h, key, run); retro.EndedAt == nil || retro.EndedBy != record.RetroEndReport || retro.Outcome != record.RetroOutcomePassed {
				t.Fatalf("the record of %s run %d after the report = %+v, want the retro ended passed by its report", key, run, retro)
			}
			if got := ratedStepRecords(t, h, key); got != 0 {
				t.Fatalf("%s has %d rated step records after the report with no rating, want none: %v", key, got, stepRecordPayloads(t, h, key))
			}
			assertIssuePhase(t, h, tc.stands)
			if keys := completionKeys(t, h, key); len(keys) != 0 {
				t.Fatalf("phase-completion keys = %q, want none: the report is the retro's, no phase's", keys)
			}

			refused(t, h.complete(retroReportBy(implementer.grant(t))), http.StatusConflict, "HANDOFF_ALREADY_RECORDED")
			if got := facts.recorded(); len(got) != 1 {
				t.Fatalf("facts after the rated report sent again = %#v, want the first report alone", got)
			}
			if got := ratedStepRecords(t, h, key); got != 0 {
				t.Fatalf("%s has %d rated step records after the rated report sent again, want none: the first report stands", key, got)
			}
		})
	}
}

func stepRecordPayloads(t *testing.T, h *harness, key string) []string {
	t.Helper()
	rows, err := h.store.Pool().Query(context.Background(), `select payload::text from outbox where issue = $1 and kind = $2 order by id`,
		key, string(record.OutboxKindStepRecord))
	if err != nil {
		t.Fatalf("read the step records of %s: %v", key, err)
	}
	payloads, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the step records of %s: %v", key, err)
	}
	return payloads
}

func TestARatedRetroSentAgainKeepsItsFirstRating(t *testing.T) {
	t.Parallel()
	h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
	seedIssueAt(t, h, "LEGION-208", phase.Retro)
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	retro := func(rating int, reason string) *httptest.ResponseRecorder {
		return h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "retro done", Commit: "c0ffee",
			PlanRating: new(rating), PlanReason: new(reason)})
	}
	const first = "The plan left out a step the tester needed."
	completion(t, retro(2, first))
	assertIssuePhase(t, h, phase.Merging)
	written := stepRecordPayloads(t, h, "LEGION-208")
	rated := slices.IndexFunc(written, func(p string) bool { return strings.Contains(p, first) })
	if rated < 0 || slices.ContainsFunc(written[rated+1:], func(p string) bool { return strings.Contains(p, first) }) {
		t.Fatalf("the retro's completion wrote the step records %v, want its reason in exactly one", written)
	}
	var rating record.StepRecord
	if err := json.Unmarshal([]byte(written[rated]), &rating); err != nil {
		t.Fatalf("decode the rated step record %s: %v", written[rated], err)
	}
	if rating.Kind != record.PlaceRetro || !slices.ContainsFunc(written, func(p string) bool {
		var ended record.StepRecord
		return json.Unmarshal([]byte(p), &ended) == nil && ended.ID == rating.ID && ended.Kind == record.PlaceRetro &&
			ended.Result != nil && *ended.Result == "passed"
	}) {
		t.Fatalf("the rated step record %s is not the record of the retro's run that its completion ended passed: %v", written[rated], written)
	}

	const refusedFirst = "The plan fit the work."
	refused(t, retro(5, refusedFirst), http.StatusConflict, "HANDOFF_ALREADY_RECORDED")
	again := []struct {
		name   string
		rating int
		reason string
	}{
		{name: "the first rating and reason", rating: 2, reason: first},
		{name: "another rating", rating: 4, reason: first},
		{name: "another reason", rating: 2, reason: "The reviewer's two rounds were the step the plan left out."},
	}
	for _, retry := range again {
		t.Run(retry.name, func(t *testing.T) {
			message := refused(t, retro(retry.rating, retry.reason), http.StatusConflict, "HANDOFF_ALREADY_RECORDED")
			if !strings.Contains(message, "was already received; this call changed nothing") {
				t.Fatalf("the refusal = %q, want it to say the call changed nothing", message)
			}
		})
	}
	assertIssuePhase(t, h, phase.Merging)
	if got := stepRecordPayloads(t, h, "LEGION-208"); !slices.Equal(got, written) {
		t.Fatalf("after the retries the step records are %v, want them as the first completion wrote them: %v", got, written)
	}
	for _, reason := range []string{refusedFirst, again[2].reason} {
		if slices.ContainsFunc(written, func(p string) bool { return strings.Contains(p, reason) }) {
			t.Fatalf("the step records %v carry a retry's reason %q", written, reason)
		}
	}
}

func TestAnOldPluginRetroStillCompletesWhereItIsServed(t *testing.T) {
	old := DaemonAPIVersion() - 1
	for _, tc := range []struct {
		name  string
		state supervise.ClaimState
	}{{"in a turn", supervise.StateWorking}, {"idle", supervise.StateIdle}} {
		t.Run(tc.name, func(t *testing.T) {
			h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
			seedIssueAt(t, h, "LEGION-208", phase.Retro)
			implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
			grantID := implementer.grant(t)
			if tc.state == supervise.StateIdle {
				endTurn(t, h, implementer.token)
			}
			h.makeStale(t, implementer.token, implementer.session, implementer.secret, old)
			if c := h.stored(implementer.token); c.State != tc.state || c.UpdateRound != "" || c.PluginContract != old {
				t.Fatalf("the claim is %s in round %q at contract %d, want %s in no round at %d: this case proves nothing",
					c.State, c.UpdateRound, c.PluginContract, tc.state, old)
			}
			seedImportedHandoffClaim(t, h, implementer, claim.RoleImplementer, "dd063507-4b7c-465d-b72d-18c0e1995722")

			completion(t, h.complete(HandoffCompleteRequest{GrantID: grantID, Summary: "retro done", Commit: "c0ffee"}))
			if fact := lastCompletion(t, facts); fact.PlanRating != nil || fact.Summary != "retro done" {
				t.Fatalf("the old plugin's retro fact = %+v, want it with no rating", fact)
			}
		})
	}
}

func TestAnOldPluginAdoptedBeforeReadyCanCompleteItsRetro(t *testing.T) {
	old := DaemonAPIVersion() - 1
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	seedIssueAt(t, h, "LEGION-208", phase.Retro)
	implementer := newRegisteredClaim(t, h, "LEGION-208", claim.RoleImplementer)
	grantID := implementer.grant(t)
	h.makeStale(t, implementer.token, implementer.session, implementer.secret, old)
	if c := h.stored(implementer.token); c.State != supervise.StateRegistered || c.UpdateRound != "" || c.PluginContract != old {
		t.Fatalf("the claim is %s in round %q at contract %d, want registered in no round at %d: this case proves nothing",
			c.State, c.UpdateRound, c.PluginContract, old)
	}
	seedImportedHandoffClaim(t, h, implementer, claim.RoleImplementer, "3f9de1d8-29cc-4010-9524-11bcca61c8fb")

	completion(t, h.complete(HandoffCompleteRequest{GrantID: grantID, Summary: "retro done", Commit: "c0ffee"}))
	if fact := lastCompletion(t, facts); fact.PlanRating != nil || fact.Summary != "retro done" {
		t.Fatalf("the adopted plugin's retro fact = %+v, want it without a rating", fact)
	}
}

func TestHandoffCompleteRequestRatedGolden(t *testing.T) {
	t.Parallel()
	golden(t, "handoff-complete-request-rated.json", HandoffCompleteRequest{
		GrantID: "grant-for-one-command", Summary: "Retro done.", Commit: "c0ffee5a1d2b3c4d5e6f708192a3b4c5d6e7f809",
		PlanRating: new(3), PlanReason: new("The tester found the bug the plan had left out."),
	})
}

type planRatingCase struct {
	Name       string  `json:"name"`
	PlanRating *int    `json:"planRating,omitempty"`
	PlanReason *string `json:"planReason,omitempty"`
	Verdict    string  `json:"verdict"`
}

func TestPlanRatingCasesGolden(t *testing.T) {
	t.Parallel()
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)

	rated := func(name string, rating int, reason string) planRatingCase {
		return planRatingCase{Name: name, PlanRating: new(rating), PlanReason: new(reason)}
	}
	cases := []planRatingCase{
		rated("a rating of 4 with a reason", 4, "fit"),
		rated(fmt.Sprintf("a rating of %d", steprecord.RatingLeast-1), steprecord.RatingLeast-1, "fit"),
		rated(fmt.Sprintf("a rating of %d", steprecord.RatingLeast), steprecord.RatingLeast, "fit"),
		rated(fmt.Sprintf("a rating of %d", steprecord.RatingMost), steprecord.RatingMost, "fit"),
		rated(fmt.Sprintf("a rating of %d", steprecord.RatingMost+1), steprecord.RatingMost+1, "fit"),
		{Name: "a rating with no reason", PlanRating: new(4)},
		{Name: "a reason with no rating", PlanReason: new("fit")},
		rated("an empty reason", 4, ""),
	}
	for _, blank := range []struct{ name, text string }{
		{"three spaces", "   "}, {"U+0085", "\u0085"}, {"U+00A0", "\u00a0"}, {"U+FEFF", "\ufeff"},
	} {
		cases = append(cases,
			rated("a reason of "+blank.name+" alone", 4, blank.text),
			rated("a reason of "+blank.name+" before a word", 4, blank.text+"fit"))
	}
	for _, long := range []struct{ name, char string }{
		{"U+0061 (a), one UTF-16 unit each", "a"}, {"U+1F600, two UTF-16 units each", "\U0001F600"},
	} {
		for _, count := range []int{steprecord.RatingReasonMax, steprecord.RatingReasonMax + 1} {
			cases = append(cases, rated(fmt.Sprintf("a reason of %d characters %s", count, long.name), 4, strings.Repeat(long.char, count)))
		}
	}

	for i := range cases {
		c := &cases[i]
		key := fmt.Sprintf("LEGION-%d", 300+i)
		seedIssueAt(t, h, key, phase.Retro)
		implementer := newLiveClaim(t, h, key, claim.RoleImplementer)
		body := map[string]any{"grantId": implementer.grant(t), "summary": "retro done", "verdict": "", "commit": "c0ffee"}
		if c.PlanRating != nil {
			body["planRating"] = *c.PlanRating
		}
		if c.PlanReason != nil {
			body["planReason"] = *c.PlanReason
		}
		before := len(facts.recorded())
		recorder := h.request(http.MethodPost, "/legion/v1/handoff/complete", body, nil)
		switch recorder.Code {
		case http.StatusOK:
			fact := lastCompletion(t, facts)
			if len(facts.recorded()) != before+1 || fact.Issue != key || c.PlanRating == nil || c.PlanReason == nil || !ratedAs(fact, *c.PlanRating, *c.PlanReason) {
				t.Fatalf("%s was taken with the fact %+v, want one new fact of %s carrying the rating and the reason as sent", c.Name, fact, key)
			}
			c.Verdict = "accepted"
		case http.StatusBadRequest:
			var failure Failure
			decodeInto(t, recorder, &failure)
			if !strings.HasPrefix(failure.Code, "PLAN_RATING_") {
				t.Fatalf("%s was refused %s (%s), want a refusal of the rating", c.Name, failure.Code, failure.Error)
			}
			if got := len(facts.recorded()); got != before {
				t.Fatalf("%s was refused %s with %d facts applied, want none", c.Name, failure.Code, got-before)
			}
			c.Verdict = failure.Code
		default:
			t.Fatalf("%s was answered %d: %s, want 200 or a 400 of the rating", c.Name, recorder.Code, recorder.Body)
		}
	}
	golden(t, "plan-rating-cases.json", struct {
		Cases []planRatingCase `json:"cases"`
	}{Cases: cases})
}

type unholding struct {
	workflowcore.CompletionRunner
	pool  store.TxPool
	retry map[string]bool
}

func (u unholding) Apply(ctx context.Context, subject, key string, e composed.WorkflowEvent) (corerun.Result[composed.WorkflowEffect], error) {
	if err := u.unhold(ctx, subject); err != nil {
		return corerun.Result[composed.WorkflowEffect]{}, err
	}
	return u.CompletionRunner.Apply(ctx, subject, key, e)
}

func (u unholding) ApplyJudged(ctx context.Context, subject, key string, e composed.WorkflowEvent,
	keeps func([]composed.WorkflowEffect) bool) (corerun.Result[composed.WorkflowEffect], error) {
	if err := u.unhold(ctx, subject); err != nil {
		return corerun.Result[composed.WorkflowEffect]{}, err
	}
	return u.CompletionRunner.ApplyJudged(ctx, subject, key, e, keeps)
}

func (u unholding) unhold(ctx context.Context, subject string) error {
	if !u.retry[subject] {
		return nil
	}
	return store.Transact(ctx, u.pool, func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		issue, err := records.Issue(ctx, tx, subject)
		if err != nil || issue == nil || issue.Phase != phase.Held || issue.Hold == nil {
			return err
		}
		_, err = recordtest.SeedAt(ctx, tx, records, *issue, issue.Hold.From)
		return err
	})
}

func ratedStepRecords(t *testing.T, h *harness, key string) int {
	t.Helper()
	rated := 0
	for _, payload := range stepRecordPayloads(t, h, key) {
		if strings.Contains(payload, `"rating_reason"`) {
			rated++
		}
	}
	return rated
}

func TestTheRatingIsJudgedOnTheIssueTheWorkflowEndsTheRetroOn(t *testing.T) {
	t.Parallel()
	type standing int
	const (
		held standing = iota
		retried
	)
	retry := map[string]bool{}
	h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard, func(o *Options) {
		o.Completions = unholding{CompletionRunner: o.Completions, pool: o.Pool, retry: retry}
	})
	for i, row := range []struct {
		name         string
		stands       standing
		rated        bool
		status       int
		code         string
		standAt      phase.Phase
		ratedRecords int
	}{
		{name: "a rated completion, its hold retried after the route read it", stands: retried, rated: true, status: http.StatusOK,
			standAt: phase.Merging, ratedRecords: 1},
		{name: "its unrated twin", stands: retried, status: http.StatusOK, standAt: phase.Merging},
		{name: "a rated completion of an issue held from its retro", stands: held, rated: true,
			status: http.StatusConflict, code: "HANDOFF_NOT_CURRENT_PHASE", standAt: phase.Held},
		{name: "an unrated completion of an issue held from its retro", stands: held,
			status: http.StatusConflict, code: "HANDOFF_NOT_CURRENT_PHASE", standAt: phase.Held},
	} {
		t.Run(row.name, func(t *testing.T) {
			key := fmt.Sprintf("LEGION-%d", 400+i)
			seedIssueAt(t, h, key, phase.Retro)
			implementer := newLiveClaim(t, h, key, claim.RoleImplementer)
			req := HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "retro done", Commit: "c0ffee"}
			if c := h.stored(implementer.token); c.State != supervise.StateWorking || c.PluginContract != DaemonAPIVersion() {
				t.Fatalf("the claim is %s at contract %d, want working at %d: this row proves nothing", c.State, c.PluginContract, DaemonAPIVersion())
			}
			switch row.stands {
			case held:
				heldByStop(t, h, key, phase.Retro)
			case retried:
				holdFrom(t, h, key, phase.Retro)
			}
			retry[key] = row.stands == retried
			if row.rated {
				req.PlanRating, req.PlanReason = new(3), new("The plan fit the work but for its tests.")
			}

			recorder := h.complete(req)
			if row.status == http.StatusOK {
				completion(t, recorder)
			} else {
				refused(t, recorder, row.status, row.code)
			}
			var at phase.Phase
			if err := h.store.Pool().QueryRow(context.Background(), "select phase from issues where key = $1", key).Scan(&at); err != nil {
				t.Fatalf("read %s's phase: %v", key, err)
			}
			if at != row.standAt {
				t.Fatalf("after the completion %s stands at %s, want %s", key, at, row.standAt)
			}
			if recorded := phaseRowOf(t, h, key, claim.RoleImplementer); (recorded != nil && recorded.Completed()) != (row.status == http.StatusOK) {
				t.Fatalf("the implementer's row after the completion = %+v, want a completion recorded only on a 200", recorded)
			}
			if got := ratedStepRecords(t, h, key); got != row.ratedRecords {
				t.Fatalf("%s has %d rated step records, want %d: %v", key, got, row.ratedRecords, stepRecordPayloads(t, h, key))
			}
		})
	}
}

func TestALateCompletionWhileTheIssueStandsInRetroEndsNoRetro(t *testing.T) {
	t.Parallel()
	h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
	seedIssueAt(t, h, "LEGION-208", phase.Retro)
	seedApproval(t, h, "LEGION-208", "ccddee")
	reviewer := newLiveClaim(t, h, "LEGION-208", claim.RoleReviewer)
	markPhaseStarted(t, h, "LEGION-208", claim.RoleReviewer)
	own := reviewer.report("review", 1)
	late := HandoffCompleteRequest{Summary: "approved", Report: own}

	late.GrantID, late.PlanRating, late.PlanReason = reviewer.grant(t), new(4), new("The plan fit the work.")
	completion(t, h.complete(late))
	if row := phaseRowOf(t, h, "LEGION-208", claim.RoleReviewer); row == nil || row.HandoffRecord != h.writtenRecord(own).ID || row.HandoffReport != own {
		t.Fatalf("the reviewer's row after its late completion = %+v, want it naming the record of %s", row, own)
	}
	assertIssuePhase(t, h, phase.Retro)
	if got := ratedStepRecords(t, h, "LEGION-208"); got != 0 {
		t.Fatalf("LEGION-208 has %d rated step records after the reviewer's late completion, want none", got)
	}
}

func runPhaseOf(t *testing.T, h *harness, key string, token claim.Token) (phase.Phase, bool) {
	t.Helper()
	var at phase.Phase
	var ran bool
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		issue, err := records.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return err
		}
		run, found, err := records.RunOfClaim(ctx, tx, key, issue.Generation, token)
		if err != nil || !found {
			return err
		}
		at, ran = run.Phase()
		return nil
	}); err != nil {
		t.Fatalf("read the phase of %s's run on %s: %v", token, key, err)
	}
	return at, ran
}
