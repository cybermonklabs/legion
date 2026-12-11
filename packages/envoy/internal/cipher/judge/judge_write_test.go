// A finished key's grant or refusal is persisted independently; an uncertain
// write is read back without a second model call or another result row.
package judge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/logtest"
)

func capturedLog(t *testing.T, f func()) []string {
	t.Helper()
	var logs logtest.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(previous)
	f()
	return strings.Split(strings.TrimSpace(logs.String()), "\n")
}

func lineWith(lines []string, words ...string) string {
	for _, line := range lines {
		found := true
		for _, word := range words {
			found = found && strings.Contains(line, word)
		}
		if found {
			return line
		}
	}
	return ""
}

func ordinaryAnswer() verdictRow {
	return verdictRow{asked: true, verdict: Verdict{Word: Grant, Purpose: "ordinary", Reason: "yes"}}
}

func TestAShutdownDuringTheApprovalIsNoRefusal(t *testing.T) {
	dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
	runner := New(t.Context(), testOptions(t, dispatch, model, machine))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	machine.applyErr = context.Canceled
	machine.onApply = cancel
	lines := capturedLog(t, func() { writeAnswer(t, runner, ctx, ordinaryAnswer()) })
	if line := lineWith(lines, "the broker stopped"); !strings.Contains(line, "level=INFO") {
		t.Fatalf("shutdown line = %q (%q)", line, lines)
	}
	if line := lineWith(lines, "refused"); line != "" {
		t.Fatalf("shutdown was called a refusal: %s", line)
	}
	if machine.readBacks != 1 || len(machine.results) != 0 || len(machine.evidence) != 1 || machine.keys[testSecret].Attempt != "claimed" || machine.state != "pending" || machine.keys[testSecret].Result != "pending" || !strings.Contains(machine.keys[testSecret].Error, "context canceled") {
		t.Fatalf("shutdown lost its spent claim or its unapplied paid answer: %+v", machine)
	}
}

func TestAnApprovalWhoseAnswerWasLostWritesNoSecondRow(t *testing.T) {
	for _, unread := range []bool{false, true} {
		t.Run(fmt.Sprintf("unread-%v", unread), func(t *testing.T) {
			dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
			runner := New(t.Context(), testOptions(t, dispatch, model, machine))
			machine.applyErr = fmt.Errorf("%w: unexpected EOF", requests.ErrCommitUncertain)
			machine.commitLanded = true
			if unread {
				machine.outcomeErr = errors.New("the durable row could not be read")
			}
			lines := capturedLog(t, func() { writeAnswer(t, runner, t.Context(), ordinaryAnswer()) })
			if machine.readBacks != 1 || len(machine.results) != 1 || machine.keys[testSecret].Result != "granted" {
				t.Fatalf("lost reply duplicated or lost a durable result: %+v", machine)
			}
			if unread {
				if line := lineWith(lines, "applied=unknown"); !strings.Contains(line, "level=WARN") {
					t.Fatalf("unread outcome = %q", lines)
				}
				if lineWith(lines, "wrote a verdict") != "" || lineWith(lines, "applied=false") != "" {
					t.Fatalf("unread outcome claimed a known result: %q", lines)
				}
			} else if line := lineWith(lines, "wrote a verdict"); !strings.Contains(line, "verdict=granted") || !strings.Contains(line, "applied=true") {
				t.Fatalf("readback did not report the committed grant: %q", lines)
			}
			if lineWith(lines, "refused") != "" {
				t.Fatalf("lost acknowledgement was called a refusal: %q", lines)
			}
		})
	}
}

func TestTheVerdictLineIsTheVerdictTheRowHolds(t *testing.T) {
	for _, purpose := range []string{"ordinary", "seed-approval", "root-pr-approval"} {
		t.Run(purpose, func(t *testing.T) {
			dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
			runner := New(t.Context(), testOptions(t, dispatch, model, machine))
			row := ordinaryAnswer()
			row.verdict.Purpose = purpose
			lines := capturedLog(t, func() { writeAnswer(t, runner, t.Context(), row) })
			key := machine.keys[testSecret]
			want := "granted"
			if key.Result == "pending" {
				want = "no verdict"
			}
			if line := lineWith(lines, "wrote a verdict"); !strings.Contains(line, "verdict="+fmt.Sprintf("%q", want)) && !strings.Contains(line, "verdict="+want) {
				t.Fatalf("line = %q, durable key = %+v", line, key)
			}
			if purpose != "ordinary" && (key.Verdict != "none" || key.Controller != "person" || machine.received[testSecret].Verdict != Grant) {
				t.Fatalf("reserved raw word or durable outcome changed: %+v", key)
			}
		})
	}
	t.Run("bounded-model-failure", func(t *testing.T) {
		dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, "unused"), newRequests()
		runner := New(t.Context(), testOptions(t, dispatch, model, machine))
		wantRaw := strings.Repeat("語 ", maxRawAnswer/2)
		wantError := strings.Repeat("難 ", maxRawAnswer/2)
		row := verdictRow{asked: true, raw: "\x00" + wantRaw + "raw-overflow",
			err: errors.New("\x00" + wantError + "model-overflow")}
		lines := capturedLog(t, func() { writeAnswer(t, runner, t.Context(), row) })
		line := lineWith(lines, "wrote a verdict", "key="+testSecret)
		if !strings.Contains(line, fmt.Sprintf("raw_answer=%q", wantRaw)) ||
			!strings.Contains(line, fmt.Sprintf("model_err=%q", wantError)) {
			t.Fatalf("the verdict line did not sanitize and clamp this call's raw answer and model error: %s", line)
		}
		if strings.Contains(line, "overflow") || strings.Contains(line, `\x00`) {
			t.Fatalf("the verdict line leaked an overlong or control-character suffix: %s", line)
		}
		if !strings.Contains(line, "applied=false") || strings.Contains(line, "failed_check=") || strings.Contains(line, "failed_detail=") {
			t.Fatalf("a model failure invented authority or a failed check: %s", line)
		}
	})
}

func TestAnApprovalWhoseCommitGotNoAnswerIsNoRefusal(t *testing.T) {
	dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
	runner := New(t.Context(), testOptions(t, dispatch, model, machine))
	machine.applyErr = fmt.Errorf("%w: connection closed", requests.ErrCommitUncertain)
	lines := capturedLog(t, func() { writeAnswer(t, runner, t.Context(), ordinaryAnswer()) })
	if line := lineWith(lines, "COMMIT"); !strings.Contains(line, "level=WARN") {
		t.Fatalf("unanswered COMMIT = %q", lines)
	}
	if lineWith(lines, "refused") != "" || lineWith(lines, "wrote a verdict", "granted") != "" || lineWith(lines, "wrote a verdict", "denied") != "" {
		t.Fatalf("an unapplied write invented authority: %q", lines)
	}
	if machine.readBacks != 1 || machine.keys[testSecret].Result != "pending" || len(machine.results) != 0 || len(machine.evidence) != 1 || machine.keys[testSecret].Error == "" || machine.keys[testSecret].Controller != "person" {
		t.Fatalf("uncertain write lost the paid answer or its readback: %+v", machine)
	}
}

func TestAnUnexpectedRefusalDuringAStopIsStillAnError(t *testing.T) {
	dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
	runner := New(t.Context(), testOptions(t, dispatch, model, machine))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	machine.onApply = cancel
	machine.applyErr = errors.New("the state machine refused the approval for an unexpected reason")
	lines := capturedLog(t, func() { writeAnswer(t, runner, ctx, ordinaryAnswer()) })
	if line := lineWith(lines, "refused"); !strings.Contains(line, "level=ERROR") {
		t.Fatalf("unexpected refusal = %q", lines)
	}
	if lineWith(lines, "the broker stopped") != "" {
		t.Fatalf("cancellation hid an unrelated error: %q", lines)
	}
}

func TestTheVerdictLineWaitsForTheRowItNames(t *testing.T) {
	dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
	runner := New(t.Context(), testOptions(t, dispatch, model, machine))
	machine.applyErr = fmt.Errorf("%w: unexpected EOF", requests.ErrCommitUncertain)
	machine.outcomeErr = errors.New("the database refused the outcome read")
	lines := capturedLog(t, func() { writeAnswer(t, runner, t.Context(), ordinaryAnswer()) })
	if line := lineWith(lines, "could not be read"); !strings.Contains(line, "level=WARN") || !strings.Contains(line, "read_error=") {
		t.Fatalf("missing unknown-outcome warning: %q", lines)
	}
	if lineWith(lines, "wrote a verdict") != "" || lineWith(lines, "applied=false") != "" || lineWith(lines, "verdict=denied") != "" {
		t.Fatalf("unread outcome claimed a row or refusal: %q", lines)
	}
}

// A committed refusal logs the durable parent's exact client text, including a
// deterministic policy denial's reason rather than the run's proposed sentence.
func TestTheRefusalLineSaysWhatTheAgentWasTold(t *testing.T) {
	row := finalCheckRow()
	for _, c := range []struct{ name, recorded, want string }{
		{"the fenced set's own denial", testSecret + ": " + policy.ReasonRequesterNotListed, testSecret + ": " + policy.ReasonRequesterNotListed},
		{"the judge's own refusal", "", "the model judge refused this request: " + testSecret + ": " + row.checks[0].Detail + finalWords},
	} {
		t.Run(c.name, func(t *testing.T) {
			dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
			machine.decisionDetail = c.recorded
			runner := New(t.Context(), testOptions(t, dispatch, model, machine))
			lines := capturedLog(t, func() { writeAnswer(t, runner, t.Context(), row) })
			if line := lineWith(lines, "wrote a verdict"); !strings.Contains(line, "decided=denied") || !strings.Contains(line, `refusal="`+c.want+`"`) {
				t.Errorf("the verdict line is %q; want it decided denied, naming the refusal %q, the detail the refusal recorded", line, c.want)
			}
			line := lineWith(lines, "wrote a verdict", "key="+testSecret)
			if !strings.Contains(line, "failed_check="+checkPolicy) ||
				!strings.Contains(line, fmt.Sprintf("failed_detail=%q", row.checks[0].Detail)) {
				t.Errorf("the verdict line lost the deciding check and its detail: %s", line)
			}
			if strings.Contains(line, "model_err=") || strings.Contains(line, "raw_answer=") {
				t.Errorf("a check-only refusal logged a model failure despite making no model call: %s", line)
			}
		})
	}
}

// finalCheckRow is a run its policy check ended for good, which writes the judge's refusal
// (requests.DeniedByCheck).
func finalCheckRow() verdictRow {
	return verdictRow{checks: []check{{Check: checkPolicy, Detail: "the policy denies " + testSecret + " to this session now", Final: true}}}
}

// A lost refusal COMMIT reply is read back from its matching key. The one
// durable result remains the only result row, and the readback is logged at INFO.
func TestARefusalWhoseAnswerWasLostWritesNoSecondRow(t *testing.T) {
	dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
	machine.applyErr, machine.commitLanded = fmt.Errorf("%w: unexpected EOF", requests.ErrCommitUncertain), true
	runner := New(t.Context(), testOptions(t, dispatch, model, machine))
	lines := capturedLog(t, func() { writeAnswer(t, runner, t.Context(), finalCheckRow()) })
	denied, _ := machine.refused()
	_, logged := machine.rows()
	if len(denied) != 1 || len(logged) != 0 || len(machine.results) != 1 || machine.readBacks != 1 {
		t.Fatalf("the refusal or its readback duplicated or lost the durable row: denied=%v logged=%v", denied, logged)
	}
	if line := lineWith(lines, "record=record-1", "refusal committed", "its answer was lost"); !strings.Contains(line, "level=INFO") {
		t.Errorf("the refusal's line is %q; want an INFO line saying it committed and only its answer was lost (lines: %q)", line, lines)
	}
}

// A rolled-back refusal is resolved before its paid answer is saved as evidence;
// the request stays pending for its person and records the write's own error.
func TestARefusalWhoseCommitFailedLeavesTheRequestToItsPerson(t *testing.T) {
	dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
	machine.applyErr = fmt.Errorf("%w: conn closed", requests.ErrCommitUncertain)
	writeAnswer(t, New(t.Context(), testOptions(t, dispatch, model, machine)), t.Context(), finalCheckRow())
	denied, _ := machine.refused()
	_, logged := machine.rows()
	if len(denied) != 0 || len(logged) != 1 || len(machine.results) != 0 || len(machine.evidence) != 1 || machine.readBacks != 1 {
		t.Fatalf("the failed refusal invented authority or lost its one evidence row: denied=%v logged=%v", denied, logged)
	}
	key := machine.keys[testSecret]
	if row := logged[0]; row["verdict"] != judgedHandedOver || row["applied"] != false || !strings.Contains(key.Error, "conn closed") || key.Controller != "person" || key.Result != "pending" {
		t.Errorf("failed refusal evidence or handover = %v, %+v", row, key)
	}
}

// Stops and uncertain refusal COMMITs are not unexpected authority refusals.
// Applied results and stops log at INFO; unapplied or unread COMMITs log at WARN.
func TestARefusalCutByAStopOrItsCommitIsNoError(t *testing.T) {
	uncertain := fmt.Errorf("%w: unexpected EOF", requests.ErrCommitUncertain)
	for _, c := range []struct {
		name    string
		err     error
		commits bool
		unread  bool
		level   string
	}{
		{"broker stopped", fmt.Errorf("decide record record-1: %w", context.Canceled), false, false, "level=INFO"},
		{"commit applied", uncertain, true, false, "level=INFO"},
		{"commit not applied", uncertain, false, false, "level=WARN"},
		{"commit unread", uncertain, false, true, "level=WARN"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
			machine.applyErr, machine.commitLanded = c.err, c.commits
			if c.unread {
				machine.outcomeErr = errors.New("the outcome could not be read")
			}
			runner := New(t.Context(), testOptions(t, dispatch, model, machine))
			lines := capturedLog(t, func() { writeAnswer(t, runner, t.Context(), finalCheckRow()) })
			if line := lineWith(lines, "level=ERROR"); line != "" {
				t.Errorf("the run logged %q; want no ERROR: nothing refused the judge's refusal", line)
			}
			if line := lineWith(lines, "record=record-1", "refusal"); !strings.Contains(line, c.level) {
				t.Errorf("the refusal's line is %q; want a %s line (lines: %q)", line, c.level, lines)
			}
		})
	}
}

// TestAResultWithNoVerdictIsNoRefusalInTheLog: a model fault and a reserved purpose come to the
// machine as deny beside an error or a purpose that is not ordinary, which the machine takes for
// no verdict (requests.JudgeKeyResult.KeyVerdict). Whether their write's outcome cannot be read or
// the write was refused, the run's lines call them a result with no verdict, at WARN, and never a
// refusal, and log no ERROR: nothing refused a refusal of the judge's.
func TestAResultWithNoVerdictIsNoRefusalInTheLog(t *testing.T) {
	for _, row := range []struct {
		name string
		row  verdictRow
	}{
		{"a model fault", verdictRow{asked: true, verdict: Verdict{Word: Deny}, err: errors.New("the model run ended in malformed")}},
		{"a reserved purpose", verdictRow{asked: true, verdict: Verdict{Word: Deny, Purpose: "seed-approval", Reason: "the credential will approve a seed run"}}},
	} {
		for _, unread := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/unread-%v", row.name, unread), func(t *testing.T) {
				dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "unused")), newRequests()
				if unread {
					machine.applyErr = fmt.Errorf("%w: unexpected EOF", requests.ErrCommitUncertain)
					machine.outcomeErr = errors.New("the outcome could not be read")
				} else {
					machine.applyErr = errors.New("the state machine refused the write for an unexpected reason")
				}
				runner := New(t.Context(), testOptions(t, dispatch, model, machine))
				lines := capturedLog(t, func() { writeAnswer(t, runner, t.Context(), row.row) })
				if line := lineWith(lines, "level=ERROR"); line != "" {
					t.Errorf("the run logged %q; want no ERROR for a result with no verdict", line)
				}
				for _, line := range lines {
					// The verdict line's refusal attribute is the parent's refusal text, empty here.
					if strings.Contains(line, "refusal") && !strings.Contains(line, "wrote a verdict") {
						t.Errorf("the run called a result with no verdict a refusal: %s", line)
					}
				}
				if line := lineWith(lines, "record=record-1", "result with no verdict"); !strings.Contains(line, "level=WARN") {
					t.Errorf("the result's line is %q; want a WARN line naming a result with no verdict (lines: %q)", line, lines)
				}
			})
		}
	}
}

// claimRefused is the stand-in machine whose claim of every key fails before it spends an attempt,
// as a claim does that finds the attempt spent, the parent decided or the hold ended.
type claimRefused struct {
	*fakeRequests
	err error
}

func (c claimRefused) ClaimJudgeKey(context.Context, string, string, requests.KeyScope) (requests.JudgeKeyClaim, error) {
	return requests.JudgeKeyClaim{}, c.err
}

// TestARunLogsEachReadAndClaimThatStopsIt: a run whose first read of the request fails, whose read
// after its calls settle fails, or whose claim of a key fails before it spends the attempt asks the
// model nothing more and hands nothing over, and says so in a WARN line naming the record and the
// error, as a failed handover does.
func TestARunLogsEachReadAndClaimThatStopsIt(t *testing.T) {
	failure := errors.New("the database refused the statement")
	for _, c := range []struct {
		name, words string
		run         func(*Runner, *fakeRequests)
	}{
		{"the first read", "the request could not be read, so this run decides nothing", func(r *Runner, m *fakeRequests) {
			m.stateErr = failure
			r.consider(t.Context(), pending())
		}},
		{"the read after the calls", "the request could not be read after the run's calls settled", func(r *Runner, m *fakeRequests) {
			m.stateErr = failure
			r.finish(t.Context(), pending(), testSecret)
		}},
		{"the claim", "the key's model attempt could not be claimed", func(r *Runner, m *fakeRequests) {
			r.opts.Requests = claimRefused{m, failure}
			r.consider(t.Context(), pending())
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
			runner := New(t.Context(), testOptions(t, dispatch, model, machine))
			lines := capturedLog(t, func() { c.run(runner, machine) })
			line := lineWith(lines, c.words)
			if !strings.Contains(line, "level=WARN") || !strings.Contains(line, "record=record-1") || !strings.Contains(line, fmt.Sprintf("err=%q", failure.Error())) {
				t.Errorf("the line is %q; want a WARN line naming the record and the error (lines: %q)", line, lines)
			}
			if c.name == "the claim" && !strings.Contains(line, "key="+testSecret) {
				t.Errorf("the claim's line is %q; want it to name the key", line)
			}
			if model.asked() != 0 || machine.handovers != 0 {
				t.Errorf("the run asked the model %d times and handed over %d times; want neither", model.asked(), machine.handovers)
			}
		})
	}
}
