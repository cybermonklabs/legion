package rendering

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestListenerAlarmDescriptionsFitCloudWatchForTheLongestLogGroup(t *testing.T) {
	var limiting LogSignal
	for _, s := range ListenerLogSignals {
		if utf8.RuneCountInString(s.Description("")) > utf8.RuneCountInString(limiting.Description("")) {
			limiting = s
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
	if n := utf8.RuneCountInString(limiting.Description(padded)); n <= MaxAlarmDescription {
		t.Fatalf("control: the %s description for a %d-character name is %d characters, not past %d", limiting.alarm, len(padded), n, MaxAlarmDescription)
	}
	if err := CheckListenerLogGroup(padded); err == nil || !strings.Contains(err.Error(), limiting.alarm) {
		t.Fatalf("control: CheckListenerLogGroup of a %d-character name = %v; want a refusal naming the %s alarm", len(padded), err, limiting.alarm)
	}
}
