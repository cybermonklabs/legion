package core

const (
	IntakeQueueCI    = "ENVOY_INTAKE_QUEUE_CI"
	IntakeQueueOther = "ENVOY_INTAKE_QUEUE_OTHER"

	IntakeGitHubSecret = "ENVOY_GITHUB_WEBHOOK_SECRET"
	IntakeSlackSecret  = "ENVOY_SLACK_SIGNING_SECRET"

	IntakeCILane     = "ci"
	IntakeOtherLane  = "other"
	IntakeFailedLane = "failed"

	IntakeReceiver = "receiver"
	IntakeListener = "listener"
	IntakeResend   = "resend"

	IntakeCIBacklog          = 1000
	IntakeOtherBacklog       = 20
	IntakeSustainedMinutes   = 5
	IntakeCrashCount         = 3
	IntakeCrashWindowMinutes = 60
	IntakeFailureWarning     = "intake delivery failing for an hour"
)

// IntakeQueueAccess describes which programs can read and write one queue and when it pages.
type IntakeQueueAccess struct {
	Lane          string
	Publishers    []string
	Subscriber    string
	PageThreshold int
}

// IntakeQueues gives the three queues and the program identities that need access to each.
func IntakeQueues() []IntakeQueueAccess {
	return []IntakeQueueAccess{
		{Lane: IntakeCILane, Publishers: []string{IntakeReceiver, IntakeResend}, Subscriber: IntakeListener, PageThreshold: IntakeCIBacklog},
		{Lane: IntakeOtherLane, Publishers: []string{IntakeReceiver, IntakeResend}, Subscriber: IntakeListener, PageThreshold: IntakeOtherBacklog},
		{Lane: IntakeFailedLane, Publishers: []string{IntakeListener}, Subscriber: IntakeResend},
	}
}
