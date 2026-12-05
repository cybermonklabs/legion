package rendering_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/aws/rendering"
)

// PutMetricAlarm refuses an AlarmDescription longer than CloudWatch's limit, and Pulumi mocks
// accept any length, so a description past it would fail only at a real apply. This renders every
// alarm's description with a log group name of MaxListenerLogGroupName characters, the longest
// logGroupName a WebhookListener's validate takes, and checks each against the limit.
func TestWebhookListenerAlarmDescriptionsFitCloudWatchLimit(t *testing.T) {
	logGroup := "/ecs/" + strings.Repeat("a", rendering.MaxListenerLogGroupName-len("/ecs/"))
	for _, signal := range rendering.ListenerLogSignals {
		t.Run(signal.AlarmName("listener"), func(t *testing.T) {
			require.LessOrEqual(t, len(signal.Description(logGroup)), rendering.MaxAlarmDescription)
		})
	}
}
