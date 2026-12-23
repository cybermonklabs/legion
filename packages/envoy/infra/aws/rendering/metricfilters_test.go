package rendering

import (
	"strings"
	"testing"
	"unicode/utf8"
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
