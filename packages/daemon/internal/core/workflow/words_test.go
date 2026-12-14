package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The completion route answers these refusals before the fact, so a worker reads the same words from
// the route and from Step.
func TestTheRoutesRefusalsReadTheSameWords(t *testing.T) {
	t.Parallel()
	issue := record.Issue{Key: issueKey, Running: []record.RunningStep{{Phase: phase.Testing, Role: claim.RoleTester}}}
	pr := &record.PullRequest{HeadSHA: "h2"}
	clause := behindClause(true, "h1", "h2", true)
	for _, c := range []struct {
		name, got, want string
	}{
		{"a report of a phase the role does not run",
			notCurrentPhaseWords(Tester, Testing, issueKey),
			intake.NotCurrentPhase(claim.RoleTester, phase.Testing, issueKey).Message},
		{"a report of no step of the plan",
			noStepOfPlanWords(Tester, issueKey),
			intake.NoStepOfPlan(claim.RoleTester, issueKey).Message},
		{"another claim's report on the step",
			notTheStepsWorkerWords("LEG-7/tester-2", Tester, issueKey, cTester),
			intake.StepWorkerFence(issueKey, claim.RoleTester, "LEG-7/tester-2", cTester).Message},
		{"an entry no task carried",
			unraisedEntryWords(issueKey, Tester, Testing, 1, 3),
			intake.EntryFence(issue, phase.Testing, claim.RoleTester, 3, 1, false, "h2", pr, nil).Message},
		{"a behind entry's clause",
			clause,
			intake.BehindEntryClause(true, "h1", pr, true)},
		{"a behind entry's words before the instruction",
			strings.TrimSuffix(staleEntryWords(issueKey, Tester, Testing, 2, 1, clause), StaleEntryInstruction),
			strings.TrimSuffix(intake.StaleEntry(issueKey, claim.RoleTester, phase.Testing, 2, 1, nil, clause).Message, intake.StaleEntryInstruction)},
		{"a late report of a stopped step",
			lateReportWords(issueKey, "a", "the plan changed", 3, Tester),
			intake.LateReportOfStoppedTask(issueKey, "a", "the plan changed", 3, Tester, false).Message},
		{"a retro's completion with no rating",
			ratingRequiredWords(completionOfWords(Retro, issueKey)),
			intake.PlanRatingRequired("this completion of phase retro of LEG-7").Message},
		{"a rating on another completion",
			ratingUnexpectedWords(completionOfWords(Testing, issueKey)),
			intake.PlanRatingUnexpected("this completion of phase testing of LEG-7").Message},
		{"a returnTo below 1",
			invalidReturnToWords(-1),
			intake.InvalidReturnTo(-1).Message},
	} {
		if c.got != c.want {
			t.Errorf("%s: Step's words\n%q\nthe route's\n%q", c.name, c.got, c.want)
		}
	}
}

func TestThePhaseAndRoleWordsAreTheDaemons(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		core Phase
		want phase.Phase
	}{
		{Admitted, phase.Admitted}, {Planning, phase.Planning}, {Implementing, phase.Implementing},
		{Testing, phase.Testing}, {Reviewing, phase.Reviewing}, {StepPhase, phase.Step}, {Accepting, phase.Accepting},
		{Retro, phase.Retro}, {Merging, phase.Merging}, {Verifying, phase.Verifying}, {Done, phase.Done}, {Held, phase.Held},
	} {
		if string(c.core) != string(c.want) {
			t.Errorf("phase %q is spelled %q by internal/phase", c.core, c.want)
		}
	}
	for _, c := range []struct {
		core string
		want claim.Role
	}{
		{Architect, claim.RoleArchitect}, {Planner, claim.RolePlanner}, {Implementer, claim.RoleImplementer},
		{Tester, claim.RoleTester}, {Reviewer, claim.RoleReviewer}, {Merger, claim.RoleMerger},
	} {
		if c.core != string(c.want) {
			t.Errorf("role %q is spelled %q by internal/claim", c.core, c.want)
		}
	}
	for _, p := range phase.All {
		word, writer, _ := phase.Handoff(p)
		gotWord, gotWriter := handoffOf(Phase(p))
		if gotWord != word || gotWriter != string(writer) {
			t.Errorf("phase %s ends with the record %q by %q here, and %q by %q in internal/phase", p, gotWord, gotWriter, word, writer)
		}
	}
}
