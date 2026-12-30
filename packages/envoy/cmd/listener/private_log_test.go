package main

import (
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/metrics"
)

func TestTheListenersLogNamesNoItemOfAPrivateSubject(t *testing.T) {
	t.Parallel()
	const issue, shortIssue = "private.BB.notifications.dispatch.issue.BB.BB-1.comment.created", "private.BB.notifications.dispatch.issue.BB.*.comment.created"

	for _, row := range []struct{ subject, want string }{
		{issue, shortIssue},
		{"private.BB.notifications.dispatch.issue.BB-1.comment.created", "private.BB.notifications.dispatch.issue.*.comment.created"},
		{"private.BB.notifications.dispatch.document.BB.launch-plan.artifact.version", "private.BB.notifications.dispatch.document.BB.*.artifact.version"},
		{"private.BB.notifications.dispatch.document.launch.artifact.version", "private.BB.notifications.dispatch.document.*.artifact.version"},
		{"private.BB.notifications.dispatch.record.BB.BB-1.step.recorded", "private.BB.notifications.dispatch.record.BB.*.step.recorded"},
		{"private.BB.notifications.dispatch.project.BB.project.updated", "private.BB.notifications.dispatch.project.BB.project.updated"},
		{"private.BB.notifications.legion.wake", "private.BB.notifications.legion.wake"},
		{"private.BB.notifications.agent.BB.ses_reader", "private.BB.>"},
		{"private.BB-1.notifications.dispatch.issue.BB.BB-1.comment.created", "private.>"},
		{"notifications.dispatch.issue.PUB.PUB-1.comment.created", "notifications.dispatch.issue.PUB.PUB-1.comment.created"},
	} {
		t.Run("withheld "+row.subject, func(t *testing.T) {
			logs := &cmdtest.LockedBuffer{}
			relays := &sessionRelays{delivery: &sessionDelivery{}, logger: newListenerLogger("machine", "instance", logs), privateWithheld: newPrivateWithheldCounter(metrics.New())}
			if !relays.acknowledgeWithheld("ses_reader", "stream-1", bus.SessionMessage{Subject: row.subject, SessionAcker: nakAcker{}}, withheldPrivateProject) {
				t.Fatal("the relay did not acknowledge the frame that it withholds")
			}
			lines := edgeLogLines(logs.String(), "INFO", "listener withheld a frame from a session")
			if len(lines) != 1 || lines[0]["subject"] != row.want {
				t.Fatalf("the listener logged a frame withheld on %s as %v, want one line with the subject %s", row.subject, lines, row.want)
			}
		})
	}

	const kept = "notifications.envoy.private.direct_send.ses_reader"
	refused := fmt.Errorf("read the frame: %w", errors.New(`publish "`+issue+`": no answer on `+issue+"."))
	shortRefused := `read the frame: publish "` + shortIssue + `": no answer on ` + shortIssue + "."
	for _, row := range []struct {
		name string
		attr slog.Attr
		want any
	}{
		{"a list of subjects", slog.Any("value", []string{issue, kept, "private.BB.notifications.dispatch.issue.BB.BB-1.>"}), []any{shortIssue, kept, "private.BB.notifications.dispatch.issue.BB.*.>"}},
		{"the stream's private subjects", slog.Any("value", []string{"private.*.notifications.dispatch.issue.>", "private.*.notifications.legion.wake"}), []any{"private.*.notifications.dispatch.issue.>", "private.*.notifications.legion.wake"}},
		{"an error's text", slog.String("value", refused.Error()), shortRefused},
		{"an error", slog.Any("value", refused), shortRefused},
		{"a subject under a public prefix", slog.String("value", "notifications.envoy.exceptions."+issue), "notifications.envoy.exceptions." + shortIssue},
		{"a list of records", slog.Any("value", []struct {
			Topic string `json:"topic"`
		}{{issue}}), []any{map[string]any{"topic": shortIssue}}},
		{"a member of a group", slog.Group("value", slog.String("subject", issue)), map[string]any{"subject": shortIssue}},
		{"no private subject", slog.Any("value", map[string]int{"private": 1}), map[string]any{"private": float64(1)}},
		{"no value", slog.Any("value", nil), nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			logs := &cmdtest.LockedBuffer{}
			logger := newListenerLogger("machine", "instance", logs)
			logger.Warn("a line about "+issue, row.attr)
			logger.Slog().With(row.attr).Warn("a line about " + issue)
			lines := edgeLogLines(logs.String(), "WARN", "a line about "+shortIssue)
			if len(lines) != 2 {
				t.Fatalf("the listener wrote %d lines with a short subject in the message, want 2:\n%s", len(lines), logs.String())
			}
			for _, line := range lines {
				if !reflect.DeepEqual(line["value"], row.want) || line["machine_id"] != "machine" || line["instance"] != "instance" {
					t.Errorf("the listener logged %v, want machine, instance and the value %v", line, row.want)
				}
			}
			if strings.Contains(logs.String(), "BB-1") {
				t.Errorf("the log names the issue of a private subject:\n%s", logs.String())
			}
		})
	}
}
