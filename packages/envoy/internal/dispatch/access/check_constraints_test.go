package access

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/constrainttest"
)

func TestTheCheckRowsAgreeWithSlackChannel(t *testing.T) {
	t.Parallel()
	channels := make([]string, 17)
	for i := range channels {
		channels[i] = fmt.Sprintf("C%08d", i)
	}
	var rows []constrainttest.CheckRow
	for _, values := range [][]string{
		channels[:0], channels[:1], channels[:16], channels,
		{"G" + strings.Repeat("A", 20)}, {"G" + strings.Repeat("A", 21)}, {"C1234567"},
		{"D12345678"}, {"c12345678"}, {"C1234567a"}, {"C1234567_"}, {"C1234567/"}, {"C12345678\n"}, {","},
		{"C12345678", "G87654321"}, {"C12345678", "D87654321"},
	} {
		ok := len(values) <= MaxSlackChannels
		for _, value := range values {
			ok = ok && slackChannel.MatchString(value)
		}
		rows = append(rows, constrainttest.CheckRow{Name: fmt.Sprintf("%q", values), Values: map[string]any{"slack_channels": values}, Go: ok})
	}
	// The check tests the comma-joined list, so it admits one element that holds a comma, which
	// slackChannel refuses before SetSlackChannels writes anything: the kind table lists that case.
	joined := []string{"C12345678,G87654321"}
	admitted := true
	rows = append(rows, constrainttest.CheckRow{
		Name: fmt.Sprintf("%q", joined), Values: map[string]any{"slack_channels": joined}, Go: slackChannel.MatchString(joined[0]), Listed: &admitted,
	})
	constrainttest.HoldCheckRows(t, storetest.Open(t), "projects_slack_channels_check", rows)
}
