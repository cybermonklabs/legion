// packages/envoy/internal/cipher/judge/judge_write_test.go
// The judge's write path, its one post of a verdict (Runner.write): what a run logs when cipherd's
// answer to it is not a plain commit — the judge stopping while the post is in flight, a post
// cipherd never answered, a grant whose COMMIT cipherd could not read the end of, and a refusal the
// judge should never have met.
package judge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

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

// grantRow is the row of a run whose one key's call granted.
func grantRow() verdictRow {
	return verdictRow{
		asked: true, verdict: Verdict{Word: Grant, Reason: "yes"},
		calls: []keyCall{{key: testSecret, verdict: Verdict{Word: Grant, Reason: "yes"}}},
	}
}

// TestAStopDuringThePostIsNoRefusal: the judge stopping while a verdict's post is in flight does
// not cut the post, which is made on a context of its own (rowContext): cipherd answers it, the
// verdict lands, and the run's line says what became of it. Nothing in the trail reads as a
// refusal. (In-process, a stop cut the approval's own transaction and left a row saying it was not
// applied; the post is the judge's one write now, and it is the one the stop must not lose.)
func TestAStopDuringThePostIsNoRefusal(t *testing.T) {
	dispatch, model, broker := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, grantReason)), newBroker()
	broker.postTakes = 500 * time.Millisecond
	runner := New(t.Context(), testOptions(t, dispatch, model, broker))
	request := broker.request(pending())
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stop := time.AfterFunc(200*time.Millisecond, cancel)
	defer stop.Stop()

	lines := capturedLog(t, func() { runner.write(ctx, request, grantRow()) })
	if line := lineWith(lines, "record=record-1", "wrote a verdict"); !strings.Contains(line, `verdict=granted`) {
		t.Errorf("the run's line is %q; want the verdict cipherd committed, granted, though the judge stopped under the post (lines: %q)", line, lines)
	}
	if line := lineWith(lines, "refused"); line != "" {
		t.Errorf("a line says %q; want no refusal: the judge stopped, nothing refused it", line)
	}
	if posted := broker.verdicts(); len(posted) != 1 {
		t.Errorf("the run posted %d verdicts; want the one", len(posted))
	}
}

// TestAVerdictWhoseAnswerWasLostIsPostedOnce: a post cipherd never answered (ErrNoAnswer) may have
// landed, and a second post of a verdict that landed would be refused 409 JUDGE_NOT_HOLDING, so the
// judge posts it once: the run says at WARN that whether it landed could not be read, and that the
// hold runs out if it did not; no line calls it refused, and no verdict line claims what cipherd
// did with it.
func TestAVerdictWhoseAnswerWasLostIsPostedOnce(t *testing.T) {
	dispatch, model, broker := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, grantReason)), newBroker()
	broker.postErr = fmt.Errorf("%w POST /v1/judge/verdicts: unexpected EOF", ErrNoAnswer)
	runner := New(t.Context(), testOptions(t, dispatch, model, broker))
	request := broker.request(pending())
	lines := capturedLog(t, func() { runner.write(t.Context(), request, grantRow()) })
	if line := lineWith(lines, "record=record-1", "did not answer"); !strings.Contains(line, "level=WARN") || !strings.Contains(line, "hold runs out") {
		t.Errorf("the post's line is %q; want a WARN line saying cipherd did not answer and the hold runs out (lines: %q)", line, lines)
	}
	if line := lineWith(lines, "refused"); line != "" {
		t.Errorf("a line says %q; want no refusal", line)
	}
	if line := lineWith(lines, "wrote a verdict"); line != "" {
		t.Errorf("the run logged %q; want no verdict line: cipherd answered nothing", line)
	}
	if posted := broker.verdicts(); len(posted) != 1 {
		t.Errorf("the run posted %d verdicts; want the one, never sent again", len(posted))
	}
}

// TestTheVerdictLineIsTheVerdictTheRowHolds: the run's line takes its verdict from cipherd's
// answer, which its own transaction reads off the request as it commits, and the judge gives it no
// word of its own. A grant the current policy turned into the request's own denial is refused, and
// the line says refused with no handed_over beside it. The control is a run whose model gave no
// verdict: handed to the person, and handed_over=true.
func TestTheVerdictLineIsTheVerdictTheRowHolds(t *testing.T) {
	for _, c := range []struct {
		name, answer string
		row          verdictRow
		handedOver   bool
	}{
		{"a grant cipherd turned into a refusal", requests.JudgedRefused, grantRow(), false},
		{"a model that gave no verdict", requests.JudgedHandedOver, verdictRow{
			asked: true, err: errors.New("the model did not answer"),
			calls: []keyCall{{key: testSecret, err: errors.New("the model did not answer")}},
		}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			dispatch, model, broker := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, grantReason)), newBroker()
			broker.answer = c.answer
			runner := New(t.Context(), testOptions(t, dispatch, model, broker))
			request := broker.request(pending())
			lines := capturedLog(t, func() { runner.write(t.Context(), request, c.row) })
			line := lineWith(lines, "wrote a verdict")
			if !strings.Contains(line, `verdict="`+c.answer+`"`) && !strings.Contains(line, "verdict="+c.answer+" ") {
				t.Errorf("the verdict line is %q; want it to say %q, the verdict cipherd answered", line, c.answer)
			}
			if got := strings.Contains(line, "handed_over=true"); got != c.handedOver {
				t.Errorf("the verdict line is %q; want handed_over=true exactly when cipherd says handed to the person", line)
			}
		})
	}
}

// TestAGrantWhoseCommitCipherdCouldNotReadIsNoRefusal: cipherd's COMMIT of the judge's grant got no
// answer from its database, and its own read of the row could not say whether it applied, so it
// answers unknown. That is no refusal: the run says so at WARN, and its verdict line reads applied
// unknown, never false, and never the ERROR "refused".
func TestAGrantWhoseCommitCipherdCouldNotReadIsNoRefusal(t *testing.T) {
	dispatch, model, broker := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, grantReason)), newBroker()
	broker.answer = requests.AppliedUnknown
	runner := New(t.Context(), testOptions(t, dispatch, model, broker))
	request := broker.request(pending())
	lines := capturedLog(t, func() { runner.write(t.Context(), request, grantRow()) })
	if line := lineWith(lines, "record=record-1", "could not be read"); !strings.Contains(line, "level=WARN") {
		t.Errorf("the grant's line is %q; want a WARN line saying whether its COMMIT applied could not be read (lines: %q)", line, lines)
	}
	if line := lineWith(lines, "wrote a verdict"); !strings.Contains(line, "applied="+requests.AppliedUnknown) {
		t.Errorf("the verdict line is %q; want it to read applied=%s", line, requests.AppliedUnknown)
	}
	if line := lineWith(lines, "refused"); line != "" {
		t.Errorf("a line says %q; want no refusal: nothing refused the judge, its COMMIT got no answer", line)
	}
}

// TestAnUnexpectedRefusalDuringAStopIsStillAnError: a refusal the judge should not have met is an
// ERROR even when the judge stops while the post runs. Only cipherd's answer says what went wrong;
// the run's context being cancelled says nothing of why this verdict was refused.
func TestAnUnexpectedRefusalDuringAStopIsStillAnError(t *testing.T) {
	dispatch, model, broker := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, grantReason)), newBroker()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	broker.onPost = cancel
	broker.postErr = errors.New("cipherd answered POST /v1/judge/verdicts with 500 INTERNAL: commit the judge's verdict")
	runner := New(t.Context(), testOptions(t, dispatch, model, broker))
	request := broker.request(pending())
	lines := capturedLog(t, func() { runner.write(ctx, request, grantRow()) })
	if line := lineWith(lines, "record=record-1", "could not be written"); !strings.Contains(line, "level=ERROR") {
		t.Errorf("the post's line is %q; want the ERROR that the verdict could not be written: the stop did not cause it (lines: %q)", line, lines)
	}
	if line := lineWith(lines, "stopped"); line != "" {
		t.Errorf("a line says %q; want none: cipherd's answer names no stop", line)
	}
}

// TestTheVerdictLineWaitsForTheRowItNames: a verdict cipherd refused to write gets the one ERROR
// saying so, with cipherd's answer beside it, and no line that claims a row.
func TestTheVerdictLineWaitsForTheRowItNames(t *testing.T) {
	dispatch, model, broker := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, grantReason)), newBroker()
	broker.postErr = errors.New("cipherd answered POST /v1/judge/verdicts with 500 INTERNAL: the database refused the row")
	runner := New(t.Context(), testOptions(t, dispatch, model, broker))
	request := broker.request(pending())
	lines := capturedLog(t, func() { runner.write(t.Context(), request, grantRow()) })
	if line := lineWith(lines, "record=record-1", "could not be written"); !strings.Contains(line, "level=ERROR") || !strings.Contains(line, "the database refused the row") {
		t.Errorf("the line is %q; want the ERROR that the verdict could not be written, naming cipherd's answer", line)
	}
	if line := lineWith(lines, "wrote a verdict"); line != "" {
		t.Errorf("a line says %q; want none: no row was written", line)
	}
}
