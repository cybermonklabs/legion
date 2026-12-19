//go:build twobuild

// The reader of the two-build bus row's hand-back lines (twobuild_messages_test.go): the lines the
// events intake logs for a pull request's message it hands back rather than acknowledging.

package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
)

// acknowledgeCall is what intakeDelivery.acknowledge (delivery/intake_delivery.go) names its call
// to callNATS, callNATS(d.tuning, "acknowledge message", ...), which builds each line it logs when
// that call fails from "dispatch delivery: " and that name (handBackMessages).
const acknowledgeCall = "acknowledge message"

// handBackMessages is the lines of the events intake that the row counts as a hand-back, each
// logged with the message's subject:
//
//   - a handler its stop gave up: Intake.deliver's line (delivery/intake.go), before it calls
//     intakeDelivery.handBack;
//   - an envelope whose pull request's head row was not stored: Intake.deliver's line
//     (delivery/intake.go), before it hands the envelope back with a delay;
//   - an acknowledgement NATS refused, which intakeDelivery.acknowledge hands back when the refusal
//     comes in time: callNATS's line for acknowledgeCall (delivery/intake_delivery.go), "dispatch
//     delivery: "+what for any error but two, and that followed by ": the connection had closed"
//     or ": the connection is reconnecting, so the message is left with the durable for its ack
//     wait" for those two.
//
// The job intake's line for a message it hands back (delivery/jobs.go) names a job event's
// subject, never a pull request's, so it is not one of them.
var handBackMessages = []string{
	"dispatch delivery: the intake stopped before the event's handling finished; handing it back",
	"dispatch delivery: a pull request's head row was not stored; handing the envelope back",
	"dispatch delivery: " + acknowledgeCall,
	"dispatch delivery: " + acknowledgeCall + ": the connection had closed",
	"dispatch delivery: " + acknowledgeCall + ": the connection is reconnecting, so the message is left with the durable for its ack wait",
}

// handedBackPullRequest is the subject of a merged pull request's event the row publishes, before
// its number (publishMergedPullRequest).
const handedBackPullRequest = "notifications.github.acme.deploy.pr."

// handedBackNumbers is every pull request lines log handing back rather than acknowledging, by
// handBackMessages: each line's subject attribute, whose last token is the pull request number.
// A hand-over line (handBackMessages' first) whose subject names no pull request is an error, as
// is a pull request subject with no number.
func handedBackNumbers(lines []logtest.Line) (map[int]bool, error) {
	numbers := map[int]bool{}
	for _, line := range lines {
		if !slices.Contains(handBackMessages, line.Message) {
			continue
		}
		subject, _ := line.Field("subject")
		digits, found := strings.CutPrefix(subject, handedBackPullRequest)
		if !found {
			if line.Message == handBackMessages[0] {
				return nil, fmt.Errorf("the hand-over line %q names the subject %q, which names no pull request", line.Raw, subject)
			}
			continue
		}
		number, err := strconv.Atoi(digits)
		if err != nil {
			return nil, fmt.Errorf("the line %q names the subject %q, which names no pull request number", line.Raw, subject)
		}
		numbers[number] = true
	}
	return numbers, nil
}

// TestHandedBackNumbersReadsTheSubjectOfEachForm renders the hand-over line of the events intake
// (Intake.deliver, delivery/intake.go) through the handler of each build the row runs: slog's text
// handler, an earlier build's, and logging.NewCloudHandler, this tree's. handedBackNumbers reads
// the pull request each line's subject names, and refuses a hand-over line whose subject names
// none.
func TestHandedBackNumbersReadsTheSubjectOfEachForm(t *testing.T) {
	t.Parallel()
	handOver := func(subject string) slog.Record {
		record := slog.NewRecord(time.Date(2026, 12, 18, 17, 51, 17, 21_000_000, time.UTC), slog.LevelWarn, handBackMessages[0], 0)
		record.Add("subject", subject)
		return record
	}
	for _, form := range []struct {
		name    string
		handler func(io.Writer) slog.Handler
	}{
		{"a text line", func(w io.Writer) slog.Handler { return slog.NewTextHandler(w, nil) }},
		{"a JSON line", logging.NewCloudHandler},
	} {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			render := func(record slog.Record) []logtest.Line {
				var written strings.Builder
				if err := form.handler(&written).Handle(context.Background(), record); err != nil {
					t.Fatal(err)
				}
				return logtest.ServerLinesEitherForm(written.String())
			}
			if numbers, err := handedBackNumbers(render(handOver(handedBackPullRequest + "42"))); err != nil || !maps.Equal(numbers, map[int]bool{42: true}) {
				t.Errorf("handedBackNumbers of the hand-over of pull request 42 = %v, %v; want 42 alone", numbers, err)
			}
			if numbers, err := handedBackNumbers(render(handOver("notifications.github.acme.deploy.push"))); err == nil {
				t.Errorf("handedBackNumbers of a hand-over whose subject names no pull request = %v, want an error", numbers)
			}
		})
	}
}
