package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/steprecord"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

func ratedAs(rating *record.PlanRating, score int, reason string) bool {
	return rating != nil && *rating == (record.PlanRating{Rating: score, Reason: reason})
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

func TestARatingIsOneToFiveWithAReason(t *testing.T) {
	t.Parallel()
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	implementer, _ := newRetroAfterCloseClaim(t, h)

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
		rater, run := newRetroAfterCloseClaimOf(t, h, key)
		completion(t, h.complete(HandoffCompleteRequest{GrantID: rater.grant(t), Summary: "retro done", Commit: "c0ffee",
			PlanRating: new(taken.rating), PlanReason: new(taken.reason)}))
		if report := lastRetroReport(t, facts); report.Issue != key || report.Generation != run || !ratedAs(report.PlanRating, taken.rating, taken.reason) {
			t.Fatalf("the retro's report is %s's of run %d, rated %t, want %s's of run %d carrying the rating %d with its reason of %d bytes",
				report.Issue, report.Generation, report.PlanRating != nil, key, run, taken.rating, len(taken.reason))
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
	})

	t.Run("both members null in the retro", func(t *testing.T) {
		h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
		implementer, run := newRetroAfterCloseClaim(t, h)
		completion(t, h.completeRaw(implementer.grant(t), `,"summary":"done","commit":"c0ffee","planRating":null,"planReason":null`))
		if report := lastRetroReport(t, facts); report.Generation != run || report.PlanRating != nil {
			t.Fatalf("the retro's report writing both members null was taken as %+v, want the report of run %d with no rating", report, run)
		}
	})

	t.Run("in the retro", func(t *testing.T) {
		h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
		implementer, _ := newRetroAfterCloseClaim(t, h)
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

			grant := implementer.grant(t)
			completion(t, h.complete(HandoffCompleteRequest{GrantID: grant, Summary: "the retro of the run", Commit: headSHA}))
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

			refused(t, h.complete(retroReportBy(grant)), http.StatusConflict, "HANDOFF_ALREADY_RECORDED")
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
		implementer, _ := newRetroAfterCloseClaimOf(t, h, key)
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
			report := lastRetroReport(t, facts)
			if len(facts.recorded()) != before+1 || report.Issue != key || c.PlanRating == nil || c.PlanReason == nil || !ratedAs(report.PlanRating, *c.PlanRating, *c.PlanReason) {
				t.Fatalf("%s was taken with the retro report %+v, want one new report of %s carrying the rating and the reason as sent", c.Name, report, key)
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
