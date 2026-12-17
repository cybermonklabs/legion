package workflow

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The CI news of LEGION-208's task keeps three purposes apart: the listener's report of its new
// runs and statuses (runs), a prompt to read Dispatch again when what Dispatch holds of a check at
// the task's head changed (state), and the fix rule's one repair assignment (assignment). These
// tests read the rows' kinds, purposes, receivers, readers and the values they carry, never a
// sentence.

// news is the line of each CI news row of purpose the outbox holds for LEGION-208, sorted:
// `<role>`, then ` <reader>` where the row names one (readerLine), then ` next=<next>` where it
// names what Legion does next.
func (r *fixRig) news(purpose record.CINewsPurpose) []string {
	r.t.Helper()
	var lines []string
	for _, n := range r.newsOf() {
		if n.Purpose != purpose {
			continue
		}
		line := string(roleOf(r.t, n.Role))
		if reader := readerLine(n.Reader); reader != "" {
			line += " " + reader
		}
		if n.Next != record.CINextNone {
			line += " next=" + string(n.Next)
		}
		lines = append(lines, line)
	}
	slices.Sort(lines)
	return lines
}

// reportedRuns is, for each report of LEGION-208, its role and the ids of the runs it carries,
// sorted: `<role> <id>,<id>`.
func (r *fixRig) reportedRuns() []string {
	r.t.Helper()
	var lines []string
	for _, n := range r.newsOf() {
		if n.Purpose != record.CINewsRuns {
			continue
		}
		ids := make([]string, len(n.Runs))
		for i, run := range n.Runs {
			ids[i] = fmt.Sprint(run.ID)
		}
		slices.Sort(ids)
		lines = append(lines, string(roleOf(r.t, n.Role))+" "+fmt.Sprint(ids))
	}
	slices.Sort(lines)
	return lines
}

// delivered takes every CI news row and every role message of LEGION-208 out, as the lanes take a
// row out once it is delivered, so a later read finds only what the next fact writes.
func (r *fixRig) delivered() {
	r.t.Helper()
	if _, err := r.pool.Exec(r.t.Context(), `delete from outbox where issue = $1 and kind in ($2, $3)`, "LEGION-208",
		string(record.OutboxKindCINews), string(record.OutboxKindRoleMessage)); err != nil {
		r.t.Fatalf("take the CI news and the role messages of LEGION-208 out: %v", err)
	}
}

// settles applies the listener's settlement fact as its own event.
func (r *fixRig) settles(fact intake.Fact) {
	r.t.Helper()
	applyRefusingNothing(r.t, r.pool, r.engine, fact)
}

// fixReader is the reader line of fix 1, at the entry it raised.
func (r *fixRig) fixReader() string {
	r.t.Helper()
	return fmt.Sprintf("fix-1@%d", r.latestFix().Entry)
}

// heldState is the state the daemon holds of check at fixHead.
func (r *fixRig) heldState(check string) record.HeldCheckState {
	r.t.Helper()
	var held record.HeadStates
	applyInTx(r.t, r.pool, r.engine, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		held, err = r.engine.store.HeadStates(ctx, tx, "LEGION-208", statesRepo, fixHead)
		return err
	})
	return held.States[check]
}

// testerCompletedAt writes LEGION-208's tester's row completed with its test record naming head,
// as its completion writes it, while the issue stays in testing: the record's check states serial
// among it (record.PhaseRow.StatesSerial), which every tester's completion carries, the serial the
// rig last applied.
func (r *fixRig) testerCompletedAt(head string) {
	r.t.Helper()
	row := roleRowOf(r.t, r.pool, r.engine, "LEGION-208", claim.RoleTester)
	row.Issue, row.Role = "LEGION-208", claim.RoleTester
	serial := r.serial
	row.HandoffRecord, row.HandoffVersion, row.HandoffCommit, row.Summary, row.StatesSerial = "test-record", 1, head, "tested", &serial
	applyInTx(r.t, r.pool, r.engine, func(ctx context.Context, tx pgx.Tx) error { return r.engine.store.PutPhase(ctx, tx, row) })
}

// heldAtTheEnd is LEGION-208's task held before its retro for its CI: its review approved while
// k-ci's job runs at fixHead.
func heldAtTheEnd(t *testing.T) *fixRig {
	t.Helper()
	r := reviewing(t)
	r.ciRunsAtTheEnd()
	r.approves()
	r.assertEndHold(record.HoldForCI)
	r.delivered()
	return r
}

// mergingOn is LEGION-208 on the steps words, each CI check passed at fixHead, at its merge, with
// moves the moves before its review.
func mergingOn(t *testing.T, words []string, moves ...TriggerKind) *fixRig {
	t.Helper()
	r := newFixRig(t, returnEngine(), words, moves...)
	r.at(fixHead, noCIJob("k-unit"), ciPassing("k-ci2"), ciPassing("k-ci"))
	r.move(TriggerReviewApproved, "", record.PhaseRow{})
	r.move(TriggerRetroCompleted, "", record.PhaseRow{})
	assertPhase(t, r.pool, phase.Merging)
	r.delivered()
	return r
}

// rawSuccess is the listener's settlement that k-ci's run succeeded at fixHead, a run whose name
// is the check's.
var rawSuccess = settledRunsAt(fixHead, 1, []record.AttemptRun{{Name: "k-ci", ID: 7}})

// A raw success authorizes nothing: at the end of a task held for its CI while k-ci's job runs,
// the listener's settlement that k-ci succeeded changes no state the daemon holds, ends no hold and
// starts no fix, and assigns nothing: only Dispatch's state of the check decides. Its red is a
// state written from the settlement (reportRuns): the held state then reads yes.
func TestARawSuccessAuthorizesNothing(t *testing.T) {
	t.Parallel()
	t.Run("the held state stands", func(t *testing.T) {
		r := heldAtTheEnd(t)
		before := r.heldState("k-ci")
		r.settles(rawSuccess)
		if after := r.heldState("k-ci"); !sameHeld(before, after) || after.State == stateYes {
			t.Fatalf("k-ci after the raw success = %+v, want the state held before, %+v", after, before)
		}
		r.assertEndHold(record.HoldForCI)
		assertStrings(t, "the fixes", r.fixes(), nil)
		assertStrings(t, "the assignments", r.assignments(), nil)
	})
}

// sameHeld says whether a and b are one held state: its state, reason, CI case and sequence.
func sameHeld(a, b record.HeldCheckState) bool {
	return a.State == b.State && a.Reason == b.Reason && a.CICase == b.CICase && a.Seq == b.Seq
}

// Dispatch's state decides against a raw success: where Dispatch holds k-ci skipped, unreadable,
// or no for a pass and a fail at one commit, the listener's settlement that k-ci succeeded leaves
// the state Dispatch published, and the end stays held as that state holds it (for the fix a
// failure starts, or for CI while the read waits). Its red is a state written from the settlement
// (reportRuns): the held state then reads yes in each case.
func TestDispatchsStateDecidesAgainstARawSuccess(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		state intake.DispatchCheckState
		hold  record.HoldReason
	}{
		{"skipped", inCI(stateOf("k-ci", "no", "skipped", "ci"), "skipped"), record.HoldForFix},
		{"unreadable", inCI(stateOf("k-ci", "unknown", "read_failed", "ci"), "github_unreadable"), record.HoldForCI},
		{"a pass and a fail at one commit", inCI(stateOf("k-ci", "no", "pass_and_fail", "ci", "tester"), "success"), record.HoldForFix},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := heldAtTheEnd(t)
			r.at(fixHead, tc.state)
			r.assertEndHold(tc.hold)
			before := r.heldState("k-ci")
			r.settles(rawSuccess)
			if after := r.heldState("k-ci"); !sameHeld(before, after) {
				t.Fatalf("k-ci after the raw success = %+v, want Dispatch's %+v", after, before)
			}
			r.assertEndHold(tc.hold)
		})
	}
}

// A failed rerun with no state event is reported: run 2 of unit fails again at the head, the
// settlement's text is the text before, and Dispatch publishes no state, yet each receiver gets
// one report carrying run 2 alone. Its red is the text compared first (tellChecks): run 2 is then
// reported to nobody.
func TestARerunThatFailsAgainIsReportedWithNoStateEvent(t *testing.T) {
	t.Parallel()
	rerun := settledRunsAt(fixHead, 2, []record.AttemptRun{{Name: "build", ID: 1}, {Name: "unit", ID: 2}}, "unit")
	t.Run("run 2 is reported", func(t *testing.T) {
		r := reviewing(t)
		r.settles(settledAt(fixHead, 1, "unit"))
		r.delivered()
		r.settles(rerun)
		assertStrings(t, "the reports of run 2", r.reportedRuns(), []string{"architect [2]", "implementer [2]", "reviewer [2]"})
		assertStrings(t, "the prompts", r.news(record.CINewsState), nil)
	})
}

// One settlement gives one row to each receiver: a passing rerun of unit, and a first run at the
// merge, each reach each receiver once as a report, and no role message beside it. Its red is
// main's settlement message kept beside the report (tellChecks): the reviewer then gets two rows of
// one settlement.
func TestOneSettlementGivesOneRowToEachReceiver(t *testing.T) {
	t.Parallel()
	t.Run("a passing rerun", func(t *testing.T) {
		r := reviewing(t)
		r.settles(settledAt(fixHead, 1, "unit"))
		r.delivered()
		r.settles(settledRunsAt(fixHead, 2, []record.AttemptRun{{Name: "build", ID: 1}, {Name: "unit", ID: 2}}))
		assertStrings(t, "the reports of the passing rerun", r.reportedRuns(), []string{"architect [2]", "implementer [2]", "reviewer [2]"})
		for _, role := range []claim.Role{claim.RoleArchitect, claim.RoleImplementer, claim.RoleReviewer} {
			assertStrings(t, "the "+string(role)+"'s role messages", r.told(role), nil)
		}
	})

	t.Run("a first run at the merge", func(t *testing.T) {
		r := mergingOn(t, []string{"implementer", "reviewer"}, TriggerImplementationReady)
		r.settles(settledAt(fixHead, 1))
		assertStrings(t, "the reports at the merge", r.reportedRuns(), []string{"architect [1 1]", "merger [1 1]"})
		for _, role := range []claim.Role{claim.RoleArchitect, claim.RoleMerger} {
			assertStrings(t, "the "+string(role)+"'s role messages", r.told(role), nil)
		}
	})
}

// mixedSettlement is a settlement at fixHead of three runs: unit, the fix's failed job, lint, a
// failed job no check names, and build, a required job that succeeded.
var mixedSettlement = settledRunsAt(fixHead, 1, []record.AttemptRun{{Name: "unit", ID: 1}, {Name: "lint", ID: 2}, {Name: "build", ID: 3}}, "unit", "lint")

// A mixed settlement reaches each receiver whole: beside a running fix, the fix's failure, a
// failure no check names and a success each reach each receiver in one report, with no run mapped
// to a check, and a fix that names no job (still reading it, or its read failed) holds nothing
// back. Its reds are the settlement dropped while a fix is open, and the report waiting for the
// fix's job (reportRuns): nobody then gets it.
func TestAMixedSettlementReachesEachReceiverWhole(t *testing.T) {
	t.Parallel()
	whole := []string{"architect [1 2 3]", "implementer [1 2 3]", "reviewer [1 2 3]"}
	t.Run("beside a running fix", func(t *testing.T) {
		r := startedFix(t, intake.FixJobRead{Name: "unit", URL: fixPage})
		r.delivered()
		r.settles(mixedSettlement)
		assertStrings(t, "the reports beside the fix", r.reportedRuns(), whole)
		assertStrings(t, "the reports' readers", r.news(record.CINewsRuns), []string{"architect next=fix-runs",
			"implementer " + r.fixReader() + " next=fix-runs", "reviewer " + r.stepReader(claim.RoleReviewer, phase.Reviewing) + " next=fix-runs"})
	})

	for _, tc := range []struct {
		name  string
		start func(r *fixRig)
	}{
		{"a fix still reading its job", func(r *fixRig) {}},
		{"a fix whose read found no job", func(r *fixRig) { r.readJob(intake.FixJobRead{ReadFailed: "no run of the check at the head"}) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := reviewing(t)
			r.fails(fixHead, "k-ci")
			tc.start(r)
			r.delivered()
			r.settles(mixedSettlement)
			assertStrings(t, "the reports beside "+tc.name, r.reportedRuns(), whole)
		})
	}
}

// The same runs are reported once: the settlement delivered again under its fact id, again under
// a new fact id, and afresh at a later generation with the same runs, each reports nothing more.
// Its red is the runs the record held before the settlement thrown away (reportRuns): the
// settlement afresh is then reported a second time.
func TestTheSameRunsAreReportedOnce(t *testing.T) {
	t.Parallel()
	afresh := settledRunsAt(fixHead, 2, []record.AttemptRun{{Name: "build", ID: 1}, {Name: "unit", ID: 1}}, "unit")
	reported := []string{"architect [1 1]", "implementer [1 1]", "reviewer [1 1]"}
	t.Run("once", func(t *testing.T) {
		r := reviewing(t)
		apply := applyFacts(t, r.pool, r.engine)
		apply("settled", settledAt(fixHead, 1, "unit"))
		assertStrings(t, "the reports of the settlement", r.reportedRuns(), reported)
		apply("settled", settledAt(fixHead, 1, "unit"))
		apply("settled-again", settledAt(fixHead, 1, "unit"))
		apply("settled-afresh", afresh)
		assertStrings(t, "the reports after the same runs again", r.reportedRuns(), reported)
	})
}

// A settlement whose only change is skipped runs, beside a newer run of a check that keeps the word
// success, is reported to nobody on a task that takes a fix, as it is told to nobody on any other
// task (tellChecks): every review starts a Large PR lanes run whose jobs skip, and every title edit
// runs pr-title again. The first settlement at fixHead is reported; the second, which adds the
// lanes' two skipped runs and a newer pr-title run that stays success, writes no CI news row; and
// the third, which adds a newer failed run of build, is reported. Its red is the guard taken out of
// tellChecks: the second settlement is then reported to each receiver.
func TestASettlementOfSkippedRunsAloneIsReportedToNobody(t *testing.T) {
	t.Parallel()
	r := reviewing(t)
	r.settles(settledRunsAt(fixHead, 1, []record.AttemptRun{wordedRun("build", 1, "success"), wordedRun("pr-title", 2, "success")}))
	assertStrings(t, "the reports of the first settlement", r.reportedRuns(), []string{"architect [1 2]", "implementer [1 2]", "reviewer [1 2]"})
	r.delivered()
	lanes := []record.AttemptRun{skippedRun(laneLead, 4), skippedRun(laneHold, 5)}
	r.settles(settledRunsAt(fixHead, 2, append([]record.AttemptRun{wordedRun("build", 1, "success"), wordedRun("pr-title", 3, "success")}, lanes...)))
	assertStrings(t, "the CI news of the skipped runs", r.receivers(record.CINewsRuns), nil)
	r.settles(settledRunsAt(fixHead, 3, append([]record.AttemptRun{wordedRun("build", 6, "failure"), wordedRun("pr-title", 3, "success")}, lanes...), "build"))
	assertStrings(t, "the reports of the failed run", r.reportedRuns(), []string{"architect [6]", "implementer [6]", "reviewer [6]"})
}

// skippedBesideSucceeded is the listener's settlement at fixHead of four runs, as intake's decoder
// reads them, interleaved in name order: build and lint, which GitHub concluded success, and
// envoy-go and pi-envoy, which it concluded skipped.
var skippedBesideSucceeded = settledRunsAt(fixHead, 1, []record.AttemptRun{wordedRun("build", 1, "success"),
	skippedRun("envoy-go", 2), wordedRun("lint", 3, "success"), skippedRun("pi-envoy", 4)})

// passWords are the words no report names a skipped run by: GitHub's word for a run that
// succeeded, the daemon's conclusion of one (record.RunSucceeded), and a pass.
var passWords = []string{"success", string(record.RunSucceeded), "passed"}

// reportedWord is the word body, a report's (runsBody), names run by in the run's own clause,
// `CI run "<name>" <id> <word>`, read to the comma or the full stop that ends that clause, so no
// word of another run's clause or of the sentences after the runs is read. It fails t unless body
// holds that clause once, and ended.
func reportedWord(t *testing.T, body string, run record.CIRun) string {
	t.Helper()
	opening := fmt.Sprintf("CI run %s %d ", strconv.Quote(run.Name), run.ID)
	if n := strings.Count(body, opening); n != 1 {
		t.Fatalf("the report %q opens %d clauses of run %q %d, want one", body, n, run.Name, run.ID)
	}
	_, clause, _ := strings.Cut(body, opening)
	end := strings.IndexAny(clause, ",.")
	if end < 0 {
		t.Fatalf("the report %q never ends the clause of run %q %d", body, run.Name, run.ID)
	}
	return clause[:end]
}

// The CI news names a skipped run skipped beside a succeeded one: one settlement at fixHead of runs
// GitHub concluded success and runs it concluded skipped, interleaved in name order, gives each
// receiver one report, beside a running review and at the end hold, whose runs and whose body name
// each skipped run skipped and each succeeded run success, in that one report, and no skipped run
// success, succeeded or passed: a skipped check ran nothing on the head, and its reader must not
// take it for a pass. Its red is a skipped run given the word success (shownAs): each report then
// names envoy-go and pi-envoy success.
func TestTheCINewsNamesASkippedRunSkippedBesideASucceededOne(t *testing.T) {
	t.Parallel()
	named := []record.CIRun{
		{Name: "build", ID: 1, Head: fixHead, Conclusion: "success"},
		{Name: "envoy-go", ID: 2, Head: fixHead, Conclusion: "skipped"},
		{Name: "lint", ID: 3, Head: fixHead, Conclusion: "success"},
		{Name: "pi-envoy", ID: 4, Head: fixHead, Conclusion: "skipped"},
	}
	for _, tc := range []struct {
		name      string
		rig       func(t *testing.T) *fixRig
		receivers []string
	}{
		{"beside a running review", reviewing, []string{"architect", "implementer", "reviewer"}},
		{"at the end hold", heldAtTheEnd, []string{"architect", "implementer"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := tc.rig(t)
			r.delivered()
			r.settles(skippedBesideSucceeded)
			assertStrings(t, "the reports' receivers", r.receivers(record.CINewsRuns), tc.receivers)
			for _, n := range r.newsOf() {
				if n.Purpose != record.CINewsRuns {
					continue
				}
				role := roleOf(t, n.Role)
				if len(n.Runs) != len(named) {
					t.Fatalf("the %s's report carries the runs %+v, want %+v", role, n.Runs, named)
				}
				for i, run := range named {
					if got := n.Runs[i]; got != run {
						t.Errorf("the %s's report carries run %q %d as %+v, want %q", role, run.Name, run.ID, got, run.Conclusion)
					}
					word := reportedWord(t, n.Body, run)
					switch {
					case run.Conclusion == "skipped" && slices.Contains(passWords, word):
						t.Errorf("the %s's report names the skipped run %q %d %q, a pass: %q", role, run.Name, run.ID, word, n.Body)
					case word != run.Conclusion:
						t.Errorf("the %s's report names run %q %d %q, want %q: %q", role, run.Name, run.ID, word, run.Conclusion, n.Body)
					}
				}
			}
		})
	}
}

// acceptedChangeCases is the table every rule of an accepted change of a check's state is held
// to: the store's answer and what it held before, the state written, and whether that is a change.
var acceptedChangeCases = []struct {
	name          string
	written, held bool
	before, after record.HeldCheckState
	want          bool
}{
	{"a first state", true, false, record.HeldCheckState{}, record.HeldCheckState{State: "yes", Roles: []string{"tester"}, Seq: 1}, true},
	{"a lower sequence the store refused", false, true, record.HeldCheckState{State: "yes", Seq: 4}, record.HeldCheckState{State: "no", Reason: "fail", Seq: 3}, false},
	{"the same content at a higher sequence", true, true, record.HeldCheckState{State: "yes", Roles: []string{"tester"}, Seq: 1},
		record.HeldCheckState{State: "yes", Roles: []string{"tester"}, Seq: 2}, false},
	{"yes then no", true, true, record.HeldCheckState{State: "yes", Seq: 2}, record.HeldCheckState{State: "no", Reason: "fail", Seq: 3}, true},
	{"no then yes again", true, true, record.HeldCheckState{State: "no", Reason: "fail", Seq: 3}, record.HeldCheckState{State: "yes", Seq: 4}, true},
	{"a change of reason", true, true, record.HeldCheckState{State: "no", Reason: "fail", Seq: 1}, record.HeldCheckState{State: "no", Reason: "read_failed", Seq: 2}, true},
	{"a change of CI case", true, true, record.HeldCheckState{State: "no", Reason: reasonNoResult, CICase: record.CINotCompleted, Seq: 1},
		record.HeldCheckState{State: "no", Reason: reasonNoResult, CICase: "absent", Seq: 2}, true},
	{"a change of roles", true, true, record.HeldCheckState{State: "yes", Roles: []string{"tester"}, Seq: 1},
		record.HeldCheckState{State: "yes", Roles: []string{"tester", "reviewer"}, Seq: 2}, true},
	{"the same roles in another order", true, true, record.HeldCheckState{State: "yes", Roles: []string{"reviewer", "tester"}, Seq: 1},
		record.HeldCheckState{State: "yes", Roles: []string{"tester", "reviewer"}, Seq: 2}, false},
}

// Only an accepted change of state prompts. The rule (acceptedChange) is a pure function held to a
// table of a lower sequence, the same content at a higher one, yes then no then yes, and a change
// of reason, CI case or roles; each broken copy of it (the store's answer ignored, the answer
// alone compared, one key for ever) fails the table, which the subtests assert. Through the
// engine, each event of that table gives the reviewer one prompt where it is a change and none
// where it is not.
func TestOnlyAnAcceptedChangeOfStatePrompts(t *testing.T) {
	t.Parallel()
	type rule func(written, held bool, before, after record.HeldCheckState) bool
	misses := func(change rule) []string {
		var missed []string
		for _, tc := range acceptedChangeCases {
			if change(tc.written, tc.held, tc.before, tc.after) != tc.want {
				missed = append(missed, tc.name)
			}
		}
		return missed
	}
	t.Run("the rule holds to the table", func(t *testing.T) {
		assertStrings(t, "the cases acceptedChange misses", misses(acceptedChange), nil)
	})
	for name, broken := range map[string]rule{
		"the store's answer ignored": func(_, held bool, before, after record.HeldCheckState) bool {
			return acceptedChange(true, held, before, after)
		},
		"the answer alone compared": func(written, _ bool, _, _ record.HeldCheckState) bool { return written },
		"one key for ever":          func(written, held bool, _, _ record.HeldCheckState) bool { return written && !held },
	} {
		t.Run("the control: "+name+" fails the table", func(t *testing.T) {
			if missed := misses(broken); len(missed) == 0 {
				t.Fatalf("the rule with %s holds to the whole table, want a case it misses", name)
			}
		})
	}

	t.Run("through the engine", func(t *testing.T) {
		r := reviewing(t)
		reviewer := []string{"reviewer " + r.stepReader(claim.RoleReviewer, phase.Reviewing)}
		for _, step := range []struct {
			name   string
			serial int64
			state  intake.DispatchCheckState
			want   []string
		}{
			{"a first state", 10, stateOf("k-unit", stateYes, "", "tester"), reviewer},
			{"the same content at a higher sequence", 20, stateOf("k-unit", stateYes, "", "tester"), nil},
			{"yes then no", 30, stateOf("k-unit", "no", "fail", "tester"), reviewer},
			{"a lower sequence", 25, stateOf("k-unit", stateYes, "", "tester"), nil},
			{"no then yes again", 40, stateOf("k-unit", stateYes, "", "tester"), reviewer},
			{"a change of roles", 50, stateOf("k-unit", stateYes, "", "tester", "reviewer"), reviewer},
			{"a change of reason", 60, stateOf("k-unit", "no", "fail", "tester"), reviewer},
			{"a change of reason again", 70, stateOf("k-unit", "no", "read_failed", "tester"), reviewer},
			{"a first CI state", 80, jobRunning("k-ci2"), reviewer},
			{"a change of CI case", 90, inCI(stateOf("k-ci2", "no", reasonNoResult, "ci"), "absent"), reviewer},
		} {
			applyStates(t, r.pool, r.engine, "LEGION-208", statesRepo, fixHead, step.serial, ofSet(step.state, fixChecks...))
			assertStrings(t, "the prompts after "+step.name, r.news(record.CINewsState), step.want)
			r.delivered()
		}
	})
}

// A state at a former head prompts nobody: Dispatch keeps publishing states at a head the pull
// request has left, and the prompt is of the task's head alone; the same state at the head prompts
// the reviewer. Its red is the head fence taken out of promptReaders: the former head's state then
// prompts the reviewer.
func TestAStateAtAFormerHeadPromptsNobody(t *testing.T) {
	t.Parallel()
	t.Run("nobody at a former head", func(t *testing.T) {
		r := reviewing(t)
		r.at(leftHead, ciPassing("k-ci"))
		assertStrings(t, "the prompts of a former head", r.news(record.CINewsState), nil)
		r.at(fixHead, ciPassing("k-ci"))
		assertStrings(t, "the prompts of the head", r.news(record.CINewsState), []string{"reviewer " + r.stepReader(claim.RoleReviewer, phase.Reviewing)})
	})
}

// A step that starts between the two sources misses nothing: the listener's settlement comes
// while the implementer works, the review starts, and then Dispatch's state changes: the prompt
// goes to the reviewer, the reader when the state changed. Its red is the readers chosen at the
// settlement only (reportRuns, promptReaders): the prompt then goes to the implementer and the
// reviewer misses it.
func TestAStepThatStartsBetweenTheSourcesMissesNothing(t *testing.T) {
	t.Parallel()
	between := func(t *testing.T) *fixRig {
		r := newFixRig(t, returnEngine(), []string{"implementer", "reviewer"})
		r.settles(settledAt(fixHead, 1))
		r.move(TriggerImplementationReady, "", record.PhaseRow{})
		assertPhase(t, r.pool, phase.Reviewing)
		r.delivered()
		r.at(fixHead, ciPassing("k-ci"))
		return r
	}
	t.Run("the reviewer is prompted", func(t *testing.T) {
		r := between(t)
		assertStrings(t, "the prompts", r.news(record.CINewsState), []string{"reviewer " + r.stepReader(claim.RoleReviewer, phase.Reviewing)})
	})
}

// An end hold prompts no retro that was never made: the task held before its retro for its CI
// runs no step, so a change of what Dispatch holds there prompts nobody; the hold's own release
// decides. Its red is the readers chosen as the report's receivers (ciReaders): the retro's
// implementer is then prompted.
func TestAnEndHoldPromptsNoRetroThatWasNeverMade(t *testing.T) {
	t.Parallel()
	absent := inCI(stateOf("k-ci", "no", reasonNoResult, "ci"), "absent")
	t.Run("nobody is prompted", func(t *testing.T) {
		r := heldAtTheEnd(t)
		r.at(fixHead, absent)
		r.assertEndHold(record.HoldForCI)
		assertStrings(t, "the prompts at the end hold", r.news(record.CINewsState), nil)
	})
}

// A failure at the merge reaches the merger and starts no fix: its failure is the merger's, the
// merger, which runs the merge, is prompted to read Dispatch, and nothing is assigned, on a task
// with an implementation step and on one with none. Its red is a fix started in merging
// (fixFailure): the same failure then opens a fix.
func TestAFailureAtTheMergeReachesTheMergerAndStartsNoFix(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		words []string
		moves []TriggerKind
	}{
		{"a task with an implementation step", []string{"implementer", "reviewer"}, []TriggerKind{TriggerImplementationReady}},
		{"a task with no implementation step", []string{"tester", "reviewer"}, []TriggerKind{TriggerTesterPassed}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := mergingOn(t, tc.words, tc.moves...)
			r.fails(fixHead, "k-ci")
			assertStrings(t, "the fixes", r.fixes(), nil)
			assertStrings(t, "the failures", r.failures(), []string{failureOf("k-ci", "merger", 0)})
			assertStrings(t, "the prompts", r.news(record.CINewsState), []string{"merger " + r.stepReader(claim.RoleMerger, phase.Merging)})
			assertStrings(t, "the assignments", r.assignments(), nil)
		})
	}
}

// The report goes to main's receivers: the owner, the role of the step the issue stands in and the
// implementer, each once by its token; the owner once at acceptance, where it runs the step; the
// retro's implementer once; and no implementer in merging. Each receiver that is a current reader
// names its work. Its red is the implementer told in merging too (ciReceivers): the implementer then
// gets a report there.
func TestTheReportGoesToMainsReceivers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		rig  func(t *testing.T) *fixRig
		want func(r *fixRig) []string
	}{
		{"in review", reviewing, func(r *fixRig) []string {
			return []string{"architect", "implementer", "reviewer " + r.stepReader(claim.RoleReviewer, phase.Reviewing)}
		}},
		{"at acceptance", func(t *testing.T) *fixRig {
			r := newFixRig(t, returnEngine(), []string{"implementer", "reviewer", "acceptance:owner"}, TriggerImplementationReady)
			r.approves()
			assertPhase(t, r.pool, phase.Accepting)
			return r
		}, func(r *fixRig) []string { return []string{"architect accepting@0", "implementer"} }},
		{"at the retro", func(t *testing.T) *fixRig {
			r := newFixRig(t, returnEngine(), []string{"implementer", "reviewer"}, TriggerImplementationReady)
			r.at(fixHead, noCIJob("k-unit"), ciPassing("k-ci2"), ciPassing("k-ci"))
			r.move(TriggerReviewApproved, "", record.PhaseRow{})
			assertPhase(t, r.pool, phase.Retro)
			return r
		}, func(r *fixRig) []string {
			return []string{"architect", "implementer " + r.stepReader(claim.RoleImplementer, phase.Retro)}
		}},
		{"at the merge", func(t *testing.T) *fixRig {
			return mergingOn(t, []string{"implementer", "reviewer"}, TriggerImplementationReady)
		}, func(r *fixRig) []string {
			return []string{"architect", "merger " + r.stepReader(claim.RoleMerger, phase.Merging)}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := tc.rig(t)
			r.delivered()
			r.settles(settledAt(fixHead, 1, "unit"))
			assertStrings(t, "the reports' receivers", r.news(record.CINewsRuns), tc.want(r))
		})
	}
}

// actsNext is one case of Legion acting next for LEGION-208's task when a settlement comes: the
// rig, and the reports each receiver gets, by role, reader and next act.
type actsNext struct {
	name string
	rig  func(t *testing.T) *fixRig
	want func(r *fixRig, fixesCI bool) []string
}

// heldForTheFixFromReview is LEGION-208 held for its fix from reviewing: k-ci failed at fixHead
// while the review ran, fix 1 runs, and the review requested changes, whose report the fix holds.
func heldForTheFixFromReview(t *testing.T) *fixRig {
	t.Helper()
	r := startedFix(t, intake.FixJobRead{Name: "unit", URL: fixPage})
	r.move(TriggerReviewRejected, "", r.reviewerReported())
	r.assertHeldForTheFix(phase.Reviewing)
	return r
}

// testedOffHead is LEGION-208 in testing with its tester completed at headTwo, a head no pull
// request heads and that holds no set, while the pull request stands at fixHead.
func testedOffHead(t *testing.T) *fixRig {
	t.Helper()
	r := newFixRig(t, returnEngine(), []string{"implementer", "tester", "reviewer"}, TriggerImplementationReady)
	assertPhase(t, r.pool, phase.Testing)
	r.testerCompletedAt(headTwo)
	return r
}

// readerIf is " "+reader where the task takes a fix, the only task whose reports name a reader,
// and "" otherwise.
func readerIf(fixesCI bool, reader string) string {
	if !fixesCI {
		return ""
	}
	return " " + reader
}

// actsNextCases are the cases of TestASettlementWhileLegionActsNextNamesItsActAndNoOther.
var actsNextCases = []actsNext{
	{"held at the end for CI", func(t *testing.T) *fixRig {
		r := reviewing(t)
		r.ciRunsAtTheEnd()
		r.approves()
		r.assertEndHold(record.HoldForCI)
		return r
	}, func(r *fixRig, _ bool) []string {
		return []string{"architect next=end-hold-ci", "implementer next=end-hold-ci"}
	}},
	{"held at the end for fix 1", runningAtTheEnd, func(r *fixRig, fixesCI bool) []string {
		return []string{"architect next=end-hold-fix", "implementer" + readerIf(fixesCI, "fix-1@2") + " next=fix-runs"}
	}},
	{"held for fix 1 from the review", heldForTheFixFromReview, func(r *fixRig, fixesCI bool) []string {
		return []string{"architect next=fix-runs", "implementer" + readerIf(fixesCI, r.fixReader()) + " next=fix-runs", "reviewer next=fix-runs"}
	}},
	{"tested at a head of no pull request", testedOffHead, func(r *fixRig, _ bool) []string {
		return []string{"architect next=testing-move", "implementer next=testing-move", "tester next=testing-move"}
	}},
}

// A settlement while Legion itself acts next names that act, for each receiver, on a task that
// takes a fix and on one that takes none: held at the end for CI (end-hold-ci); held at the end for
// fix 1, where the implementer, which runs the fix, has fix-runs and the owner end-hold-fix; held
// for fix 1 from the review (a hold beside the fix), where every receiver has fix-runs; and in
// testing, with the tester completed at a head no pull request heads and that holds no set, where
// the row names the pull request's head and the tested head. Its reds (ciNext): with no read of
// what Legion does next no row names an act, and a task that takes no fix gets main's role message;
// with the act read from a hold for the fix alone the fix's own row and the rows beside the hold
// from the review name end-hold-fix; and with no tested head read the row names none.
func TestASettlementWhileLegionActsNextNamesItsActAndNoOther(t *testing.T) {
	t.Parallel()
	// These rows test settlement consumers of stored hold/mark combinations, not creation
	// with fixes off: some of these holds cannot be created under the off configuration.
	settle := func(r *fixRig, fixesCI bool) {
		if !fixesCI {
			r.releaseBefore()
		}
		r.delivered()
		r.settles(settledAt(fixHead, 1, "unit"))
	}
	for _, tc := range actsNextCases {
		for _, fixesCI := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, fixes_ci %t", tc.name, fixesCI), func(t *testing.T) {
				r := tc.rig(t)
				settle(r, fixesCI)
				assertStrings(t, "the reports", r.news(record.CINewsRuns), tc.want(r, fixesCI))
				for _, role := range newsRoles {
					assertStrings(t, "the "+string(role)+"'s role messages", r.told(role), nil)
				}
				if task := taskOf(t, r.pool, r.engine, "LEGION-208"); task.FixesCI != fixesCI {
					t.Fatalf("task a of LEGION-208 reads fixes_ci %t, want %t", task.FixesCI, fixesCI)
				}
			})
		}
	}

	t.Run("the reports name the tested head", func(t *testing.T) {
		r := testedOffHead(t)
		settle(r, true)
		for _, n := range r.newsOf() {
			if n.Purpose == record.CINewsRuns && (n.Head != fixHead || n.Tested != headTwo) {
				t.Fatalf("the report %+v names head %q and tested head %q, want %q and %q", n, n.Head, n.Tested, fixHead, headTwo)
			}
		}
		if task := taskOf(t, r.pool, r.engine, "LEGION-208"); !task.FixesCI {
			t.Fatalf("task a of LEGION-208 reads fixes_ci false, want true: the reports are of a run that takes a fix")
		}
	})
}

// Ten checks of one run changing before the prompt is delivered give the reviewer one prompt,
// holding each check's state and the head's set. Its red is the join taken out of promptReaders:
// they then give ten.
func TestTenChecksOfOneRunGiveOneWaitingPrompt(t *testing.T) {
	t.Parallel()
	checks := make([]string, 10)
	for i := range checks {
		checks[i] = fmt.Sprintf("k-ci-%d", i)
	}
	tenChanges := func(r *fixRig) {
		for i, check := range checks {
			applyStates(r.t, r.pool, r.engine, "LEGION-208", statesRepo, fixHead, int64(100+i), ofSet(ciPassing(check), checks...))
		}
	}
	t.Run("one prompt", func(t *testing.T) {
		r := reviewing(t)
		tenChanges(r)
		prompts := r.newsOf()
		if len(prompts) != 1 || prompts[0].Purpose != record.CINewsState || len(prompts[0].States) != 10 ||
			prompts[0].Checks == nil || !slices.Equal(*prompts[0].Checks, checks) {
			t.Fatalf("the prompts of ten checks = %+v, want one holding ten states and the head's set", prompts)
		}
	})
}

// The settlement's wake names what Legion does next: a released tester in testing, its row
// completed, on a task that takes no fix, and a settlement whose runs all succeeded: the
// settlement wakes the tester once, and the tester's report of that settlement names testing-move,
// the act its wake's detail is built from too. Its red is no read of the next act (ciNext): the
// wake then stands and the tester gets no report naming testing-move, since main tells no role this
// settlement woke.
func TestTheSettlementWakeNamesWhatLegionDoesNext(t *testing.T) {
	t.Parallel()
	woken := func(t *testing.T) *fixRig {
		engine := returnEngine()
		engine.cfg.FixesCI = new(false)
		r := newFixRig(t, engine, []string{"implementer", "tester", "reviewer"}, TriggerImplementationReady)
		r.testerCompletedAt(fixHead)
		r.engine.cfg.Pods = wakePods(t, r.pool)
		r.releasedBesideTheFix(claim.RoleTester)
		r.settles(settledAt(fixHead, 1))
		resumes := wakeResumes(t, r.pool)
		if len(resumes) != 1 || resumes[0] != [2]string{string(claim.RoleTester), pods.WakeChecks} {
			t.Fatalf("pod resumes = %v, want the tester's settlement wake alone", resumes)
		}
		return r
	}
	t.Run("the tester's report names testing-move", func(t *testing.T) {
		r := woken(t)
		if reports := r.news(record.CINewsRuns); !slices.Contains(reports, "tester next=testing-move") {
			t.Fatalf("the reports = %q, want the tester's naming testing-move", reports)
		}
	})
}

// An issue at admitted, the phase RoleFor answers the architect for, has no current reader of its
// task's CI news: the architect works the tree's design there, no step of the task, so no prompt
// to read Dispatch and no report names it a step's reader, whatever entry its phases row holds. The
// owner reads only as the reader of its own acceptance. The control: the same issue in accepting
// has the owner as its one reader, of the acceptance, with no entry.
func TestAnIssueAtAdmittedHasNoReaderOfItsCINews(t *testing.T) {
	t.Parallel()
	readersAt := func(t *testing.T, at phase.Phase) []string {
		t.Helper()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, at)
		seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer", "acceptance:owner")
		firstPlan(t, pool, engine, root.Key)
		seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleArchitect, Claim: "architect-claim", Entry: 2, EntryTask: "Take the tree up."})
		var lines []string
		onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
			s, err := firstScope(ctx, tx, engine, issue)
			if err != nil {
				return err
			}
			readers, err := engine.ciReaders(ctx, tx, s.issue, s.walk)
			for _, reader := range readers {
				lines = append(lines, string(reader.role)+" "+reader.issue+" "+readerLine(&reader.reader))
			}
			return err
		})
		return lines
	}
	assertStrings(t, "the readers at admitted", readersAt(t, phase.Admitted), nil)
	assertStrings(t, "the readers in accepting", readersAt(t, phase.Accepting), []string{"architect LEGION-208 accepting@0"})
}

// fixEnds is the fix's own completion at end, the head the pull request stands at then.
func (r *fixRig) fixEnds(end string) {
	r.t.Helper()
	r.pushed(end)
	if result := r.apply("fix-done", fixCompletion(end)); result.Refusal != nil {
		r.t.Fatalf("the fix's completion was refused: %+v", result.Refusal)
	}
}

// fixAtTheEnd is LEGION-208 reviewing on `implementer tester reviewer` with fix 1 for k-ci at
// fixHead running, whose review approved: the task held for its fix at its end.
func fixAtTheEnd(t *testing.T, engine *Engine) *fixRig {
	t.Helper()
	r := newFixRig(t, engine, []string{"implementer", "tester", "reviewer"}, TriggerImplementationReady, TriggerTesterPassed)
	r.fails(fixHead, "k-ci")
	r.readJob(intake.FixJobRead{Name: "unit", URL: fixPage})
	r.reviewedX()
	r.move(TriggerReviewApproved, "", reviewReport("approved"))
	r.assertEndHold(record.HoldForFix)
	return r
}

// reviewedX writes on the reviewer's row that its own review read X, as the review App review of
// the reviewer's session leaves it (record.PhaseRow.ReviewedHead): the review of a step that
// started at X, beside the fix.
func (r *fixRig) reviewedX() {
	r.t.Helper()
	row := roleRowOf(r.t, r.pool, r.engine, "LEGION-208", claim.RoleReviewer)
	row.Issue, row.Role, row.ReviewedHead = "LEGION-208", claim.RoleReviewer, fixHead
	applyInTx(r.t, r.pool, r.engine, func(ctx context.Context, tx pgx.Tx) error { return r.engine.store.PutPhase(ctx, tx, row) })
}

// nextStart applies trigger and answers the start of role it makes: the latest start of role the
// outbox holds for LEGION-208, in at, of the entry after the one role's run held before
// (roleEntryOf: a phase worker's entry is its run's). The test fails where there is none.
func (r *fixRig) nextStart(trigger TriggerKind, role claim.Role, at phase.Phase) record.SuperviseRequest {
	r.t.Helper()
	entry := roleEntryOf(r.t, r.pool, r.engine, "LEGION-208", role).Entry.Entry
	r.move(trigger, "", record.PhaseRow{})
	starts := r.startsOf(role)
	if len(starts) == 0 || starts[len(starts)-1].Phase != at || starts[len(starts)-1].Entry != entry+1 {
		r.t.Fatalf("the %s's starts after %s = %+v, want the latest in %s of entry %d", role, trigger, starts, at, entry+1)
	}
	return starts[len(starts)-1]
}

// engineClocks is each clock these tests run the engine on: one that does not advance (stepClock,
// the clock of every fix rig), one that steps back, and one that advances.
var engineClocks = []struct {
	name string
	set  func(*Engine)
}{
	{"a clock that does not advance", func(*Engine) {}},
	{"a clock that steps back at each read", steppingBackClock},
	{"a clock that advances", tickingClock},
}

// moveToOf is the head the newest start of role the outbox holds for LEGION-208 moves the task's
// working copy to, a fix's starts left out; the test fails where the outbox holds none.
func (r *fixRig) moveToOf(role claim.Role) string {
	r.t.Helper()
	starts := r.startsOf(role)
	if len(starts) == 0 {
		r.t.Fatalf("the outbox holds no start of the %s", role)
	}
	return starts[len(starts)-1].MoveTo
}

// releasedBesideTheFix records role's claim of LEGION-208 as a release leaves it: suspended as
// `released`, serving generation 1.
func (r *fixRig) releasedBesideTheFix(role claim.Role) {
	r.t.Helper()
	if _, err := r.pool.Exec(r.t.Context(), `insert into claims (token, project, tree, issue, role, generation,
		session, session_file, state, suspended_by, serving_generation, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, $2, 'LEGION-208', 'LEGION-208', $3, 1, $4, '', 'suspended', 'released', 1, 0, 0, 0, 0)`,
		string(wakeToken(r.t, role)), wakeProjectToken(r.t), string(role), "session-"+string(role)); err != nil {
		r.t.Fatalf("seed the released %s: %v", role, err)
	}
}

// reviewEndCommit is the end commit of the record of the review step's first run, the task's third
// step; the test fails where no end was written.
func (r *fixRig) reviewEndCommit() string {
	r.t.Helper()
	_, end := runRecords(r.t, r.pool, 3, 1)
	if end == nil {
		r.t.Fatalf("LEGION-208's records hold no end of the review step's run")
	}
	return commitOf(end.EndCommit)
}

// steppingBackClock makes engine's clock step back a second at each read, from an hour after
// stepClock, so each write the test makes through it is earlier than the one before, and later
// than every write made before it.
func steppingBackClock(engine *Engine) {
	at := stepClock.Add(time.Hour)
	engine.cfg.Clock = func() time.Time {
		at = at.Add(-time.Second)
		return at
	}
	movingClocks.Store(engine, true)
}

// tickingClock makes engine's clock move on a second at each read, from an hour after stepClock,
// so each write the test makes through it is later than the one before.
func tickingClock(engine *Engine) {
	at := stepClock.Add(time.Hour)
	engine.cfg.Clock = func() time.Time {
		at = at.Add(time.Second)
		return at
	}
	movingClocks.Store(engine, true)
}

// movingClocks is each engine a test gave a clock that moves at each read (steppingBackClock,
// tickingClock): such a clock reads no one instant, so a moment it stamped is known only to be set
// (fixRig.holdSince).
var movingClocks sync.Map
