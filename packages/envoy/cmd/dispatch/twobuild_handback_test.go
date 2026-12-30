//go:build twobuild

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

	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/internal/logging"
)

const acknowledgeCall = "acknowledge message"

var handBackMessages = []string{
	"dispatch delivery: the intake stopped before the event's handling finished; handing it back",
	"dispatch delivery: a pull request's head row was not stored; handing the envelope back",
	"dispatch delivery: a GitHub event was not applied; handing it back",
	"dispatch delivery: " + acknowledgeCall,
	"dispatch delivery: " + acknowledgeCall + ": the connection had closed",
	"dispatch delivery: " + acknowledgeCall + ": the connection is reconnecting, so the message is left with the durable for its ack wait",
}

const handedBackPullRequest = "notifications.github.acme.deploy.pr."

func handedBackNumbers(lines []dispatchlog.Line) (map[int]bool, error) {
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
// (Intake.deliver, delivery/intake.go) through slog's text handler and through
// logging.NewCloudHandler. handedBackNumbers reads the pull request each line's subject names, and
// refuses a hand-over line whose subject names none.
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
			render := func(record slog.Record) []dispatchlog.Line {
				var written strings.Builder
				if err := form.handler(&written).Handle(context.Background(), record); err != nil {
					t.Fatal(err)
				}
				return dispatchlog.ServerLinesEitherForm(written.String())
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
