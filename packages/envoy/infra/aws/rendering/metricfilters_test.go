package rendering

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// Every alarm's description stays within CloudWatch's 1,024 characters for a log group name as
// long as a WebhookListener's validate takes (MaxListenerLogGroupName): PutMetricAlarm refuses a
// longer AlarmDescription, and Pulumi mocks accept any length, so a description past it would fail
// only at a real apply. CheckListenerLogGroup refuses a name that makes any alarm's description,
// counted in characters as CloudWatch counts, too long, so the longest name it takes must be at
// least MaxListenerLogGroupName characters. The reconnect-hooks-stalled alarm's description is the
// longest: for a name of 512 characters, the most CloudWatch takes, it is 1,421 characters and the
// apply's alarm create would fail. The control is the longest name CheckListenerLogGroup takes
// padded by one character, which pads that description past the limit and is refused, naming the
// alarm.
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
