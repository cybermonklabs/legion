// packages/envoy/internal/cipher/judge/judge_write_test.go
// On the judge's write path: what a run logs and writes when its approval or its refusal does not
// answer — the broker stopping under it, a COMMIT whose answer was lost after it applied, one that
// did not apply, and one where whether it applied could not be read.
package judge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/logtest"
)

// capturedLog is every line slog writes while f runs, at every level.
func capturedLog(t *testing.T, f func()) []string {
	t.Helper()
	var logs logtest.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(previous)
	f()
	return strings.Split(strings.TrimSpace(logs.String()), "\n")
}

// lineWith is the first of lines holding every one of words, or "".
func lineWith(lines []string, words ...string) string {
	for _, l := range lines {
		found := true
		for _, w := range words {
			found = found && strings.Contains(l, w)
		}
		if found {
			return l
		}
	}
	return ""
}

// TestAShutdownDuringTheApprovalIsNoRefusal: the broker stopping while the judge's approval is in
// its transaction ends it with context.Canceled, which is the broker going away, not the state
// machine refusing the judge. It is logged as that, at INFO, and never as the ERROR "refused"; the
// verdict's row is still written, on its own context, saying the approval was not applied.
func TestAShutdownDuringTheApprovalIsNoRefusal(t *testing.T) {
	dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
	machine.commitTakes = 3 * time.Second
	runner := New(t.Context(), testOptions(t, dispatch, model, machine))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stop := time.AfterFunc(200*time.Millisecond, cancel)
	defer stop.Stop()

	lines := capturedLog(t, func() {
		runner.write(ctx, pending(), verdictRow{asked: true, verdict: Verdict{Word: Grant, Reason: "yes"}})
	})
	if line := lineWith(lines, "record=record-1", "the broker stopped"); !strings.Contains(line, "level=INFO") {
		t.Errorf("the approval's line is %q; want an INFO line saying the broker stopped under it (lines: %q)", line, lines)
	}
	if line := lineWith(lines, "refused"); line != "" {
		t.Errorf("a line says %q; want no refusal: the broker stopped, nothing refused the judge", line)
	}
	if applied, logged := machine.rows(); len(applied) != 0 || len(logged) != 1 || logged[0].Applied != audit.AppliedFalse {
		t.Errorf("the run applied %d approvals and logged %+v; want the row alone, applied false", len(applied), logged)
	}
}

// TestAnApprovalWhoseAnswerWasLostWritesNoSecondRow: an approval whose COMMIT applied and whose
// answer was lost errors here, and LogJudged then finds the approval's own row and writes nothing
// (requests.JudgedAlreadyApplied). The run says the approval applied, at INFO, and no line calls
// it refused or not applied. Where LogJudged could not read whether it applied
// (requests.JudgedAppliedUnknown), the run says so at WARN and its verdict line reads applied
// unknown, never false.
func TestAnApprovalWhoseAnswerWasLostWritesNoSecondRow(t *testing.T) {
	for _, c := range []struct {
		wrote       requests.JudgedWrite
		level, says string
		verdictLine string
	}{
		{requests.JudgedAlreadyApplied, "level=INFO", "its answer was lost", ""},
		{requests.JudgedAppliedUnknown, "level=WARN", "could not be read", "applied=" + requests.AppliedUnknown},
	} {
		t.Run(string(c.wrote), func(t *testing.T) {
			dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
			machine.applyErr = errors.New("unexpected EOF")
			machine.wrote = c.wrote
			runner := New(t.Context(), testOptions(t, dispatch, model, machine))
			lines := capturedLog(t, func() {
				runner.write(t.Context(), pending(), verdictRow{asked: true, verdict: Verdict{Word: Grant, Reason: "yes"}})
			})
			if line := lineWith(lines, "record=record-1", c.says); !strings.Contains(line, c.level) {
				t.Errorf("the approval's line is %q; want a %s line saying %q (lines: %q)", line, c.level, c.says, lines)
			}
			if line := lineWith(lines, "refused"); line != "" {
				t.Errorf("a line says %q; want no refusal", line)
			}
			verdict := lineWith(lines, "wrote a verdict")
			switch {
			case c.verdictLine == "" && verdict != "":
				t.Errorf("the run logged %q; want no verdict line: it wrote no row", verdict)
			case c.verdictLine != "" && !strings.Contains(verdict, c.verdictLine):
				t.Errorf("the verdict line is %q; want it to read %s", verdict, c.verdictLine)
			}
		})
	}
}

// TestTheVerdictLineIsTheVerdictTheRowHolds: a row LogJudged writes takes its verdict from the
// request's state in its own transaction, and the run gives it no verdict of its own to write. A
// request its person decided after the run's last read is not pending by the time of that row, so
// the row says not pending, and the run's verdict line says what the row says, with no
// handed_over beside it. The control is the same run on a request still pending: handed to the
// person, and handed_over=true.
func TestTheVerdictLineIsTheVerdictTheRowHolds(t *testing.T) {
	for _, c := range []struct{ state, verdict, handedOver string }{
		{"denied", requests.JudgedNotPending, ""},
		{"pending", requests.JudgedHandedOver, "handed_over=true"},
	} {
		t.Run(c.state, func(t *testing.T) {
			dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
			machine.state = c.state
			runner := New(t.Context(), testOptions(t, dispatch, model, machine))
			lines := capturedLog(t, func() {
				runner.write(t.Context(), pending(), verdictRow{asked: true, err: errors.New("the model did not answer")})
			})
			_, logged := machine.rows()
			if len(logged) != 1 || logged[0].Verdict != c.verdict {
				t.Fatalf("the rows LogJudged wrote are %v; want one, verdict %q", logged, c.verdict)
			}
			if given := machine.givenVerdicts(); len(given) != 0 {
				t.Errorf("the run gave the machine the verdicts %q; want none, since the row's own transaction reads the outcome", given)
			}
			line := lineWith(lines, "wrote a verdict")
			if !strings.Contains(line, `verdict="`+c.verdict+`"`) {
				t.Errorf("the verdict line is %q; want it to say %q, the verdict the row holds", line, c.verdict)
			}
			if got := strings.Contains(line, "handed_over=true"); got != (c.handedOver != "") {
				t.Errorf("the verdict line is %q; want handed_over=true exactly when the row says handed to the person", line)
			}
		})
	}
}

// TestAnApprovalWhoseCommitGotNoAnswerIsNoRefusal is the tester's minor on cybermonklabs/legion#4135
// at 032301a2c4: a judge approval whose COMMIT the database never answered — its connection lost
// mid-commit — is no refusal, and the row LogJudged then wrote says whether it applied. One that
// did not apply is logged at WARN as that, and never as the ERROR "refused".
func TestAnApprovalWhoseCommitGotNoAnswerIsNoRefusal(t *testing.T) {
	dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
	machine.applyErr = fmt.Errorf("%w: conn closed", requests.ErrCommitUncertain)
	runner := New(t.Context(), testOptions(t, dispatch, model, machine))
	lines := capturedLog(t, func() {
		runner.write(t.Context(), pending(), verdictRow{asked: true, verdict: Verdict{Word: Grant, Reason: "yes"}})
	})
	if line := lineWith(lines, "record=record-1", "COMMIT"); !strings.Contains(line, "level=WARN") {
		t.Errorf("the approval's line is %q; want a WARN line saying its COMMIT got no answer (lines: %q)", line, lines)
	}
	if line := lineWith(lines, "refused"); line != "" {
		t.Errorf("a line says %q; want no refusal: nothing refused the judge, its COMMIT got no answer", line)
	}
	if _, logged := machine.rows(); len(logged) != 1 {
		t.Errorf("the run logged %d rows; want the verdict's row", len(logged))
	}
}

// TestAnUnexpectedRefusalDuringAStopIsStillAnError is round 6's m-e on cybermonklabs/legion#4135:
// a refusal the judge should not have reached is an ERROR even when the broker stops while the
// approval runs. Only the approval's own answer says whether the stop cut it (context.Canceled in
// that error); the run's context being cancelled says nothing of why this approval failed.
func TestAnUnexpectedRefusalDuringAStopIsStillAnError(t *testing.T) {
	dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	machine.onApply = cancel
	machine.applyErr = errors.New("the state machine refused the approval for a reason the judge never meets")
	runner := New(t.Context(), testOptions(t, dispatch, model, machine))
	lines := capturedLog(t, func() {
		runner.write(ctx, pending(), verdictRow{asked: true, verdict: Verdict{Word: Grant, Reason: "yes"}})
	})
	if line := lineWith(lines, "record=record-1", "refused"); !strings.Contains(line, "level=ERROR") {
		t.Errorf("the approval's line is %q; want the ERROR \"refused\": the stop did not cause it (lines: %q)", line, lines)
	}
	if line := lineWith(lines, "the broker stopped"); line != "" {
		t.Errorf("a line says %q; want none: the approval's own error names no stop", line)
	}
}

// TestTheVerdictLineWaitsForTheRowItNames is round 6's m-e on cybermonklabs/legion#4135: an
// approval's not-applied line describes the row LogJudged wrote, so a row that could not be written
// gets the one ERROR saying so, with the approval's error beside it, and no line that claims a row.
func TestTheVerdictLineWaitsForTheRowItNames(t *testing.T) {
	dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
	machine.applyErr = fmt.Errorf("%w: unexpected EOF", requests.ErrCommitUncertain)
	machine.logErr = errors.New("the database refused the row")
	runner := New(t.Context(), testOptions(t, dispatch, model, machine))
	lines := capturedLog(t, func() {
		runner.write(t.Context(), pending(), verdictRow{asked: true, verdict: Verdict{Word: Grant, Reason: "yes"}})
	})
	if line := lineWith(lines, "record=record-1", "could not be written"); !strings.Contains(line, "level=ERROR") || !strings.Contains(line, "not_applied=") {
		t.Errorf("the line is %q; want the ERROR that the verdict could not be written, naming the approval's error", line)
	}
	if line := lineWith(lines, "its own row shows"); line != "" {
		t.Errorf("a line says %q; want none: no row was written to show anything", line)
	}
}

// TestTheRefusalLineSaysWhatTheAgentWasTold: a refusal a final check of the run made that commits
// as the fenced set's own denial records the policy's reason as the request's detail
// (requests.PolicyDeniedActor), which is what the request's agent then reads, so the run's verdict
// line names that reason as its refusal, and not the sentence the run gave DenyJudged. A refusal
// that commits as the judge's own records that sentence, and the line names it.
//
// Control: log the run's own sentence whatever the refusal's transaction recorded, and the first
// row fails.
func TestTheRefusalLineSaysWhatTheAgentWasTold(t *testing.T) {
	row := verdictRow{checks: []check{{Check: checkPolicy, Detail: "the policy denies " + testSecret + " to this session now", Final: true}}}
	for _, c := range []struct{ name, recorded, want string }{
		{"the fenced set's own denial", testSecret + ": " + policy.ReasonRequesterNotListed, testSecret + ": " + policy.ReasonRequesterNotListed},
		{"the judge's own refusal", "", refusalOf(row)},
	} {
		t.Run(c.name, func(t *testing.T) {
			dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
			machine.denyDetail = c.recorded
			runner := New(t.Context(), testOptions(t, dispatch, model, machine))
			lines := capturedLog(t, func() { runner.write(t.Context(), pending(), row) })
			if line := lineWith(lines, "wrote a verdict"); !strings.Contains(line, "decided=denied") || !strings.Contains(line, `refusal="`+c.want+`"`) {
				t.Errorf("the verdict line is %q; want it decided denied, naming the refusal %q, the detail the refusal recorded", line, c.want)
			}
		})
	}
}

// finalCheckRow is a run its policy check ended for good, which writes the judge's refusal
// (requests.DeniedByCheck).
func finalCheckRow() verdictRow {
	return verdictRow{checks: []check{{Check: checkPolicy, Detail: "the policy denies " + testSecret + " to this session now", Final: true}}}
}

// TestARefusalWhoseAnswerWasLostWritesNoSecondRow: a refusal whose COMMIT applied and whose answer
// was lost answers requests.ErrCommitUncertain, and its own request.judged row is there, saying
// refused. The run's row says applied unknown, so LogJudged reads what that COMMIT left, finds the
// refusal's own row and writes nothing (requests.JudgedAlreadyApplied): the request keeps the one
// row that says what became of it, and the run says, at INFO, that the refusal committed.
//
// Control: leave the refusal's error out of the run's row, and LogJudged writes a second row
// beside the refusal's, saying not pending.
func TestARefusalWhoseAnswerWasLostWritesNoSecondRow(t *testing.T) {
	dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
	machine.denyErr, machine.denyCommits = fmt.Errorf("%w: unexpected EOF", requests.ErrCommitUncertain), true
	runner := New(t.Context(), testOptions(t, dispatch, model, machine))
	lines := capturedLog(t, func() { runner.write(t.Context(), pending(), finalCheckRow()) })
	denied, _ := machine.refused()
	_, logged := machine.rows()
	if len(denied) != 1 || denied[0].Verdict != requests.JudgedRefused || len(logged) != 0 {
		t.Fatalf("the refusal wrote %v and LogJudged wrote %v; want the refusal's own row alone, refused, and no second row", denied, logged)
	}
	if line := lineWith(lines, "record=record-1", "refusal committed", "its answer was lost"); !strings.Contains(line, "level=INFO") {
		t.Errorf("the refusal's line is %q; want an INFO line saying it committed and only its answer was lost (lines: %q)", line, lines)
	}
}

// TestARefusalWhoseCommitFailedLeavesTheRequestToItsPerson: a refusal whose COMMIT failed and
// applied nothing answers requests.ErrCommitUncertain too. LogJudged reads that the refusal left
// no row, so the run's row says the refusal did not apply — applied false, and not_applied naming
// what the refusal answered — and hands the request, still pending, to its person.
//
// Control: leave the refusal's error out of the run's row, and the row says nothing of whether the
// refusal applied.
func TestARefusalWhoseCommitFailedLeavesTheRequestToItsPerson(t *testing.T) {
	dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
	machine.denyErr = fmt.Errorf("%w: conn closed", requests.ErrCommitUncertain)
	New(t.Context(), testOptions(t, dispatch, model, machine)).write(t.Context(), pending(), finalCheckRow())
	denied, _ := machine.refused()
	_, logged := machine.rows()
	if len(denied) != 1 || denied[0].Verdict != "" || len(logged) != 1 {
		t.Fatalf("the refusal wrote %v and LogJudged wrote %v; want a refusal that wrote nothing and the run's one row", denied, logged)
	}
	row := logged[0]
	if row.Verdict != requests.JudgedHandedOver || row.Applied != audit.AppliedFalse || !strings.Contains(orNone(row.NotApplied), "conn closed") {
		t.Errorf("the run's row reads verdict %v, applied %+v, not_applied %q; want handed to the person, applied false and the refusal's own error", row.Verdict, row.Applied, orNone(row.NotApplied))
	}
}

// TestARefusalCutByAStopOrItsCommitIsNoError: the broker stopping while the judge's refusal is in
// its transaction (context.Canceled in what the refusal answered), and a refusal whose COMMIT
// failed (requests.ErrCommitUncertain), are no refusal of the judge's refusal: each is logged at
// the level the same outcome of an approval is, once the run's row is written — INFO for the stop
// and for a COMMIT that applied, WARN for one that did not or whose outcome could not be read —
// and never at ERROR.
//
// Control: have refuse log what DenyJudged answered at ERROR before it returns it, ahead of
// LogJudged, and each row logs the ERROR. Letting these fall to refusalNotApplied's default case
// fails only the "broker stopped" and "commit not applied" rows: "commit applied" ends at
// requests.JudgedAlreadyApplied before refusalNotApplied runs, and "commit unread" at
// refusalNotApplied's first case (requests.JudgedAppliedUnknown).
func TestARefusalCutByAStopOrItsCommitIsNoError(t *testing.T) {
	uncertain := fmt.Errorf("%w: unexpected EOF", requests.ErrCommitUncertain)
	for _, c := range []struct {
		name    string
		err     error
		commits bool
		wrote   requests.JudgedWrite
		level   string
	}{
		{"broker stopped", fmt.Errorf("decide record record-1: %w", context.Canceled), false, "", "level=INFO"},
		{"commit applied", uncertain, true, "", "level=INFO"},
		{"commit not applied", uncertain, false, "", "level=WARN"},
		{"commit unread", uncertain, false, requests.JudgedAppliedUnknown, "level=WARN"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
			machine.denyErr, machine.denyCommits, machine.wrote = c.err, c.commits, c.wrote
			runner := New(t.Context(), testOptions(t, dispatch, model, machine))
			lines := capturedLog(t, func() { runner.write(t.Context(), pending(), finalCheckRow()) })
			if line := lineWith(lines, "level=ERROR"); line != "" {
				t.Errorf("the run logged %q; want no ERROR: nothing refused the judge's refusal", line)
			}
			if line := lineWith(lines, "record=record-1", "refusal"); !strings.Contains(line, c.level) {
				t.Errorf("the refusal's line is %q; want a %s line (lines: %q)", line, c.level, lines)
			}
		})
	}
}
