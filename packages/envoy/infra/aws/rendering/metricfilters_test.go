package rendering

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestListenerAlarmDescriptionsRespectCloudWatchCharacterBudget(t *testing.T) {
	logGroup := strings.Repeat("g", MaxListenerLogGroupName)
	var longest LogSignal
	longestDescription := 0
	for _, signal := range ListenerLogSignals {
		n := utf8.RuneCountInString(signal.Description(logGroup))
		if n > MaxAlarmDescription {
			t.Fatalf("the %s alarm's description for a %d-character log group name is %d characters, past CloudWatch's %d",
				signal.alarm, MaxListenerLogGroupName, n, MaxAlarmDescription)
		}
		if n > longestDescription {
			longest, longestDescription = signal, n
		}
	}
	if longest.alarm == "" {
		t.Fatal("no listener alarm descriptions to check")
	}
	if err := CheckListenerLogGroup(logGroup); err != nil {
		t.Fatalf("CheckListenerLogGroup of the %d-character name a WebhookListener allows = %v; want no error",
			MaxListenerLogGroupName, err)
	}

	budget := MaxAlarmDescription - longestDescription
	boundary := "\u00e9" + strings.Repeat("g", MaxListenerLogGroupName+budget-1)
	if n := utf8.RuneCountInString(longest.Description(boundary)); n != MaxAlarmDescription {
		t.Fatalf("the %s alarm's description at the character budget is %d characters; want exactly %d",
			longest.alarm, n, MaxAlarmDescription)
	}
	if err := CheckListenerLogGroup(boundary); err != nil {
		t.Fatalf("CheckListenerLogGroup at the character budget = %v; want no error", err)
	}

	tooLong := boundary + "g"
	if n := utf8.RuneCountInString(longest.Description(tooLong)); n != MaxAlarmDescription+1 {
		t.Fatalf("control: the %s alarm's description one character past the budget is %d characters; want %d",
			longest.alarm, n, MaxAlarmDescription+1)
	}
	if err := CheckListenerLogGroup(tooLong); err == nil || !strings.Contains(err.Error(), longest.alarm) {
		t.Fatalf("CheckListenerLogGroup of a %d-character name = %v; want a refusal naming the %s alarm",
			utf8.RuneCountInString(tooLong), err, longest.alarm)
	}
}
