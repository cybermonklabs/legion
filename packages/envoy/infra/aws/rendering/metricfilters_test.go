package rendering

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestListenerAlarmDescriptionsRespectCloudWatchCharacterBudget(t *testing.T) {
	var longest LogSignal
	characters := 0
	for _, signal := range ListenerLogSignals {
		if n := utf8.RuneCountInString(signal.Description("")); n > characters {
			longest, characters = signal, n
		}
	}
	boundary := "\u00e9" + strings.Repeat("g", MaxAlarmDescription-characters-1)
	if err := CheckListenerLogGroup(boundary); err != nil {
		t.Fatalf("CheckListenerLogGroup at the character budget = %v; want no error", err)
	}
	if err := CheckListenerLogGroup(boundary + "g"); err == nil || !strings.Contains(err.Error(), longest.alarm) {
		t.Fatalf("CheckListenerLogGroup one character past the budget = %v; want a refusal naming the %s alarm", err, longest.alarm)
	}
}
