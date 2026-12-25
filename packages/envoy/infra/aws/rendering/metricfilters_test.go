package rendering

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
)

func TestTheStalledHooksAlarmDescriptionFitsCloudWatchForTheLongestLogGroup(t *testing.T) {
	var stalled LogSignal
	for _, s := range ListenerLogSignals {
		if s.alarm == "reconnect-hooks-stalled" {
			stalled = s
		}
	}
	longest := 0
	for n := 1; n <= 512 && CheckListenerLogGroup(strings.Repeat("g", n)) == nil; n++ {
		longest = n
	}
	if longest < MaxListenerLogGroupName {
		t.Fatalf("the longest log group name CheckListenerLogGroup takes is %d characters, shorter than the %d a WebhookListener's validate takes (MaxListenerLogGroupName): an alarm's description is past CloudWatch's %d characters for a name validate takes",
			longest, MaxListenerLogGroupName, MaxAlarmDescription)
	}
	padded := strings.Repeat("g", longest+1)
	if n := utf8.RuneCountInString(stalled.Description(padded)); n <= MaxAlarmDescription {
		t.Fatalf("control: the reconnect-hooks-stalled description for a %d-character name is %d characters, not past %d", len(padded), n, MaxAlarmDescription)
	}
	if err := CheckListenerLogGroup(padded); err == nil || !strings.Contains(err.Error(), "reconnect-hooks-stalled") {
		t.Fatalf("control: CheckListenerLogGroup of a %d-character name = %v; want a refusal naming the reconnect-hooks-stalled alarm", len(padded), err)
	}
}

func TestTheKeptCopyUnaccountedFilterCountsOnlyTheSizeEndsNobodyIsToldOf(t *testing.T) {
	var filters []MetricFilter
	for _, s := range ListenerLogSignals {
		if s.alarm == "kept-copy-unaccounted" {
			filters = s.MetricFilters("example-listener", "example/EnvoyListener")
		}
	}
	if len(filters) == 0 {
		t.Fatal("ListenerLogSignals registers no filter for a kept-copy-unaccounted alarm")
	}
	const cloudWatchPatternLimit = 1024
	for _, f := range filters {
		if n := utf8.RuneCountInString(f.Pattern); n > cloudWatchPatternLimit {
			t.Fatalf("%s's pattern is %d characters, past CloudWatch's %d: %s", f.LogicalName, n, cloudWatchPatternLimit, f.Pattern)
		}
	}

	const role, topic, event = "reviewer", "notifications.role.reviewer", "evt-kept-1"
	untold := func(kind string) slog.Attr { return slog.String(bus.KeptCopyUntoldKey, kind) }
	ended := func(level slog.Level, sender, reason string, extra ...slog.Attr) func(*logging.Logger) {
		return func(l *logging.Logger) {
			attrs := append([]slog.Attr{
				slog.String("role", role),
				slog.String("source_session", sender),
				slog.String("source_event_id", ""),
				slog.String("dedupe_key", "key-1"),
				slog.Uint64("sequence", 42),
				slog.String(bus.KeptCopyReasonKey, reason),
			}, extra...)
			l.DeliveryLog(level, bus.KeptCopyEndedLine, "", topic, event, "failed", attrs...)
		}
	}
	unsent := slog.String("error", "send the dead letter of reviewer's message evt-kept-1 to ses_sender: nats: timeout")

	for _, row := range []struct {
		name    string
		write   func(*logging.Logger)
		counted bool
	}{
		{
			name:    "no_sender, too_large: the end of a copy with no sender session",
			write:   ended(slog.LevelError, "", bus.KeptCopyReasonTooLarge, untold(bus.KeptCopyUntoldNoSender)),
			counted: true,
		},
		{
			name:    "no_sender, origin_too_large: the end of a copy with no sender session",
			write:   ended(slog.LevelError, "", bus.KeptCopyReasonOriginTooLarge, untold(bus.KeptCopyUntoldNoSender), slog.Bool("forward_unconfirmed", true)),
			counted: true,
		},
		{
			name:    "dispatch_no_notice, too_large: the end of a Dispatch copy that no kept lane holds",
			write:   ended(slog.LevelError, "", bus.KeptCopyReasonTooLarge, untold(bus.KeptCopyUntoldDispatchNoNotice)),
			counted: true,
		},
		{
			name:    "dispatch_no_notice, origin_too_large: the end of a Dispatch copy that no kept lane holds",
			write:   ended(slog.LevelError, "", bus.KeptCopyReasonOriginTooLarge, untold(bus.KeptCopyUntoldDispatchNoNotice), slog.Bool("forward_unconfirmed", true)),
			counted: true,
		},
		{
			name:    "end_unsent, too_large: a role-lane copy whose dead letter did not store within the forward's bound",
			write:   ended(slog.LevelError, "ses_sender", bus.KeptCopyReasonTooLarge, untold(bus.KeptCopyUntoldEndUnsent), unsent),
			counted: true,
		},
		{
			name:    "end_unsent, origin_too_large: a role-lane copy whose dead letter did not store within the forward's bound",
			write:   ended(slog.LevelError, "ses_sender", bus.KeptCopyReasonOriginTooLarge, untold(bus.KeptCopyUntoldEndUnsent), unsent),
			counted: true,
		},
		{
			name:    "letter_refused, too_large: a copy whose dead letter was refused for good",
			write:   ended(slog.LevelError, "ses.two.tokens", bus.KeptCopyReasonTooLarge, untold(bus.KeptCopyUntoldLetterRefused), unsent),
			counted: true,
		},
		{
			name:    "letter_refused, origin_too_large: a copy whose dead letter was refused for good",
			write:   ended(slog.LevelError, "ses.two.tokens", bus.KeptCopyReasonOriginTooLarge, untold(bus.KeptCopyUntoldLetterRefused), unsent),
			counted: true,
		},
		{
			name:    "too_large under a kind added later",
			write:   ended(slog.LevelError, "", bus.KeptCopyReasonTooLarge, untold("added_later")),
			counted: true,
		},
		{
			name:  "too_large on the WARN line of a copy whose sender is told",
			write: ended(slog.LevelWarn, "ses_sender", bus.KeptCopyReasonTooLarge),
		},
		{
			name:  "no_sender, key_conflict: the end of a copy with no sender session at a terminal key conflict",
			write: ended(slog.LevelError, "", "key_conflict", untold(bus.KeptCopyUntoldNoSender)),
		},
		{
			name:  "dispatch_no_notice, expired: a reason the one end's line never carries",
			write: ended(slog.LevelError, "", "expired", untold(bus.KeptCopyUntoldDispatchNoNotice)),
		},
		{
			name:  "end_unsent, delivery_mode: a reason the one end's line never carries",
			write: ended(slog.LevelError, "ses_sender", "delivery_mode", untold(bus.KeptCopyUntoldEndUnsent), unsent),
		},
		{
			name: "the dead letter stored",
			write: func(l *logging.Logger) {
				l.Info("listener stored a dead letter for a kept role message", slog.String("role", role), slog.String("event_id", event),
					slog.String("source_session", "ses_sender"), slog.String("reason", bus.KeptCopyReasonTooLarge),
					slog.String("dead_letter_event_id", "evt-letter-1"), slog.Uint64("sequence", 42))
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			var out bytes.Buffer
			row.write(logging.NewWithWriter("example-machine", &out))
			line := strings.TrimSpace(out.String())
			counted := false
			for _, f := range filters {
				counted = counted || cloudWatchJSONFilterMatches(t, f.Pattern, line)
			}
			if counted != row.counted {
				t.Fatalf("the kept-copy-unaccounted filters %v count the line %t, want %t:\n%s", filters, counted, row.counted, line)
			}
		})
	}
}

var jsonFilterEquality = regexp.MustCompile(`^\s*\$\.([A-Za-z_][A-Za-z0-9_]*)\s*=\s*"([^"*]*)"\s*$`)

func cloudWatchJSONFilterMatches(t *testing.T, pattern, line string) bool {
	t.Helper()
	var event map[string]any
	if err := json.Unmarshal([]byte(line), &event); err != nil {
		t.Fatalf("the line is not one JSON object: %v\n%s", err, line)
	}
	body := strings.TrimSpace(pattern)
	if !strings.HasPrefix(body, "{") || !strings.HasSuffix(body, "}") {
		t.Fatalf("%q is not a JSON filter pattern", pattern)
	}
	for branch := range strings.SplitSeq(body[1:len(body)-1], "||") {
		branch = strings.TrimSpace(branch)
		if strings.HasPrefix(branch, "(") && strings.HasSuffix(branch, ")") {
			branch = branch[1 : len(branch)-1]
		}
		matched := true
		for clause := range strings.SplitSeq(branch, "&&") {
			equality := jsonFilterEquality.FindStringSubmatch(clause)
			if equality == nil {
				t.Fatalf("%q in %q is not an equality of a top-level field to a string without wildcards", clause, pattern)
			}
			value, isString := event[equality[1]].(string)
			matched = matched && isString && value == equality[2]
		}
		if matched {
			return true
		}
	}
	return false
}
