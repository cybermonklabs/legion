package core

import (
	"slices"

	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/receiverconfig"
)

const (
	IntakeQueueCI    = "ENVOY_INTAKE_QUEUE_CI"
	IntakeQueueOther = "ENVOY_INTAKE_QUEUE_OTHER"

	IntakeGitHubSecret = "ENVOY_GITHUB_WEBHOOK_SECRET"
	IntakeSlackSecret  = "ENVOY_SLACK_SIGNING_SECRET"

	IntakeCILane     = string(delivery.LaneCI)
	IntakeOtherLane  = string(delivery.LaneOther)
	IntakeFailedLane = "failed"

	IntakeGitHubRoute = string(delivery.GitHub)
	IntakeSlackRoute  = string(delivery.Slack)

	IntakeReceiver = "receiver"
	IntakeListener = "listener"
	IntakeResend   = "resend"

	// IntakeReceiverPort is the HTTP port the receiver serves by default.
	IntakeReceiverPort = receiverconfig.Port
	// IntakeReceiverReadyPath is the receiver's HTTP readiness endpoint.
	IntakeReceiverReadyPath = receiverconfig.ReadyPath

	IntakeCIBacklog          = 1000
	IntakeOtherBacklog       = 20
	IntakeSustainedMinutes   = 5
	IntakeCrashCount         = 3
	IntakeCrashWindowMinutes = 60
	IntakeFailureWarning     = "intake delivery failing for an hour"
)

// IntakeListenerLogAlert describes a structured listener message that opens an intake alert.
type IntakeListenerLogAlert struct {
	Name, Metric, Message, Summary string
	GoogleName, GoogleTitle        string
	Page                           bool
}

// IntakeListenerLogAlerts gives the shared CloudWatch and Cloud Monitoring signals.
func IntakeListenerLogAlerts() []IntakeListenerLogAlert {
	return []IntakeListenerLogAlert{
		{
			Name:        "hour-failure",
			Metric:      "DeliveryFailingForAnHour",
			Message:     IntakeFailureWarning,
			Summary:     "A webhook delivery has been failing for an hour.",
			GoogleName:  "failure-warning",
			GoogleTitle: "Webhook intake delivery failing for an hour",
		},
		{
			Name:        "failed-queue-write",
			Metric:      "FailedQueueWriteFailures",
			Message:     "intake failed queue write failed",
			Summary:     "The webhook listener could not write a delivery to the failed queue.",
			GoogleName:  "failed-queue-write",
			GoogleTitle: "The webhook listener could not write a delivery to the failed queue.",
			Page:        true,
		},
	}
}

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

// IsFailed reports whether the queue holds deliveries set aside for resend.
func (q IntakeQueueAccess) IsFailed() bool {
	return q.Lane == IntakeFailedLane
}

// IntakeWorkQueues lists the queues the receiver writes and the listener reads.
func IntakeWorkQueues() []IntakeQueueAccess {
	return slices.DeleteFunc(IntakeQueues(), IntakeQueueAccess.IsFailed)
}
