package bus

import "github.com/cybermonklabs/legion/packages/envoy/topology"

const (
	IntakeDeliveriesStream     = topology.IntakeDeliveriesStream
	IntakeDeliverySubjects     = topology.IntakeDeliverySubjects
	IntakeDeliveryFenceSubject = topology.IntakeDeliveryFenceSubject
	IntakeGitHubDurable        = topology.IntakeGitHubDurable
	IntakeSlackDurable         = topology.IntakeSlackDurable
	IntakeBodiesBucket         = topology.IntakeBodiesBucket
	IntakeReceiverInbox        = "_INBOX_envoy._intake_receiver"
	BrokerWakeInbox            = "_INBOX_envoy._broker_wake"
)
